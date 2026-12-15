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

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/caesar/all-chat/services/overlay-manager/clients"
	"github.com/caesar/all-chat/services/overlay-manager/models"
	"github.com/caesar/all-chat/services/overlay-manager/youtube"
	"github.com/caesar/all-chat/shared/encryption"
	"github.com/caesar/all-chat/shared/metrics"
	"github.com/caesar/all-chat/shared/middleware"
	"github.com/caesar/all-chat/shared/youtubetoken"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// SourceRepository defines the interface for source persistence
type SourceRepository interface {
	Create(ctx context.Context, source *models.ChatSource) error
	CreateOrUpdateAuto(ctx context.Context, source *models.ChatSource) error
	ListByOverlayID(ctx context.Context, overlayID string) ([]*models.ChatSource, error)
	ListByOverlayIDForUser(ctx context.Context, overlayID, requestingUserID string) ([]*models.ChatSource, error)
	GetByID(ctx context.Context, id string) (*models.ChatSource, error)
	Delete(ctx context.Context, id string) error
	UpdateConfig(ctx context.Context, id string, config map[string]interface{}) error
}

// discordChannelGuildResolver reports which guild a Discord channel belongs to, as Discord
// itself sees it. A client-supplied guild id is never a substitute: the whole point is to stop
// a caller pairing a channel they do not control with a guild they do.
type discordChannelGuildResolver interface {
	GuildIDForChannel(ctx context.Context, channelID string) (string, error)
}

// discordGuildOwnership reports whether a user has connected a guild — i.e. invited the
// shared bot to it, which Discord only offers to members holding Manage Server.
type discordGuildOwnership interface {
	UserOwnsGuild(ctx context.Context, userID, guildID string) (bool, error)
}

// SourcesHandler handles HTTP requests for overlay chat sources
type SourcesHandler struct {
	sourceRepo  SourceRepository
	overlayRepo OverlayRepository
	db          *pgxpool.Pool
	redis       redis.Cmdable
	logger      *zap.Logger
	bm          *metrics.BusinessMetrics
	cipher      *encryption.MultiKeyEncryptor // Encrypts kick_oauth_tokens on write (D-16; nil = no encryption)
	httpClient  *http.Client                  // Owncast /api/config name resolution (ADR-0058); nil falls back to hostname

	// Discord source guard (ADR-0048). Both nil means Discord sources cannot be validated,
	// and adding one fails closed.
	discordChannels discordChannelGuildResolver
	discordGuilds   discordGuildOwnership
	platformGate    PlatformSourceGate
	streamSelection streamSelectionGate

	// adminTokenCopy files the caller's own platform token under a channel added by link.
	// A field so tests can observe who gets a copy without a database.
	adminTokenCopy func(ctx context.Context, platform, adminUserID, channelID string) error

	// Nil means a changed YouTube stream pin cannot be verified, and saving one fails closed.
	youtubeVideos youtubeVideoChannels

	// Nil means turning on config.official_api cannot be checked, and doing so fails closed.
	youtubeOfficialGate   youtubeOfficialAPIGate
	youtubeOfficialAnchor youtubeOwnerAnchor
}

// SetDiscordGuard wires the Discord source guard. Injected separately from the constructor
// because it is optional configuration (DISCORD_BOT_TOKEN): when it is absent, Discord chat
// cannot work at all, and Discord sources must be refused rather than accepted unvalidated.
func (h *SourcesHandler) SetDiscordGuard(channels discordChannelGuildResolver, guilds discordGuildOwnership) {
	h.discordChannels = channels
	h.discordGuilds = guilds
}

// youtubeVideoChannels reports which channel uploaded a YouTube video. A pinned stream
// id is only stored when its uploader is the source's own channel; otherwise a source
// named after one channel would relay another channel's chat.
type youtubeVideoChannels interface {
	VideoChannelID(ctx context.Context, videoID string) (string, error)
}

// SetYouTubeVideoResolver wires the stream-pin ownership check. A setter rather than a
// constructor argument because main builds the resolver after this handler.
func (h *SourcesHandler) SetYouTubeVideoResolver(r youtubeVideoChannels) {
	h.youtubeVideos = r
}

// youtubeOfficialAPIGate decides whether a user may turn on the official YouTube API mode
// (featuregates.GateYouTubeOfficialAPI): gate free, or the user is premium.
type youtubeOfficialAPIGate interface {
	Allowed(ctx context.Context, userID string) (bool, error)
}

// youtubeOwnerAnchor is satisfied by *youtubetoken.YouTubeSource. It only says the user has
// connected this channel; the Data API listener proves ownership itself before claiming it,
// so this check exists to fail early with an actionable message, not to authorize.
type youtubeOwnerAnchor interface {
	OwnerYouTubeAnchor(ctx context.Context, userID, channelID string) error
}

// SetYouTubeOfficialAPI wires the checks for turning on config.official_api.
func (h *SourcesHandler) SetYouTubeOfficialAPI(gate youtubeOfficialAPIGate, anchor youtubeOwnerAnchor) {
	h.youtubeOfficialGate = gate
	h.youtubeOfficialAnchor = anchor
}

// normalizeYouTubeConfig validates the YouTube keys of a config about to be stored, and
// rewrites them into their stored form in place. stored is the config currently on the
// source (nil at create time). The PATCH body is the whole config, so only keys whose
// value differs from stored are checked: a settings save that carries an untouched value
// must neither cost a lookup nor fail on one. Returns (0, nil) when allowed, or an HTTP
// status plus the JSON body to send.
func (h *SourcesHandler) normalizeYouTubeConfig(ctx context.Context, userID, channelID string, stored, requested map[string]interface{}) (int, gin.H) {
	if status, body := h.checkYouTubeOfficialAPI(ctx, userID, channelID, stored, requested); status != 0 {
		return status, body
	}
	if status, msg := h.normalizeYouTubeStreamPin(ctx, userID, channelID, stored, requested); status != 0 {
		return status, gin.H{"error": msg}
	}
	return 0, nil
}

// checkYouTubeOfficialAPI guards config.official_api, the premium opt-in that hands an owned
// channel to the Data API listener. Only turning it on is checked: a stored opt-in survives
// a lapsed subscription (the listener falls back to innertube by itself), so a later save
// carrying it unchanged, or turning it off, must always go through.
func (h *SourcesHandler) checkYouTubeOfficialAPI(ctx context.Context, userID, channelID string, stored, requested map[string]interface{}) (int, gin.H) {
	raw, present := requested["official_api"]
	if !present {
		return 0, nil
	}
	enable, ok := raw.(bool)
	if !ok {
		return http.StatusBadRequest, gin.H{"error": "official_api must be true or false"}
	}
	if wasEnabled, _ := stored["official_api"].(bool); !enable || wasEnabled {
		return 0, nil
	}

	if h.youtubeOfficialGate == nil || h.youtubeOfficialAnchor == nil {
		h.logger.Error("YouTube official API checks unconfigured — refusing opt-in",
			zap.String("user_id", userID))
		return http.StatusServiceUnavailable, gin.H{"error": "the official YouTube API mode is unavailable, please try again later"}
	}
	allowed, err := h.youtubeOfficialGate.Allowed(ctx, userID)
	if err != nil {
		h.logger.Error("Failed to check YouTube official API gate",
			zap.String("user_id", userID), zap.Error(err))
		return http.StatusServiceUnavailable, gin.H{"error": "the official YouTube API mode is unavailable, please try again later"}
	}
	if !allowed {
		// Same body as shared/middleware.RequirePremium, so the frontend's upgrade handling applies.
		return http.StatusForbidden, gin.H{
			"error":       "Premium feature required",
			"message":     "This is a premium feature. Upgrade your account to access this functionality.",
			"upgrade_url": "/upgrade",
		}
	}
	if err := h.youtubeOfficialAnchor.OwnerYouTubeAnchor(ctx, userID, channelID); err != nil {
		if errors.Is(err, youtubetoken.ErrOwnerChannelUnverified) {
			return http.StatusConflict, gin.H{"error": "connect this YouTube channel first"}
		}
		h.logger.Error("Failed to check YouTube channel anchor",
			zap.String("user_id", userID), zap.String("channel_id", channelID), zap.Error(err))
		return http.StatusServiceUnavailable, gin.H{"error": "the official YouTube API mode is unavailable, please try again later"}
	}
	return 0, nil
}

