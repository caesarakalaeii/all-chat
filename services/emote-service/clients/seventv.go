// This file is part of All-Chat.
// Copyright (C) 2026 caesarakalaeii
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program. If not, see <https://www.gnu.org/licenses/>.

package clients

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/caesar/all-chat/services/emote-service/models"
	"go.uber.org/zap"
)

const (
	seventvAPIURL     = "https://7tv.io"
	seventvAPITimeout = 5 * time.Second
)

// SevenTVClient implements EmoteClient for 7TV API
type SevenTVClient struct {
	baseURL      string
	httpClient   *http.Client
	logger       *zap.Logger
	twitchClient TwitchUserLookup
	kickClient   KickUserLookup
}

type sevenTVUserResponse struct {
	// EmoteSetID is the active emote-set ID. Since 2026-08-03 the
	// /v3/users/{platform}/{platform_id} endpoint no longer embeds the full
	// active set (emote_set is null), so this ID is what a follow-up
	// /v3/emote-sets/{id} fetch must use.
	EmoteSetID string           `json:"emote_set_id"`
	EmoteSet   *sevenTVEmoteSet `json:"emote_set"`
	// User lists every set the 7TV user owns, flags included.
	User struct {
		EmoteSets []struct {
			ID    string `json:"id"`
			Flags int    `json:"flags"`
		} `json:"emote_sets"`
	} `json:"user"`
}

// sevenTVEmoteSetFlagPersonal marks a user's personal emote set: the one 7TV
// shows on that user's messages in every channel (a 7TV subscriber perk).
const sevenTVEmoteSetFlagPersonal = 4

// personalEmoteSetID returns the user's personal set, or "" when they have none.
// Not EmoteSetID: that is the set active in the user's own channel, which 7TV
// never shows on their messages anywhere else.
func (r sevenTVUserResponse) personalEmoteSetID() string {
	for _, set := range r.User.EmoteSets {
		if set.Flags&sevenTVEmoteSetFlagPersonal != 0 {
			return set.ID
		}
	}
	return ""
}

type sevenTVEmoteSet struct {
	ID     string               `json:"id"`
	Name   string               `json:"name"`
	Emotes []sevenTVActiveEmote `json:"emotes"`
}

type sevenTVActiveEmote struct {
	ID   string            `json:"id"`
	Name string            `json:"name"`
	Data *sevenTVEmoteData `json:"data"`
}

type sevenTVEmoteData struct {
	Name  string      `json:"name"`
	Host  sevenTVHost `json:"host"`
	Flags int         `json:"flags"`
}

// sevenTVEmoteFlagZeroWidth is the EmoteFlags bit 7TV sets on an overlay emote (1 << 8).
const sevenTVEmoteFlagZeroWidth = 1 << 8

type sevenTVHost struct {
	URL   string            `json:"url"`
	Files []sevenTVHostFile `json:"files"`
}