// normalizeYouTubeStreamPin handles config.stream_id, the pinned video innertube polls
// directly (unlisted streams never appear in the channel's /streams tab). Pinning is free;
// the only check is that the video belongs to the source's own channel.
func (h *SourcesHandler) normalizeYouTubeStreamPin(ctx context.Context, userID, channelID string, stored, requested map[string]interface{}) (int, string) {
	raw, present := requested["stream_id"]
	if !present {
		return 0, ""
	}
	input, ok := raw.(string)
	if !ok {
		return http.StatusBadRequest, "stream_id must be a YouTube stream link or video id"
	}
	storedID, _ := stored["stream_id"].(string)
	if input == storedID && storedID != "" {
		return 0, ""
	}
	if strings.TrimSpace(input) == "" {
		delete(requested, "stream_id")
		return 0, ""
	}

	videoID, ok := youtube.ParseVideoID(input)
	if !ok {
		return http.StatusBadRequest, "not a YouTube stream link: paste a youtube.com/watch, youtu.be or youtube.com/live link"
	}
	requested["stream_id"] = videoID
	if videoID == storedID {
		return 0, ""
	}

	if h.youtubeVideos == nil {
		h.logger.Error("YouTube stream pin resolver unconfigured — refusing pin",
			zap.String("user_id", userID))
		return http.StatusServiceUnavailable, "YouTube stream link validation is unavailable, please try again later"
	}
	owner, err := h.youtubeVideos.VideoChannelID(ctx, videoID)
	if err != nil {
		h.logger.Warn("Failed to resolve pinned YouTube video channel",
			zap.String("video_id", videoID), zap.Error(err))
		return http.StatusUnprocessableEntity, "could not verify this stream link"
	}
	if owner != channelID {
		return http.StatusUnprocessableEntity, "this stream belongs to a different YouTube channel than this source"
	}
	return 0, ""
}

// PlatformSourceGate decides whether a user may add a source on a rollout
// platform (ADR-0008, the platform_* gate keys). Keyed on the caller, the
// overlay owner by construction of this route. The default is
// OpenPlatformSourceGate so local/dry-run deployments stay fully usable;
// production wires the real gate via SetPlatformGate once the cache is up.
type PlatformSourceGate interface {
	// PlatformSourceAllowed reports whether adding a source on this platform
	// is allowed for this user. Errors fail CLOSED at the call site.
	PlatformSourceAllowed(ctx context.Context, userID, platform string) (bool, error)
}

// OpenPlatformSourceGate allows every source add. The default when no
// feature-gate cache is wired.
type OpenPlatformSourceGate struct{}

// PlatformSourceAllowed always reports allowed.
func (OpenPlatformSourceGate) PlatformSourceAllowed(context.Context, string, string) (bool, error) {
	return true, nil
}

// SetPlatformGate overrides the rollout-platform source gate (ADR-0008).
// Call once at startup before serving.
func (h *SourcesHandler) SetPlatformGate(g PlatformSourceGate) {
	h.platformGate = g
}

// platformSourceAllowed applies the rollout gate. A nil gate (direct struct
// construction, e.g. in tests) reads as open rather than panicking.
func (h *SourcesHandler) platformSourceAllowed(ctx context.Context, userID, platform string) (bool, error) {
	if h.platformGate == nil {
		return true, nil
	}
	return h.platformGate.PlatformSourceAllowed(ctx, userID, platform)
}

// streamSelectionGate decides whether a user may choose a YouTube stream selection
// strategy other than the free default (gate stream_selection, migration 045). Errors fail
// closed at the call site.
type streamSelectionGate interface {
	Allowed(ctx context.Context, userID string) (bool, error)
}

// validateVerticalCompanion checks a YouTube source's vertical_companion: absent, "",
// "on" or "off". It merges the channel's simultaneous vertical broadcast into the
// overlay and is deliberately free, unlike stream_select: it is the expected behaviour
// for a streamer who streams landscape and vertical at once, not a premium extra. The
// premium "all" strategy still covers following any number of independent broadcasts.
// Returns a client error message, or "" when valid.
func validateVerticalCompanion(config map[string]interface{}) string {
	raw, present := config["vertical_companion"]
	if !present {
		return ""
	}
	if raw == nil {
		return ""
	}
	if v, ok := raw.(string); ok && (v == "" || v == "on" || v == "off") {
		return ""
	}
	return "vertical_companion must be \"\", \"on\" or \"off\""
}

// SetStreamSelectionGate wires the stream_selection premium check. Unset (direct struct
// construction) reads as open, like the platform gate.
func (h *SourcesHandler) SetStreamSelectionGate(g streamSelectionGate) {
	h.streamSelection = g
}

// checkStreamSelection refuses a premium stream selection the caller is not entitled to.
// The PATCH body is the whole config, so only a strategy or match term that differs from
// stored is checked: a lapsed user keeps what they set and can still save other settings,
// but cannot set or retune a premium strategy. stored is nil at create time. Returns
// (0, nil) when allowed.
func (h *SourcesHandler) checkStreamSelection(ctx context.Context, userID string, stored, requested map[string]interface{}) (int, gin.H) {
	strategy, _ := requested["stream_select"].(string)
	if strategy == "" || strategy == "first_found" || h.streamSelection == nil {
		return 0, nil
	}
	storedStrategy, _ := stored["stream_select"].(string)
	match, _ := requested["stream_match"].(string)
	storedMatch, _ := stored["stream_match"].(string)
	usesMatch := strategy == "title_match" || strategy == "title_match_all"
	if strategy == storedStrategy && (!usesMatch || match == storedMatch) {
		return 0, nil
	}

	allowed, err := h.streamSelection.Allowed(ctx, userID)
	if err != nil {
		h.logger.Error("Failed to check stream_selection gate",
			zap.String("user_id", userID), zap.Error(err))
		return http.StatusServiceUnavailable, gin.H{"error": "could not verify premium status, please try again later"}
	}
	if !allowed {
		// Same body as shared/middleware.RequirePremium, so the frontend's upgrade handling applies.
		return http.StatusForbidden, gin.H{
			"error":       "Premium feature required",
			"message":     "This is a premium feature. Upgrade your account to access this functionality.",
			"upgrade_url": "/upgrade",
		}
	}
	return 0, nil
}

// discordChannelEntry is the JSON value stored at discord:channels:{channel_id}.
type discordChannelEntry struct {
	OverlayID string `json:"overlay_id"`
	SourceID  string `json:"source_id"`
}

// NewSourcesHandler creates a new sources handler.
// redisClient is used to maintain the Discord channel registry keys.
// It accepts redis.Cmdable for testability; *redis.Client implements this interface.
// bm is the shared business metrics instance (may be nil — metrics are skipped if nil).
// cipher is used to encrypt kick_oauth_tokens on write (D-16); may be nil when
// TOKEN_ENCRYPTION_KEY_V1 is not configured (tokens stored as plaintext with encryption_version=0).
func NewSourcesHandler(sourceRepo SourceRepository, overlayRepo OverlayRepository, db *pgxpool.Pool, logger *zap.Logger, redisClient redis.Cmdable, bm *metrics.BusinessMetrics, cipher *encryption.MultiKeyEncryptor) *SourcesHandler {
	h := &SourcesHandler{
		sourceRepo:   sourceRepo,
		overlayRepo:  overlayRepo,
		db:           db,
		redis:        redisClient,
		logger:       logger,
		bm:           bm,
		cipher:       cipher,
		platformGate: OpenPlatformSourceGate{},
	}
	h.adminTokenCopy = h.copyAdminToken
	return h
}

// copyAdminToken dispatches the per-platform copy. Without a database there is nothing to
// copy from, which is not an error for the request.
func (h *SourcesHandler) copyAdminToken(ctx context.Context, platform, adminUserID, channelID string) error {
	if h.db == nil {
		return nil
	}
	switch platform {
	case "youtube":
		return h.copyYouTubeTokenForChannel(ctx, adminUserID, channelID)
	case "kick":
		return h.copyKickTokenForChannel(ctx, adminUserID, channelID)
	}
	return nil
}

// keepRelayWebhook makes config.relay_webhook_url server-owned (ADR-0091): a client value is
// dropped, since discord-listener posts chat to whatever URL is stored, and the stored webhook
// is carried over while the relay still targets the same channel. A new relay channel leaves it
// unset, so discord-listener provisions a webhook in that channel. stored is nil on create.
func keepRelayWebhook(stored, requested map[string]interface{}) {
	delete(requested, models.RelayWebhookURLKey)
	webhook, ok := stored[models.RelayWebhookURLKey]
	storedChannel, _ := stored["relay_channel_id"].(string)
	requestedChannel, _ := requested["relay_channel_id"].(string)
	if ok && storedChannel == requestedChannel {
		requested[models.RelayWebhookURLKey] = webhook
	}
}

// discordConfigChannelKeys are the config fields that name a Discord channel All-Chat will
// act on. Each is attacker-controlled and each is exercised by the SHARED bot, so Discord
// authorizes the bot and never the caller:
//   - inbound_channel_id is the discord:channels:{id} registry key that routes a guild's chat
//     into an overlay (a read capability over that channel).
//   - relay_channel_id is an outbound webhook target that discord-listener provisions and
//     posts chat into (a write capability).
//
// channel_id itself is checked alongside these, since it is what the moderation write-path
// acts on.
var discordConfigChannelKeys = []string{"inbound_channel_id", "relay_channel_id"}

// authorizeDiscordChannels verifies that every Discord channel a request would put to work
// belongs to a guild the user has connected. It returns (0, "") when the request is allowed,
// or an HTTP status plus message when it must be refused.
//
// It fails closed on every uncertainty: an unconfigured guard, a Discord API error and a
// database error all refuse, because "cannot verify" must never read as "allowed". A guild id
// supplied in config is not trusted as the binding — Discord's own answer for the channel is
// authoritative — but a value that contradicts it is refused rather than stored, since a
// mislabelled source would misinform the owner about what they attached. (ADR-0048.)
//
// channelID is the source's primary channel, and is validated (and used for the guild_id
// claim check) only when non-empty. Reconfiguring an existing source passes "" so that a
// primary channel deleted on Discord's side cannot strand the owner: they must still be able
// to turn a relay off, and the stored channel is not what this request changes.
func (h *SourcesHandler) authorizeDiscordChannels(ctx context.Context, userID, channelID string, config map[string]interface{}) (int, string) {
	if h.discordChannels == nil || h.discordGuilds == nil {
		h.logger.Error("Discord source guard unconfigured — refusing Discord source",
			zap.String("user_id", userID))
		return http.StatusServiceUnavailable, "Discord source validation is unavailable, please try again later"
	}

	// channel_id first: its resolved guild is also what a supplied guild_id must match.
	var candidates []string
	if channelID != "" {
		candidates = append(candidates, channelID)
	}
	for _, key := range discordConfigChannelKeys {
		if v, ok := config[key].(string); ok && v != "" && v != channelID {
			candidates = append(candidates, v)
		}
	}

	claimedGuild, _ := config["guild_id"].(string)
	if channelID == "" {
		claimedGuild = "" // no primary channel to compare a claim against
	}
	seen := make(map[string]bool, len(candidates))

	for i, candidate := range candidates {
		if seen[candidate] {
			continue
		}
		seen[candidate] = true

		guildID, err := h.discordChannels.GuildIDForChannel(ctx, candidate)
		switch {
		case errors.Is(err, clients.ErrDiscordChannelNotFound), errors.Is(err, clients.ErrDiscordNoGuild):
			return http.StatusBadRequest, fmt.Sprintf("Discord channel '%s' does not exist or is not a server channel", candidate)
		case errors.Is(err, clients.ErrDiscordForbidden):
			return http.StatusBadRequest, fmt.Sprintf("All-Chat's bot cannot see Discord channel '%s' — re-invite the bot with access to it", candidate)
		case err != nil:
			h.logger.Error("Failed to resolve Discord channel guild",
				zap.String("channel_id", candidate), zap.Error(err))
			return http.StatusServiceUnavailable, "Could not verify the Discord channel right now, please try again"
		}

		// Only the primary channel_id's guild is compared against the claim; the other fields
		// are validated by ownership alone (they may legitimately sit in the same guild).
		if i == 0 && claimedGuild != "" && claimedGuild != guildID {
			return http.StatusBadRequest, "The Discord server does not match the selected channel"
		}

		owns, err := h.discordGuilds.UserOwnsGuild(ctx, userID, guildID)
		if err != nil {
			h.logger.Error("Failed to check Discord guild ownership",
				zap.String("user_id", userID), zap.String("guild_id", guildID), zap.Error(err))
			return http.StatusServiceUnavailable, "Could not verify the Discord server right now, please try again"
		}
		if !owns {
			h.logger.Warn("Refused Discord channel in a guild the user has not connected",
				zap.String("user_id", userID),
				zap.String("channel_id", candidate),
				zap.String("guild_id", guildID))
			return http.StatusForbidden, "You have not connected that Discord server to All-Chat"
		}
	}

	return 0, ""
}