type sevenTVHostFile struct {
	Name       string `json:"name"`
	StaticName string `json:"static_name"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
}

// NewSevenTVClient creates a new 7TV API client.
// kickClient is optional — when provided, 7TV channel emotes can be resolved for Kick
// sources by mapping the slug to its numeric Kick user ID for /v3/users/kick/{id}.
func NewSevenTVClient(logger *zap.Logger, twitchClient TwitchUserLookup, kickClient KickUserLookup) *SevenTVClient {
	return &SevenTVClient{
		baseURL: seventvAPIURL,
		httpClient: &http.Client{
			Timeout: seventvAPITimeout,
		},
		logger:       logger,
		twitchClient: twitchClient,
		kickClient:   kickClient,
	}
}

// FetchEmotes fetches emotes from 7TV for a given channel
// For non-global channels, this fetches both channel-specific and global emotes
func (c *SevenTVClient) FetchEmotes(ctx context.Context, channel string) ([]models.Emote, error) {
	if strings.TrimSpace(channel) == "" {
		return nil, fmt.Errorf("channel cannot be empty")
	}

	// If requesting global emotes only, fetch just those
	if strings.EqualFold(channel, "global") {
		return c.fetchEmoteSet(ctx, "global", channel)
	}

	// For channels, fetch both channel-specific and global emotes. A channel
	// without a 7TV emote set is the common case, not a failure — the global
	// set still applies to every channel.
	channelEmotes, err := c.fetchChannelEmotes(ctx, channel)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		channelEmotes = nil
	}

	// Fetch global emotes
	globalEmotes, err := c.fetchEmoteSet(ctx, "global", channel)
	if err != nil {
		// Global emotes are a bonus, not a requirement — failing to fetch them
		// must not lose channel emotes. But with nothing else to return — a
		// channel miss, or a channel lookup that succeeded with zero emotes —
		// propagate the real error instead of caching an empty result for an
		// hour (a 429 here reaches startCooldown; once channel emotes exist,
		// a global 429 only drops the bonus set).
		if len(channelEmotes) == 0 {
			return nil, err
		}
		c.logger.Warn("Failed to fetch global emotes, returning channel emotes only",
			zap.String("channel", channel),
			zap.Error(err))
		return channelEmotes, nil
	}

	// Merge emotes, avoiding duplicates (channel emotes take precedence)
	emoteMap := make(map[string]models.Emote)

	// Add global emotes first
	for _, emote := range globalEmotes {
		emoteMap[emote.Code] = emote
	}

	// Add channel emotes (overwrites globals if same code exists)
	for _, emote := range channelEmotes {
		emoteMap[emote.Code] = emote
	}

	// Convert map back to slice
	allEmotes := make([]models.Emote, 0, len(emoteMap))
	for _, emote := range emoteMap {
		allEmotes = append(allEmotes, emote)
	}

	c.logger.Debug("Fetched 7TV emotes",
		zap.String("channel", channel),
		zap.Int("channel_emotes", len(channelEmotes)),
		zap.Int("global_emotes", len(globalEmotes)),
		zap.Int("total", len(allEmotes)))

	return allEmotes, nil
}

// fetchChannelEmotes fetches channel-specific emotes
func (c *SevenTVClient) fetchChannelEmotes(ctx context.Context, channel string) ([]models.Emote, error) {
	resolved := channel
	if !isNumeric(channel) {
		if c.twitchClient == nil {
			return nil, fmt.Errorf("twitch client is not configured")
		}
		twitchID, err := c.twitchClient.GetUserID(ctx, channel)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve twitch user: %w", err)
		}
		resolved = twitchID
	}

	urlPath := fmt.Sprintf("%s/v3/users/twitch/%s", c.baseURL, resolved)

	c.logger.Debug("Fetching channel 7TV emotes",
		zap.String("channel", channel),
		zap.String("url", urlPath))

	req, err := http.NewRequestWithContext(ctx, "GET", urlPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("User-Agent", "All-Chat/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch emotes: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		// No 7TV set for this channel — a benign miss, not a failure.
		return nil, fmt.Errorf("7tv: no emote set for channel: %w", ErrNotFound)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, rateLimited("7tv", resp)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to fetch emotes: status code %d", resp.StatusCode)
	}

	var apiResp sevenTVUserResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return c.resolveConnectionEmotes(ctx, apiResp, channel)
}

// resolveConnectionEmotes turns a /v3/users/{platform}/{platform_id} response
// into emotes. Since 2026-08-03 that endpoint returns emote_set as null and
// only carries emote_set_id, so the set contents must be fetched separately
// via /v3/emote-sets/{id}. When the embedded set is still populated the extra
// round trip is skipped.
func (c *SevenTVClient) resolveConnectionEmotes(ctx context.Context, apiResp sevenTVUserResponse, channel string) ([]models.Emote, error) {
	if apiResp.EmoteSet != nil && len(apiResp.EmoteSet.Emotes) > 0 {
		return c.parseEmoteSet(*apiResp.EmoteSet, channel), nil
	}

	setID := apiResp.EmoteSetID
	if setID == "" && apiResp.EmoteSet != nil {
		setID = apiResp.EmoteSet.ID
	}
	if setID == "" {
		// User exists on 7TV but has no active emote set.
		return []models.Emote{}, nil
	}

	emotes, err := c.fetchEmoteSetByID(ctx, setID, channel)
	if errors.Is(err, ErrNotFound) {
		// The connection references a set that no longer exists — treat as
		// "no active set" rather than failing the whole emote fetch.
		c.logger.Warn("7TV connection references a missing emote set",
			zap.String("channel", channel),
			zap.String("set_id", setID))
		return []models.Emote{}, nil
	}
	return emotes, err
}

// FetchUserEmotes fetches a user's personal emote set from 7TV
func (c *SevenTVClient) FetchUserEmotes(ctx context.Context, platform, userID string) ([]models.Emote, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("user ID cannot be empty")
	}
	if strings.TrimSpace(platform) == "" {
		return nil, fmt.Errorf("platform cannot be empty")
	}

	urlPath := fmt.Sprintf("%s/v3/users/%s/%s", c.baseURL, platform, userID)

	c.logger.Debug("Fetching user 7TV emotes",
		zap.String("platform", platform),
		zap.String("user_id", userID),
		zap.String("url", urlPath))

	req, err := http.NewRequestWithContext(ctx, "GET", urlPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("User-Agent", "All-Chat/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch user emotes: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		// User doesn't have 7TV account or emote set - return empty list
		c.logger.Debug("User not found on 7TV or has no emote set",
			zap.String("platform", platform),
			zap.String("user_id", userID))
		return []models.Emote{}, nil
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, rateLimited("7tv", resp)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to fetch user emotes: status code %d", resp.StatusCode)
	}

	var apiResp sevenTVUserResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	setID := apiResp.personalEmoteSetID()
	if setID == "" {
		return []models.Emote{}, nil
	}
	emotes, err := c.fetchEmoteSetByID(ctx, setID, fmt.Sprintf("user:%s:%s", platform, userID))
	if errors.Is(err, ErrNotFound) {
		return []models.Emote{}, nil
	}
	return emotes, err
}

// fetchEmotesForPlatform fetches 7TV emotes with platform awareness.
// For Twitch, it fetches both channel-specific and global emotes.
// For non-Twitch platforms, the lookup order is:
//   - If a twitchChannel hint is provided (from a sibling Twitch source on the
//     same overlay), use it via the Twitch connection — best coverage when
//     available.
//   - Otherwise try the platform's own 7TV connection (/v3/users/{platform}/{id})
//     — works for streamers who linked 7TV to YouTube or Kick directly.
//   - Otherwise return globals only.
func (c *SevenTVClient) fetchEmotesForPlatform(ctx context.Context, channel, platform, twitchChannel string) ([]models.Emote, error) {
	if platform == "twitch" {
		return c.FetchEmotes(ctx, channel)
	}

	if twitchChannel != "" {
		return c.FetchEmotes(ctx, twitchChannel)
	}

	// Try the platform's own 7TV connection. On any failure (no linked account,
	// network error, slug-resolution miss) fall back to globals — channel-specific
	// emotes are a bonus, never a hard requirement.
	if platformEmotes, err := c.fetchPlatformConnectionEmotes(ctx, platform, channel); err == nil {
		globals, gerr := c.fetchEmoteSet(ctx, "global", channel)
		if gerr != nil {
			c.logger.Warn("Failed to fetch global emotes alongside platform connection, returning channel only",
				zap.String("platform", platform),
				zap.String("channel", channel),
				zap.Error(gerr))
			return platformEmotes, nil
		}
		return mergeSevenTVEmotes(globals, platformEmotes), nil
	} else {
		c.logger.Debug("7TV platform connection lookup unavailable, falling back to globals",
			zap.String("platform", platform),
			zap.String("channel", channel),
			zap.Error(err))
	}

	return c.fetchEmoteSet(ctx, "global", channel)
}

// fetchPlatformConnectionEmotes resolves the channel identifier to a 7TV connection
// for the given non-Twitch platform and returns the linked emote set, if any.
// Supported platforms: youtube (channel ID is used directly), kick (slug is resolved
// to numeric user_id via the Kick public API). Other platforms return an error so
// the caller can fall back to globals.
func (c *SevenTVClient) fetchPlatformConnectionEmotes(ctx context.Context, platform, channel string) ([]models.Emote, error) {
	channel = strings.TrimSpace(channel)
	if channel == "" {
		return nil, fmt.Errorf("channel cannot be empty")
	}

	var (
		platformID string
		err        error
	)

	switch platform {
	case "youtube":
		// YouTube channel IDs (UC...) are already in the form 7TV stores connections by.
		platformID = channel
	case "kick":
		if c.kickClient == nil {
			return nil, fmt.Errorf("kick client is not configured")
		}
		platformID, err = c.kickClient.GetUserID(ctx, channel)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve kick user: %w", err)
		}
	default:
		return nil, fmt.Errorf("platform %q has no 7TV connection support", platform)
	}

	urlPath := fmt.Sprintf("%s/v3/users/%s/%s", c.baseURL, platform, platformID)

	c.logger.Debug("Fetching 7TV emotes via platform connection",
		zap.String("platform", platform),
		zap.String("channel", channel),
		zap.String("platform_id", platformID),
		zap.String("url", urlPath))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("User-Agent", "All-Chat/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch platform connection: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("7TV %s connection not found for %s: %w", platform, channel, ErrNotFound)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, rateLimited("7tv", resp)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("7TV %s connection returned status %d", platform, resp.StatusCode)
	}

	var apiResp sevenTVUserResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return c.resolveConnectionEmotes(ctx, apiResp, channel)
}

// mergeSevenTVEmotes merges two 7TV emote slices, with the second slice taking
// precedence on code collisions (channel-specific wins over globals).
func mergeSevenTVEmotes(globals, channel []models.Emote) []models.Emote {
	emoteMap := make(map[string]models.Emote, len(globals)+len(channel))
	for _, e := range globals {
		emoteMap[e.Code] = e
	}
	for _, e := range channel {
		emoteMap[e.Code] = e
	}
	result := make([]models.Emote, 0, len(emoteMap))
	for _, e := range emoteMap {
		result = append(result, e)
	}
	return result
}

// FetchCombinedEmotes fetches channel + user emotes and merges them.
// Precedence (highest wins on a code collision): user > override-set > channel > global.
// For non-Twitch platforms, if twitchChannel is provided (from a sibling Twitch source
// on the same overlay), 7TV channel emotes are fetched using that Twitch channel; the
// platform's own 7TV connection is consulted otherwise.
// seventvSetID is an optional per-overlay 7TV emote-set override that's merged in
// regardless of platform.
func (c *SevenTVClient) FetchCombinedEmotes(ctx context.Context, channel, platform, userID, twitchChannel, seventvSetID string) ([]models.Emote, error) {
	if strings.TrimSpace(channel) == "" {
		return nil, fmt.Errorf("channel cannot be empty")
	}

	channelEmotes, err := c.fetchEmotesForPlatform(ctx, channel, platform, twitchChannel)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch channel emotes: %w", err)
	}

	var overrideEmotes []models.Emote
	if strings.TrimSpace(seventvSetID) != "" {
		overrideEmotes, err = c.fetchEmoteSetByID(ctx, seventvSetID, channel)
		if err != nil {
			c.logger.Warn("Failed to fetch 7TV override emote set, ignoring override",
				zap.String("set_id", seventvSetID),
				zap.Error(err))
			overrideEmotes = nil
		}
	}

	var userEmotes []models.Emote
	if strings.TrimSpace(userID) != "" {
		userEmotes, err = c.FetchUserEmotes(ctx, platform, userID)
		if err != nil {
			c.logger.Warn("Failed to fetch user emotes, ignoring user-set",
				zap.String("platform", platform),
				zap.String("user_id", userID),
				zap.Error(err))
			userEmotes = nil
		}
	}

	emoteMap := make(map[string]models.Emote, len(channelEmotes)+len(overrideEmotes)+len(userEmotes))
	for _, emote := range channelEmotes {
		emoteMap[emote.Code] = emote
	}
	for _, emote := range overrideEmotes {
		emoteMap[emote.Code] = emote
	}
	for _, emote := range userEmotes {
		emoteMap[emote.Code] = emote
	}

	allEmotes := make([]models.Emote, 0, len(emoteMap))
	for _, emote := range emoteMap {
		allEmotes = append(allEmotes, emote)
	}

	c.logger.Debug("Fetched combined 7TV emotes",
		zap.String("channel", channel),
		zap.String("user_id", userID),
		zap.String("override_set", seventvSetID),
		zap.Int("channel_emotes", len(channelEmotes)),
		zap.Int("override_emotes", len(overrideEmotes)),
		zap.Int("user_emotes", len(userEmotes)),
		zap.Int("total", len(allEmotes)))

	return allEmotes, nil
}

// fetchEmoteSetByID fetches a specific 7TV emote set by its ID (24-char hex
// legacy ObjectID or 26-char ULID). Used for per-overlay override sets and for
// resolving connection emote_set_id references. channel is only used to
// populate the Channel field on the parsed emotes.
func (c *SevenTVClient) fetchEmoteSetByID(ctx context.Context, setID, channel string) ([]models.Emote, error) {
	urlPath := fmt.Sprintf("%s/v3/emote-sets/%s", c.baseURL, setID)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("User-Agent", "All-Chat/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch emote set: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("emote set %s not found: %w", setID, ErrNotFound)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, rateLimited("7tv", resp)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("emote set lookup returned status %d", resp.StatusCode)
	}

	var emoteSet sevenTVEmoteSet
	if err := json.NewDecoder(resp.Body).Decode(&emoteSet); err != nil {
		return nil, fmt.Errorf("failed to decode emote set response: %w", err)
	}

	return c.parseEmoteSet(emoteSet, channel), nil
}

// fetchEmoteSet fetches a specific emote set (e.g., global)
func (c *SevenTVClient) fetchEmoteSet(ctx context.Context, setType, channel string) ([]models.Emote, error) {
	var urlPath string
	if setType == "global" {
		urlPath = fmt.Sprintf("%s/v3/emote-sets/global", c.baseURL)
	} else {
		return nil, fmt.Errorf("unsupported emote set type: %s", setType)
	}

	c.logger.Debug("Fetching 7TV emote set",
		zap.String("type", setType),
		zap.String("url", urlPath))

	req, err := http.NewRequestWithContext(ctx, "GET", urlPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("User-Agent", "All-Chat/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch emote set: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, rateLimited("7tv", resp)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to fetch emote set: status code %d", resp.StatusCode)
	}

	var emoteSet sevenTVEmoteSet
	if err := json.NewDecoder(resp.Body).Decode(&emoteSet); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return c.parseEmoteSet(emoteSet, channel), nil
}

// parseEmoteSet converts a 7TV emote set response to our emote model
func (c *SevenTVClient) parseEmoteSet(emoteSet sevenTVEmoteSet, channel string) []models.Emote {
	emotes := make([]models.Emote, 0, len(emoteSet.Emotes))
	for _, e := range emoteSet.Emotes {
		if e.Data == nil {
			continue
		}
		url := buildSevenTVURL(e.Data.Host)
		if url == "" {
			continue
		}
		emotes = append(emotes, models.Emote{
			Code:      e.Name,
			URL:       url,
			Provider:  "7tv",
			Channel:   channel,
			ZeroWidth: e.Data.Flags&sevenTVEmoteFlagZeroWidth != 0,
		})
	}
	return emotes
}

// Provider returns the provider name
func (c *SevenTVClient) Provider() string {
	return "7tv"
}

func buildSevenTVURL(host sevenTVHost) string {
	if host.URL == "" || len(host.Files) == 0 {
		return ""
	}

	base := host.URL
	if !strings.HasPrefix(base, "http") {
		base = "https:" + base
	}

	best := host.Files[0]
	for _, file := range host.Files[1:] {
		if file.Width > best.Width {
			best = file
		}
	}

	return fmt.Sprintf("%s/%s", strings.TrimRight(base, "/"), strings.TrimLeft(best.Name, "/"))
}

func isNumeric(value string) bool {
	if value == "" {
		return false
	}
	_, err := strconv.ParseUint(value, 10, 64)
	return err == nil
}