// authorizeFacebookSource verifies the user has connected Facebook — i.e. a
// facebook_oauth_tokens row exists for this exact Page (ADR-0060). Fail closed
// on both the missing row and any DB error: "cannot verify" must never read
// as "allowed". Returns (0, "") when allowed, or an HTTP status plus message.
func (h *SourcesHandler) authorizeFacebookSource(ctx context.Context, userID, pageID string) (int, string) {
	if pageID == "" {
		return http.StatusBadRequest, "facebook requires a page_id (connect your Facebook Page first)"
	}
	if h.db == nil {
		return http.StatusForbidden, "cannot verify Facebook page ownership"
	}
	var exists bool
	err := h.db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM facebook_oauth_tokens WHERE user_id = $1 AND page_id = $2)`,
		userID, pageID,
	).Scan(&exists)
	if err != nil {
		h.logger.Error("Facebook page ownership check failed", zap.String("user_id", userID), zap.String("page_id", pageID), zap.Error(err))
		return http.StatusForbidden, "cannot verify Facebook page ownership"
	}
	if !exists {
		return http.StatusBadRequest, "connect your Facebook Page before adding a Facebook source"
	}
	return 0, ""
}

// authorizeInstagramSource verifies the user has connected Instagram — i.e. an
// instagram_oauth_tokens row exists for this exact IG user (ADR-0062). Fail
// closed on both the missing row and any DB error, mirroring the Facebook
// ownership check above. Returns (0, "") when allowed, or an HTTP status
// plus message.
func (h *SourcesHandler) authorizeInstagramSource(ctx context.Context, userID, igUserID string) (int, string) {
	if igUserID == "" {
		return http.StatusBadRequest, "instagram requires an IG user id (connect your Instagram account first)"
	}
	if h.db == nil {
		return http.StatusForbidden, "cannot verify Instagram account ownership"
	}
	var exists bool
	err := h.db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM instagram_oauth_tokens WHERE user_id = $1 AND ig_user_id = $2)`,
		userID, igUserID,
	).Scan(&exists)
	if err != nil {
		h.logger.Error("Instagram account ownership check failed", zap.String("user_id", userID), zap.String("ig_user_id", igUserID), zap.Error(err))
		return http.StatusForbidden, "cannot verify Instagram account ownership"
	}
	if !exists {
		return http.StatusBadRequest, "connect your Instagram account before adding an Instagram source"
	}
	return 0, ""
}

// setDiscordChannelRegistry writes the channel registry Redis key and publishes an invalidation event.
// The key is set BEFORE the Pub/Sub publish so discord-listener always sees a consistent state.
func (h *SourcesHandler) setDiscordChannelRegistry(ctx context.Context, channelID, overlayID, sourceID string) {
	if h.redis == nil {
		return
	}
	entry := discordChannelEntry{OverlayID: overlayID, SourceID: sourceID}
	data, err := json.Marshal(entry)
	if err != nil {
		h.logger.Warn("Failed to marshal discord channel registry entry",
			zap.String("channel_id", channelID),
			zap.Error(err),
		)
		return
	}
	key := "discord:channels:" + channelID
	if err := h.redis.Set(ctx, key, string(data), 0).Err(); err != nil {
		h.logger.Warn("Failed to set discord channel registry key",
			zap.String("key", key),
			zap.Error(err),
		)
	}
	if err := h.redis.Publish(ctx, "discord:channel:invalidation", channelID).Err(); err != nil {
		h.logger.Warn("Failed to publish discord channel invalidation",
			zap.String("channel_id", channelID),
			zap.Error(err),
		)
	}
}

// delDiscordChannelRegistry removes the channel registry Redis key and publishes an invalidation event.
func (h *SourcesHandler) delDiscordChannelRegistry(ctx context.Context, channelID string) {
	if h.redis == nil {
		return
	}
	key := "discord:channels:" + channelID
	if err := h.redis.Del(ctx, key).Err(); err != nil {
		h.logger.Warn("Failed to delete discord channel registry key",
			zap.String("key", key),
			zap.Error(err),
		)
	}
	if err := h.redis.Publish(ctx, "discord:channel:invalidation", channelID).Err(); err != nil {
		h.logger.Warn("Failed to publish discord channel invalidation",
			zap.String("channel_id", channelID),
			zap.Error(err),
		)
	}
}

// copyYouTubeTokenForChannel copies the admin's YouTube OAuth token to a new channel
// This allows admins to add YouTube channels manually (by link) without OAuth flow
func (h *SourcesHandler) copyYouTubeTokenForChannel(ctx context.Context, adminUserID, newChannelID string) error {
	// Prefer non-expired tokens first, but fall back to any token because the
	// youtube-listener will use the refresh_token to get a fresh access_token on
	// first use. Excluding expired tokens here prevents copy when the access_token
	// has expired but the refresh_token is still valid — blocking detection permanently.
	var existingToken struct {
		AccessToken       string
		RefreshToken      string
		TokenType         string
		Expiry            string // Store as string to avoid timestamp parsing issues
		EncryptionVersion int
	}

	query := `
		SELECT access_token, refresh_token, token_type,
		       expiry::text, encryption_version
		FROM youtube_oauth_tokens
		WHERE user_id = $1
		ORDER BY expiry DESC  -- Prefer tokens that expire furthest in the future
		LIMIT 1
	`

	err := h.db.QueryRow(ctx, query, adminUserID).Scan(
		&existingToken.AccessToken,
		&existingToken.RefreshToken,
		&existingToken.TokenType,
		&existingToken.Expiry,
		&existingToken.EncryptionVersion,
	)

	if err != nil {
		return fmt.Errorf("admin has no YouTube OAuth token - please authorize YouTube first: %w", err)
	}

	insertQuery := `
		INSERT INTO youtube_oauth_tokens (
			user_id, channel_id, access_token, refresh_token,
			token_type, expiry, encryption_version, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6::timestamp, $7, NOW(), NOW())
		ON CONFLICT (user_id, channel_id)
		DO UPDATE SET
			access_token = EXCLUDED.access_token,
			refresh_token = EXCLUDED.refresh_token,
			token_type = EXCLUDED.token_type,
			expiry = EXCLUDED.expiry,
			encryption_version = EXCLUDED.encryption_version,
			updated_at = NOW()
	`

	_, err = h.db.Exec(ctx, insertQuery,
		adminUserID,
		newChannelID,
		existingToken.AccessToken,
		existingToken.RefreshToken,
		existingToken.TokenType,
		existingToken.Expiry,
		existingToken.EncryptionVersion,
	)

	if err != nil {
		return fmt.Errorf("failed to copy YouTube token: %w", err)
	}

	h.logger.Info("Copied YouTube OAuth token for new channel",
		zap.String("admin_user_id", adminUserID),
		zap.String("new_channel_id", newChannelID),
	)

	return nil
}

// copyKickTokenForChannel copies the admin's Kick OAuth token to a new channel.
// If a cipher is configured, the access_token is encrypted before write and
// encryption_version=1 is stored; otherwise plaintext is written with encryption_version=0.
func (h *SourcesHandler) copyKickTokenForChannel(ctx context.Context, adminUserID, newChannelID string) error {
	// Prefer non-expired tokens first, but fall back to any token because the
	// kick-listener will use the refresh_token to get a fresh access_token on
	// first use. Excluding expired tokens here prevents copy when the access_token
	// has expired but the refresh_token is still valid — blocking detection permanently.
	var existingToken struct {
		AccessToken       string
		RefreshToken      string
		TokenType         string
		Expiry            string // Store as string to avoid timestamp parsing issues
		EncryptionVersion int
	}

	query := `
		SELECT access_token, refresh_token, token_type, expiry::text, encryption_version
		FROM kick_oauth_tokens
		WHERE user_id = $1
		ORDER BY expiry DESC  -- Prefer tokens that expire furthest in the future
		LIMIT 1
	`

	err := h.db.QueryRow(ctx, query, adminUserID).Scan(
		&existingToken.AccessToken,
		&existingToken.RefreshToken,
		&existingToken.TokenType,
		&existingToken.Expiry,
		&existingToken.EncryptionVersion,
	)

	if err != nil {
		return fmt.Errorf("admin has no Kick OAuth token - please authorize Kick first: %w", err)
	}

	// Decrypt the source token if it was stored encrypted (so we always work with plaintext).
	plainAccessToken := existingToken.AccessToken
	if existingToken.EncryptionVersion >= 1 {
		if h.cipher == nil {
			return fmt.Errorf("source kick_oauth_token has encryption_version=%d but no cipher configured", existingToken.EncryptionVersion)
		}
		plainAccessToken, err = h.cipher.DecryptString(existingToken.AccessToken)
		if err != nil {
			return fmt.Errorf("failed to decrypt source Kick token: %w", err)
		}
	}

	// Encrypt for the destination row (D-16): use cipher when available.
	writeToken := plainAccessToken
	encryptionVersion := 0
	if h.cipher != nil {
		writeToken, err = h.cipher.EncryptString(plainAccessToken)
		if err != nil {
			return fmt.Errorf("failed to encrypt Kick token for write: %w", err)
		}
		encryptionVersion = 1
	}

	insertQuery := `
		INSERT INTO kick_oauth_tokens (
			user_id, channel_id, access_token, refresh_token,
			token_type, expiry, encryption_version, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6::timestamp, $7, NOW(), NOW())
		ON CONFLICT (user_id, channel_id)
		DO UPDATE SET
			access_token = EXCLUDED.access_token,
			refresh_token = EXCLUDED.refresh_token,
			token_type = EXCLUDED.token_type,
			expiry = EXCLUDED.expiry,
			encryption_version = EXCLUDED.encryption_version,
			updated_at = NOW()
	`

	_, err = h.db.Exec(ctx, insertQuery,
		adminUserID,
		newChannelID,
		writeToken,
		existingToken.RefreshToken,
		existingToken.TokenType,
		existingToken.Expiry,
		encryptionVersion,
	)

	if err != nil {
		return fmt.Errorf("failed to copy Kick token: %w", err)
	}

	h.logger.Info("Copied Kick OAuth token for new channel",
		zap.String("admin_user_id", adminUserID),
		zap.String("new_channel_id", newChannelID),
		zap.Int("encryption_version", encryptionVersion),
	)

	return nil
}

// HandleListSources handles GET /:id/sources
func (h *SourcesHandler) HandleListSources(c *gin.Context) {
	// Get user ID from context
	userID, exists := c.Get("user_id")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	overlayID := c.Param("id")

	// Verify user owns this overlay
	_, err := h.overlayRepo.GetByIDAndUserID(c.Request.Context(), overlayID, userID.(string))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "overlay not found"})
		return
	}

	// Get sources, computing IsOwnChannel for the authenticated user so the frontend can
	// surface the IRC→EventSub re-consent nudge for channels this user can re-authorize.
	sources, err := h.sourceRepo.ListByOverlayIDForUser(c.Request.Context(), overlayID, userID.(string))
	if err != nil {
		h.logger.Error("Failed to list sources", zap.Error(err), zap.String("overlay_id", overlayID))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list sources"})
		return
	}

	// Ensure we always return an array, even if empty
	if sources == nil {
		sources = []*models.ChatSource{}
	}

	h.annotateParkedDiscovery(c.Request.Context(), sources)

	c.JSON(http.StatusOK, sources)
}

// platformStatusSnapshotKey is where a listener stores a channel's last-known connection
// status. Pinned here rather than imported: overlay-manager does not depend on the
// listener modules, and each listener owns its own copy of the status package.
// Producer: snapshotKey in services/youtube-listener-innertube/status/publisher.go.
func platformStatusSnapshotKey(platform, channelID string) string {
	return fmt.Sprintf("platform:status:%s:%s", platform, channelID)
}

// platformStatusSnapshot is the subset of a stored status message this handler reads.
type platformStatusSnapshot struct {
	Status string `json:"status"`
}

// annotateParkedDiscovery fills in DiscoveryStatus for every source whose last-known
// status snapshot says its discovery is parked. Only "paused" is propagated: it is the
// one state the streamer has to act on (chat monitor → Rediscover), and the ordinary
// connected/offline lifecycle would be dashboard noise.
//
// Every failure leaves the field empty and the request succeeds. The sources come from
// Postgres and are useful on their own, while Redis is HA behind Sentinel and can refuse
// reads under node loss — losing the annotation is much cheaper than losing the list.
func (h *SourcesHandler) annotateParkedDiscovery(ctx context.Context, sources []*models.ChatSource) {
	if h.redis == nil || len(sources) == 0 {
		return
	}

	keys := make([]string, len(sources))
	for i, source := range sources {
		keys[i] = platformStatusSnapshotKey(source.Platform, source.ChannelID)
	}

	snapshots, err := h.redis.MGet(ctx, keys...).Result()
	if err != nil {
		h.logger.Warn("Failed to read platform status snapshots", zap.Error(err))
		return
	}

	for i, raw := range snapshots {
		value, ok := raw.(string)
		if !ok {
			continue // no snapshot for this channel: state unknown, leave it omitted
		}
		var snapshot platformStatusSnapshot
		if err := json.Unmarshal([]byte(value), &snapshot); err != nil {
			h.logger.Warn("Failed to parse platform status snapshot",
				zap.String("key", keys[i]), zap.Error(err))
			continue
		}
		if snapshot.Status == "paused" {
			sources[i].DiscoveryStatus = snapshot.Status
		}
	}
}

// HandleAddSource handles POST /:id/sources
func (h *SourcesHandler) HandleAddSource(c *gin.Context) {
	// Get user ID from context
	userID, exists := c.Get("user_id")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	overlayID := c.Param("id")

	// Verify user owns this overlay
	_, err := h.overlayRepo.GetByIDAndUserID(c.Request.Context(), overlayID, userID.(string))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "overlay not found"})
		return
	}

	var req struct {
		Platform      string                 `json:"platform" binding:"required"`
		ChannelID     string                 `json:"channel_id" binding:"required"`
		ChannelName   string                 `json:"channel_name"`
		ChannelHandle string                 `json:"channel_handle"`
		Config        map[string]interface{} `json:"config"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Use channel_id as channel_name if not provided
	channelName := req.ChannelName
	if channelName == "" {
		channelName = req.ChannelID
	}

	// Rollout gate (ADR-0008): the expansion platforms (owncast, goodgame, picarto,
	// facebook, instagram) ship behind a per-platform feature_gates row seeded
	// premium-only (and early access while an upstream app awaits approval), so a
	// new listener rolls out to a cohort instead of every overlay at once. Fail
	// closed on a lookup error: "cannot verify" must never
	// read as "allowed".
	if allowed, gateErr := h.platformSourceAllowed(c.Request.Context(), userID.(string), req.Platform); gateErr != nil {
		h.logger.Warn("platform source gate check failed; refusing",
			zap.String("platform", req.Platform), zap.Error(gateErr))
		c.JSON(http.StatusForbidden, gin.H{"error": "cannot verify platform availability"})
		return
	} else if !allowed {
		c.JSON(http.StatusForbidden, gin.H{"error": req.Platform + " sources are not available for your account yet"})
		return
	}
	// For Twitch, validate that channel_id is a valid username (lowercase alphanumeric + underscore)
	// This prevents display names from being stored (e.g., "شوشو" instead of "shahin200x")
	channelID := req.ChannelID
	if req.Platform == "twitch" {
		// Twitch usernames must be lowercase alphanumeric + underscore only
		channelID = strings.ToLower(strings.TrimSpace(channelID))

		// Basic validation: only allow alphanumeric and underscore
		for _, r := range channelID {
			if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_') {
				c.JSON(http.StatusBadRequest, gin.H{
					"error": fmt.Sprintf("Invalid Twitch username: '%s'. Twitch usernames can only contain lowercase letters, numbers, and underscores.", channelID),
				})
				return
			}
		}
	}

	// TikTok handles are lowercase, and TikTok's lookups are case-sensitive: "MrBeast"
	// returns user_not_found where "mrbeast" resolves, so a mixed-case handle is never live.
	// A pasted "@handle" loses its @. Altstream usernames are case-insensitive and keyed
	// lowercased (ADR-0082). Both charsets are checked by source.Validate below.
	if req.Platform == "tiktok" || req.Platform == "altstream" {
		channelID = strings.ToLower(strings.TrimSpace(channelID))
	}
	if req.Platform == "tiktok" {
		channelID = strings.TrimPrefix(channelID, "@")
	}

	// For Kick, validate that channel_id is a valid slug (not a numeric ID)
	// Kick channel IDs should be usernames like "xqc", not numeric IDs like "52390613"
	if req.Platform == "kick" {
		channelID = strings.TrimSpace(channelID)

		// Check if it's purely numeric (invalid for Kick slugs)
		isNumeric := true
		for _, r := range channelID {
			if r < '0' || r > '9' {
				isNumeric = false
				break
			}
		}

		if isNumeric {
			c.JSON(http.StatusBadRequest, gin.H{
				"error": fmt.Sprintf("Invalid Kick channel ID: '%s'. Kick requires a username/slug (like 'xqc'), not a numeric ID. Please provide the channel username.", channelID),
			})
			return
		}
	}

	// For shared_overlay, validate the caller has an accepted share granting access to this overlay.
	// Uses a direct DB query against share_requests (same DB, no cross-service call needed).
	if req.Platform == "shared_overlay" {
		if h.db == nil {
			c.JSON(http.StatusForbidden, gin.H{
				"error": "no accepted share relationship for this overlay",
			})
			return
		}

		var shareCount int
		dbErr := h.db.QueryRow(c.Request.Context(),
			`SELECT COUNT(*) FROM share_requests
			 WHERE sender_overlay_id = $1
			   AND recipient_user_id = $2
			   AND status = 'accepted'`,
			channelID, userID.(string),
		).Scan(&shareCount)
		if dbErr != nil || shareCount == 0 {
			c.JSON(http.StatusForbidden, gin.H{
				"error": "no accepted share relationship for this overlay",
			})
			return
		}

		// Fetch overlay name to use as channel_name (not the raw UUID)
		var overlayName string
		if nameErr := h.db.QueryRow(c.Request.Context(),
			`SELECT name FROM overlays WHERE id = $1`, channelID,
		).Scan(&overlayName); nameErr == nil {
			channelName = overlayName
		}
		// If fetch fails, channelName retains the fallback value (channel_id) — acceptable
	}

	// Owncast sources carry the INSTANCE URL, not a channel name (ADR-0058):
	// an Owncast instance serves one stream, so the URL is the channel.
	// Validate and normalize it, then resolve the display name from the
	// instance's own /api/config. A fetch failure falls back to the URL
	// hostname and does NOT fail the add — instances go offline independently
	// and a temporarily-down server must still be addable.
	if req.Platform == "owncast" {
		normalized, normErr := normalizeOwncastInstanceURL(channelID)
		if normErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": normErr.Error()})
			return
		}
		channelID = normalized

		if channelName == "" || channelName == req.ChannelID {
			channelName = h.resolveOwncastName(c.Request.Context(), normalized)
		}
	}

	// Discord sources are acted on by the shared bot, which Discord authorizes instead of the
	// caller — so nothing upstream refuses a channel the caller has no claim to. Verify guild
	// ownership here, fail closed. (ADR-0048.)
	if req.Platform == "discord" {
		if status, msg := h.authorizeDiscordChannels(c.Request.Context(), userID.(string), channelID, req.Config); status != 0 {
			c.JSON(status, gin.H{"error": msg})
			return
		}
	}

	// Facebook sources are the streamer's own Page (ADR-0060): channel_id is
	// the Page id resolved at OAuth callback time, and the write path acts
	// with the stored Page token. A caller with no facebook_oauth_tokens row
	// has no provable claim on the Page, so the add fails closed — same shape
	// as the other OAuth platforms' "connect first" state, but checked here
	// rather than at the platform, because Graph would happily accept a call
	// for any Page id with any valid token of the same app.
	if req.Platform == "facebook" {
		if status, msg := h.authorizeFacebookSource(c.Request.Context(), userID.(string), channelID); status != 0 {
			c.JSON(status, gin.H{"error": msg})
			return
		}
	}

	// Instagram sources are the streamer's own IG account (ADR-0062): channel_id
	// is the IG user id resolved at OAuth callback time. Same fail-closed shape
	// as the Facebook check above.
	if req.Platform == "instagram" {
		if status, msg := h.authorizeInstagramSource(c.Request.Context(), userID.(string), channelID); status != 0 {
			c.JSON(status, gin.H{"error": msg})
			return
		}
	}

	if req.Platform == "youtube" {
		if msg := validateVerticalCompanion(req.Config); msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": msg})
			return
		}
		if status, body := h.checkStreamSelection(c.Request.Context(), userID.(string), nil, req.Config); status != 0 {
			c.JSON(status, body)
			return
		}
		if status, body := h.normalizeYouTubeConfig(c.Request.Context(), userID.(string), channelID, nil, req.Config); status != 0 {
			c.JSON(status, body)
			return
		}
	}

	var channelHandle *string
	if req.ChannelHandle != "" {
		channelHandle = &req.ChannelHandle
	}

	sourceConfig := make(map[string]interface{})
	if req.Config != nil {
		sourceConfig = req.Config
	}
	keepRelayWebhook(nil, sourceConfig)

	source := &models.ChatSource{
		OverlayID:     overlayID,
		Platform:      req.Platform,
		ChannelID:     channelID,
		ChannelName:   channelName,
		ChannelHandle: channelHandle,
		AuthRequired:  req.Platform == "youtube", // YouTube requires OAuth
		Config:        sourceConfig,
		IsActive:      req.Platform == "shared_overlay", // shared_overlay is immediately active (share already accepted); other platforms activated by listeners
	}

	// Validate
	if err := source.Validate(); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Create in database
	if err := h.sourceRepo.Create(c.Request.Context(), source); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create source"})
		return
	}

	// For Discord sources, register the channel in Redis so discord-listener
	// can route incoming messages to the correct overlay.
	// The registry key is written BEFORE the Pub/Sub invalidation event.
	if req.Platform == "discord" {
		// Extract inbound_channel_id from the source config (or fall back to channel_id).
		inboundChannelID := channelID
		if v, ok := source.Config["inbound_channel_id"].(string); ok && v != "" {
			inboundChannelID = v
		}
		h.setDiscordChannelRegistry(c.Request.Context(), inboundChannelID, overlayID, source.ID)
	}

	// A copied row labels a credential Google or Kick issued for the caller's own account as
	// another channel's, and youtube_oauth_tokens rows are read as proof that a user controls a
	// channel (shared/youtubetoken OwnerYouTubeAnchor). Any user could reach this route, so the
	// copy is limited to the admin sessions it was written for. An impersonation token carries
	// the admin role but the target's user id, so it would file the target's token instead.
	isAdminSelf := middleware.IsAdminSession(c) && c.GetString("impersonated_by") == ""
	if (req.Platform == "youtube" || req.Platform == "kick") && h.adminTokenCopy != nil && isAdminSelf {
		if err := h.adminTokenCopy(c.Request.Context(), req.Platform, userID.(string), channelID); err != nil {
			// The source exists either way; without the copy the admin authenticates via OAuth.
			h.logger.Warn("Failed to copy admin token for new channel",
				zap.String("platform", req.Platform),
				zap.String("user_id", userID.(string)),
				zap.String("channel_id", channelID),
				zap.Error(err),
			)
		}
	}

	if h.bm != nil {
		h.bm.RecordSourceOperation("create", req.Platform, "success")
	}

	c.JSON(http.StatusCreated, source)
}

// HandleDeleteSource handles DELETE /:id/sources/:source_id
func (h *SourcesHandler) HandleDeleteSource(c *gin.Context) {
	// Get user ID from context
	userID, exists := c.Get("user_id")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	overlayID := c.Param("id")
	sourceID := c.Param("source_id")

	// Verify user owns this overlay
	_, err := h.overlayRepo.GetByIDAndUserID(c.Request.Context(), overlayID, userID.(string))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "overlay not found"})
		return
	}

	// Verify source belongs to this overlay
	source, err := h.sourceRepo.GetByID(c.Request.Context(), sourceID)
	if err != nil || source.OverlayID != overlayID {
		c.JSON(http.StatusNotFound, gin.H{"error": "source not found"})
		return
	}

	// Delete source
	if err := h.sourceRepo.Delete(c.Request.Context(), sourceID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete source"})
		return
	}

	// For Discord sources, remove the channel registry key from Redis so
	// discord-listener stops routing messages to the now-deleted overlay.
	if source.Platform == "discord" {
		inboundChannelID := source.ChannelID
		if v, ok := source.Config["inbound_channel_id"].(string); ok && v != "" {
			inboundChannelID = v
		}
		h.delDiscordChannelRegistry(c.Request.Context(), inboundChannelID)
	}

	if h.bm != nil {
		h.bm.RecordSourceOperation("delete", source.Platform, "success")
	}

	c.Status(http.StatusNoContent)
}

// HandleUpdateSourceConfig handles PATCH /:id/sources/:source_id
// It verifies overlay ownership, then updates the config JSONB field.
func (h *SourcesHandler) HandleUpdateSourceConfig(c *gin.Context) {
	userID, exists := c.Get("user_id")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	overlayID := c.Param("id")
	sourceID := c.Param("source_id")

	// Verify user owns this overlay
	_, err := h.overlayRepo.GetByIDAndUserID(c.Request.Context(), overlayID, userID.(string))
	if err != nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "overlay not found or access denied"})
		return
	}

	var req struct {
		Config map[string]interface{} `json:"config"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if req.Config == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "config is required"})
		return
	}

	// Owning the overlay in the path is not enough: UpdateConfig is keyed on source_id alone,
	// so without this the caller could patch a source belonging to someone else's overlay.
	source, err := h.sourceRepo.GetByID(c.Request.Context(), sourceID)
	if err != nil || source == nil || source.OverlayID != overlayID {
		c.JSON(http.StatusNotFound, gin.H{"error": "source not found on this overlay"})
		return
	}

	// A Discord relay/inbound target can be introduced by PATCH just as easily as at create
	// time, so it needs the same ownership guard. Only the channels named in THIS request are
	// validated — the stored primary channel was checked when the source was created. (ADR-0048.)
	if source.Platform == "discord" {
		if status, msg := h.authorizeDiscordChannels(c.Request.Context(), userID.(string), "", req.Config); status != 0 {
			c.JSON(status, gin.H{"error": msg})
			return
		}
	}

	// Validate stream_select if present (YouTube stream selection strategy)
	if strategy, ok := req.Config["stream_select"].(string); ok && strategy != "" {
		validStrategies := map[string]bool{
			"first_found":     true,
			"most_viewers":    true,
			"fewest_viewers":  true,
			"title_match":     true,
			"title_match_all": true,
			"all":             true,
		}
		if !validStrategies[strategy] {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid stream_select strategy: %s", strategy)})
			return
		}
		if strategy == "title_match" || strategy == "title_match_all" {
			match, _ := req.Config["stream_match"].(string)
			if strings.TrimSpace(match) == "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "stream_match is required when stream_select uses title matching"})
				return
			}
		}
	}

	if source.Platform == "youtube" {
		if msg := validateVerticalCompanion(req.Config); msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": msg})
			return
		}
		if status, body := h.checkStreamSelection(c.Request.Context(), userID.(string), source.Config, req.Config); status != 0 {
			c.JSON(status, body)
			return
		}
		if status, body := h.normalizeYouTubeConfig(c.Request.Context(), userID.(string), source.ChannelID, source.Config, req.Config); status != 0 {
			c.JSON(status, body)
			return
		}
	}

	keepRelayWebhook(source.Config, req.Config)

	if err := h.sourceRepo.UpdateConfig(c.Request.Context(), sourceID, req.Config); err != nil {
		h.logger.Error("Failed to update source config",
			zap.String("source_id", sourceID),
			zap.Error(err),
		)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update config"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "config updated"})
}

// HandleAddSourceAuto handles POST /internal/overlays/:id/sources/auto
// This is an internal endpoint called by auth-service after OAuth flow
func (h *SourcesHandler) HandleAddSourceAuto(c *gin.Context) {
	// Get user ID from JWT context (set by auth middleware)
	userID, exists := c.Get("user_id")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	overlayID := c.Param("id")

	// Verify user owns this overlay
	_, err := h.overlayRepo.GetByIDAndUserID(c.Request.Context(), overlayID, userID.(string))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "overlay not found"})
		return
	}

	var req struct {
		Platform      string `json:"platform" binding:"required"`
		ChannelID     string `json:"channel_id" binding:"required"`
		ChannelName   string `json:"channel_name"`
		ChannelHandle string `json:"channel_handle"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Use channel_id as channel_name if not provided
	channelName := req.ChannelName
	if channelName == "" {
		channelName = req.ChannelID
	}

	// Rollout gate (ADR-0008), same check as HandleAddSource: the OAuth-driven
	// auto-add must clear the same per-platform gate a manual add does.
	if allowed, gateErr := h.platformSourceAllowed(c.Request.Context(), userID.(string), req.Platform); gateErr != nil {
		h.logger.Warn("platform source gate check failed; refusing",
			zap.String("platform", req.Platform), zap.Error(gateErr))
		c.JSON(http.StatusForbidden, gin.H{"error": "cannot verify platform availability"})
		return
	} else if !allowed {
		c.JSON(http.StatusForbidden, gin.H{"error": req.Platform + " sources are not available for your account yet"})
		return
	}
	// For Twitch, validate that channel_id is a valid username (lowercase alphanumeric + underscore)
	// This prevents display names from being stored (e.g., "شوشو" instead of "shahin200x")
	channelID := req.ChannelID
	if req.Platform == "twitch" {
		// Twitch usernames must be lowercase alphanumeric + underscore only
		channelID = strings.ToLower(strings.TrimSpace(channelID))

		// Basic validation: only allow alphanumeric and underscore
		for _, r := range channelID {
			if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_') {
				c.JSON(http.StatusBadRequest, gin.H{
					"error": fmt.Sprintf("Invalid Twitch username: '%s'. Twitch usernames can only contain lowercase letters, numbers, and underscores.", channelID),
				})
				return
			}
		}
	}

	// See HandleAddSource: TikTok lookups are case-sensitive and handles are lowercase.
	if req.Platform == "tiktok" {
		channelID = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(channelID)), "@")
	}

	// For Kick, validate that channel_id is a valid slug (not a numeric ID)
	// Kick channel IDs should be usernames like "xqc", not numeric IDs like "52390613"
	if req.Platform == "kick" {
		channelID = strings.TrimSpace(channelID)

		// Check if it's purely numeric (invalid for Kick slugs)
		isNumeric := true
		for _, r := range channelID {
			if r < '0' || r > '9' {
				isNumeric = false
				break
			}
		}

		if isNumeric {
			c.JSON(http.StatusBadRequest, gin.H{
				"error": fmt.Sprintf("Invalid Kick channel ID: '%s'. Kick requires a username/slug (like 'xqc'), not a numeric ID. Please provide the channel username.", channelID),
			})
			return
		}
	}

	// This endpoint serves the OAuth callback (twitch/youtube/kick) and has no legitimate
	// Discord caller — Discord connects through auth-service's bot-invite flow, which writes
	// discord_guilds rather than overlay sources. A source row alone is enough to make a
	// channel moderatable, so refuse outright instead of running an add-source guard here.
	if req.Platform == "discord" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "discord sources cannot be added through this endpoint"})
		return
	}

	// Facebook: same fail-closed ownership check as HandleAddSource (ADR-0060).
	if req.Platform == "facebook" {
		if status, msg := h.authorizeFacebookSource(c.Request.Context(), userID.(string), channelID); status != 0 {
			c.JSON(status, gin.H{"error": msg})
			return
		}
	}

	var channelHandle *string
	if req.ChannelHandle != "" {
		channelHandle = &req.ChannelHandle
	}

	source := &models.ChatSource{
		OverlayID:     overlayID,
		Platform:      req.Platform,
		ChannelID:     channelID,
		ChannelName:   channelName,
		ChannelHandle: channelHandle,
		AuthRequired:  req.Platform == "youtube" || req.Platform == "kick" || req.Platform == "facebook",
		Config:        make(map[string]interface{}),
		IsActive:      true,
	}

	// Validate
	if err := source.Validate(); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Idempotent create-or-update: re-connecting an already-configured channel (e.g. to grant
	// the EventSub chat scopes) must succeed, not fail on the UNIQUE(overlay_id, platform,
	// channel_id) constraint. Otherwise the OAuth flow stores the new scopes but the frontend
	// shows a spurious "failed to add source" error.
	if err := h.sourceRepo.CreateOrUpdateAuto(c.Request.Context(), source); err != nil {
		h.logger.Error("Failed to upsert source (auto)",
			zap.String("overlay_id", overlayID),
			zap.String("platform", source.Platform),
			zap.Error(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to add source"})
		return
	}

	c.JSON(http.StatusOK, source)
}

// RegisterRoutes registers source routes
// Note: Must be registered on the overlay detail routes (/:id/sources)
func (h *SourcesHandler) RegisterRoutes(router gin.IRouter) {
	router.GET("/sources", h.HandleListSources)
	router.POST("/sources", h.HandleAddSource)
	router.DELETE("/sources/:source_id", h.HandleDeleteSource)
}

// RegisterInternalRoutes registers internal source routes (called by other services)
func (h *SourcesHandler) RegisterInternalRoutes(router gin.IRouter) {
	router.POST("/sources/auto", h.HandleAddSourceAuto)
}

// owncastConfigResponse is the subset of /api/config the name resolution uses.
type owncastConfigResponse struct {
	Name string `json:"name"`
}

// normalizeOwncastInstanceURL validates that a channel_id is an http(s) base
// URL and normalizes it: lowercase host, no trailing slash, no path, no
// fragment, no credentials. Anything else is rejected with 400 (ADR-0058).
func normalizeOwncastInstanceURL(input string) (string, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return "", fmt.Errorf("Owncast instance URL is required")
	}
	lower := strings.ToLower(input)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return "", fmt.Errorf("invalid Owncast instance URL '%s': must start with http:// or https://", input)
	}
	u, err := url.Parse(input)
	if err != nil {
		return "", fmt.Errorf("invalid Owncast instance URL '%s': %w", input, err)
	}
	if u.Host == "" {
		return "", fmt.Errorf("invalid Owncast instance URL '%s': missing host", input)
	}
	if u.Fragment != "" {
		return "", fmt.Errorf("invalid Owncast instance URL '%s': must not carry a fragment", input)
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("invalid Owncast instance URL '%s': must be a bare base URL without a path", input)
	}
	if u.User != nil {
		return "", fmt.Errorf("invalid Owncast instance URL '%s': must not carry credentials", input)
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

// resolveOwncastName fetches <instance>/api/config and returns its server
// name. On any failure it falls back to the URL hostname and never errors:
// a down instance must not block adding the source (ADR-0058).
func (h *SourcesHandler) resolveOwncastName(ctx context.Context, instanceURL string) string {
	fallback := instanceURL
	if u, err := url.Parse(instanceURL); err == nil && u.Host != "" {
		fallback = u.Host
	}
	if h.httpClient == nil {
		return fallback
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, instanceURL+"/api/config", nil)
	if err != nil {
		h.logger.Warn("Owncast /api/config request invalid; using hostname as channel name",
			zap.String("instance", instanceURL), zap.Error(err))
		return fallback
	}
	resp, err := h.httpClient.Do(req)
	if err != nil {
		h.logger.Warn("Owncast /api/config unreachable; using hostname as channel name",
			zap.String("instance", instanceURL), zap.Error(err))
		return fallback
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		h.logger.Warn("Owncast /api/config returned non-200; using hostname as channel name",
			zap.String("instance", instanceURL), zap.Int("status", resp.StatusCode))
		return fallback
	}
	var cfg owncastConfigResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&cfg); err != nil || cfg.Name == "" {
		h.logger.Warn("Owncast /api/config response unusable; using hostname as channel name",
			zap.String("instance", instanceURL), zap.Error(err))
		return fallback
	}
	return cfg.Name
}
