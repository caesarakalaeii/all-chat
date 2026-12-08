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

package innertube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"go.uber.org/zap"
)

// ErrStreamEnded reports that a video has no live chat to poll and never will
// again: the /next API returned no continuation, or returned one marked isReplay.
//
// Callers need this separated from every other GetInitialContinuation failure
// because it is the only permanent one. A 429 or a network blip means try again;
// an ended stream means stop asking. Conflating the two is what produced the
// AllChatYouTubeDiscoveryRetryStorm incident, where a pinned video that had ended
// was re-probed on every discovery attempt forever.
var ErrStreamEnded = errors.New("stream has ended: no live chat continuation")

// Stream selection strategy constants
const (
	StrategyFirstFound    = "first_found"
	StrategyMostViewers   = "most_viewers"
	StrategyFewestViewers = "fewest_viewers"
	StrategyTitleMatch    = "title_match"
	StrategyAll           = "all"
	StrategyTitleMatchAll = "title_match_all"
)

// ValidStrategies contains all recognized stream selection strategies.
var ValidStrategies = map[string]bool{
	StrategyFirstFound:    true,
	StrategyMostViewers:   true,
	StrategyFewestViewers: true,
	StrategyTitleMatch:    true,
	StrategyAll:           true,
	StrategyTitleMatchAll: true,
}

// IsMultiStreamStrategy returns true for strategies that start pollers for multiple streams.
func IsMultiStreamStrategy(strategy string) bool {
	return strategy == StrategyAll || strategy == StrategyTitleMatchAll
}

// LiveStreamCandidate represents a discovered live stream with metadata
// used for selection when a channel has multiple concurrent streams.
type LiveStreamCandidate struct {
	VideoID     string
	Title       string
	ViewerCount int // -1 if unknown
}

// Discovery handles YouTube live stream discovery from channel pages
type Discovery struct {
	httpClient    *http.Client
	logger        *zap.Logger
	apiKey        string
	clientVersion string
}

// NewDiscovery creates a new Discovery instance
func NewDiscovery(httpClient *http.Client, logger *zap.Logger, cfg ClientConfig) *Discovery {
	if cfg.APIKey == "" {
		cfg.APIKey = DefaultAPIKey
	}
	if cfg.ClientVersion == "" {
		cfg.ClientVersion = DefaultClientVersion
	}
	return &Discovery{
		httpClient:    httpClient,
		logger:        logger,
		apiKey:        cfg.APIKey,
		clientVersion: cfg.ClientVersion,
	}
}

// browseLiveCandidates calls the InnerTube Browse API for a channel's streams
// tab and returns all currently-live stream candidates found via the LIVE badge.
func (d *Discovery) browseLiveCandidates(ctx context.Context, channelID string) ([]LiveStreamCandidate, error) {
	browseURL := fmt.Sprintf("https://www.youtube.com/youtubei/v1/browse?key=%s", d.apiKey)
	payload := map[string]interface{}{
		"context": map[string]interface{}{
			"client": map[string]interface{}{
				"clientName":    "WEB",
				"clientVersion": d.clientVersion,
			},
		},
		"browseId": channelID,
		"params":   "EgdzdHJlYW1z8gYECgJ6AA%3D%3D", // "streams" tab
	}

	jsonPayload, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal request payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, browseURL, bytes.NewReader(jsonPayload))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/122.0.0.0 Safari/537.36")

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch channel browse data: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}

	var browseResponse map[string]interface{}
	if err := json.Unmarshal(body, &browseResponse); err != nil {
		return nil, fmt.Errorf("parse browse response: %w", err)
	}

	// Collect live stream candidates from the browse response using the LIVE badge.
	// The player API (/youtubei/v1/player) is blocked by YouTube bot-detection on
	// datacenter IPs (returns LOGIN_REQUIRED with no videoDetails), so we read the
	// LIVE badge directly out of the browse response. YouTube serves two schemas
	// during their 2026 view-model migration; collectLiveCandidatesFromBrowse
	// handles both.
	return collectLiveCandidatesFromBrowse(browseResponse), nil
}

// DiscoverLiveStream discovers the live video ID for a given channel ID.
// Uses the InnerTube Browse API to list recent streams, then applies the
// given selection strategy to choose among multiple concurrent streams.
// strategy defaults to "most_viewers" if empty (issue #473): the old
// "first_found" default grabbed candidates[0] in browse order, which on
// multi-stream channels is often a low-engagement simulcast (e.g. a
// 1-viewer vertical stream) with little or no chat, leaving the overlay
// "connected but empty". The main stream is the most-watched one.
// matchTerm is only used with "title_match" strategy.
func (d *Discovery) DiscoverLiveStream(ctx context.Context, channelID, strategy, matchTerm string) (string, error) {
	videoIDs, err := d.DiscoverLiveStreams(ctx, channelID, strategy, matchTerm, CompanionOff)
	if err != nil {
		return "", err
	}
	return videoIDs[0], nil
}

// DiscoverAllLiveStreams discovers all live video IDs for a given channel.
// Used by multi-stream strategies ("all", "title_match_all").
// When titleFilter is non-empty, only streams whose title contains the
// keyword (case-insensitive) are returned.
func (d *Discovery) DiscoverAllLiveStreams(ctx context.Context, channelID, titleFilter string) ([]string, error) {
	d.logger.Info("discovering all live streams",
		zap.String("channel_id", channelID),
		zap.String("title_filter", titleFilter),
	)

	candidates, err := d.browseLiveCandidates(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("no live streams found for channel %s", channelID)
	}

	// Apply optional title filter
	if titleFilter != "" {
		lower := strings.ToLower(titleFilter)
		filtered := candidates[:0]
		for _, c := range candidates {
			if strings.Contains(strings.ToLower(c.Title), lower) {
				filtered = append(filtered, c)
			}
		}
		if len(filtered) == 0 {
			return nil, fmt.Errorf("no live streams matching %q found for channel %s", titleFilter, channelID)
		}
		candidates = filtered
	}

	videoIDs := make([]string, len(candidates))
	for i, c := range candidates {
		videoIDs[i] = c.VideoID
	}

	d.logger.Info("discovered all live streams",
		zap.String("channel_id", channelID),
		zap.String("title_filter", titleFilter),
		zap.Int("count", len(videoIDs)),
		zap.Strings("video_ids", videoIDs),
	)
	return videoIDs, nil
}

// SelectStream applies the given strategy to choose a stream from candidates.
func SelectStream(candidates []LiveStreamCandidate, strategy, matchTerm string) (LiveStreamCandidate, error) {
	if len(candidates) == 0 {
		return LiveStreamCandidate{}, fmt.Errorf("no candidates")
	}

	// Only an explicit title match may land on a vertical-looking broadcast; every other
	// strategy is after the main stream, and its vertical twin is a companion instead.
	if strategy != StrategyTitleMatch {
		candidates = preferLandscape(candidates)
	}

	switch strategy {
	case StrategyFirstFound:
		return candidates[0], nil

	case StrategyFewestViewers:
		best := candidates[0]
		for _, c := range candidates[1:] {
			// Prefer known viewer counts over unknown (-1)
			if best.ViewerCount < 0 || (c.ViewerCount >= 0 && c.ViewerCount < best.ViewerCount) {
				best = c
			}
		}
		return best, nil

	case StrategyTitleMatch:
		if matchTerm == "" {
			return candidates[0], nil
		}
		lower := strings.ToLower(matchTerm)
		for _, c := range candidates {
			if strings.Contains(strings.ToLower(c.Title), lower) {
				return c, nil
			}
		}
		// No title match found — fall back to first
		return candidates[0], nil

	case StrategyMostViewers, "":
		fallthrough
	default:
		// most_viewers is the default for empty/unknown strategies (issue #473):
		// on multi-stream channels first_found grabbed candidates[0] in browse
		// order, often a low-engagement simulcast with little/no chat.
		best := candidates[0]
		for _, c := range candidates[1:] {
			if c.ViewerCount > best.ViewerCount {
				best = c
			}
		}
		return best, nil
	}
}

// checkIsLiveViaPlayer uses the InnerTube player API to check if a video is currently live.
// Returns true only when videoDetails.isLive is explicitly true.
// Works for restricted/members-only channels (returns isLive even when status=UNPLAYABLE).
func (d *Discovery) checkIsLiveViaPlayer(ctx context.Context, videoID string) (bool, error) {
	playerURL := fmt.Sprintf("https://www.youtube.com/youtubei/v1/player?key=%s", d.apiKey)
	payload := map[string]interface{}{
		"context": map[string]interface{}{
			"client": map[string]interface{}{
				"clientName":    "WEB",
				"clientVersion": d.clientVersion,
			},
		},
		"videoId": videoID,
	}
	jsonPayload, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, playerURL, bytes.NewReader(jsonPayload))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/122.0.0.0 Safari/537.36")

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return false, err
	}

	var playerResp map[string]interface{}
	if err := json.Unmarshal(body, &playerResp); err != nil {
		return false, err
	}

	videoDetails, _ := playerResp["videoDetails"].(map[string]interface{})
	isLive, _ := videoDetails["isLive"].(bool)
	return isLive, nil
}

// collectLiveCandidatesFromBrowse recursively finds live stream candidates in a
// browse response. Supports two schemas YouTube emits side-by-side during their
// migration to "view models":
//
//   - Legacy videoRenderer schema — videoId plus
//     thumbnailOverlays[].thumbnailOverlayTimeStatusRenderer.style == "LIVE".
//   - New lockupViewModel schema (rolled out cluster-wide in 2026) — contentId
//     plus contentType == "LOCKUP_CONTENT_TYPE_VIDEO" plus a nested badge with
//     thumbnailBadgeViewModel.badgeStyle == "THUMBNAIL_OVERLAY_BADGE_STYLE_LIVE".
//
// Without the lockupViewModel path, discovery returns zero candidates for every
// channel once YouTube switches a region to the new schema, breaking all
// YouTube stream detection. Both walks share a single dedup set keyed by video ID.
// maxCollectDepth caps recursion depth for the collect* helpers. YouTube
// browse responses can be deeply nested; without a cap a malformed or
// pathologically nested payload can exhaust the goroutine stack (audit L22).
const maxCollectDepth = 20

func collectLiveCandidatesFromBrowse(data interface{}) []LiveStreamCandidate {
	var candidates []LiveStreamCandidate
	seen := map[string]struct{}{}
	var collect func(interface{}, int)
	collect = func(data interface{}, depth int) {
		if len(candidates) >= 5 || depth > maxCollectDepth {
			return
		}
		switch v := data.(type) {
		case map[string]interface{}:
			// Legacy schema: videoRenderer with thumbnailOverlayTimeStatusRenderer
			if videoID, ok := v["videoId"].(string); ok && videoID != "" {
				if isLiveLegacyRenderer(v) {
					if _, exists := seen[videoID]; !exists {
						seen[videoID] = struct{}{}
						candidates = append(candidates, LiveStreamCandidate{
							VideoID:     videoID,
							Title:       extractTitle(v),
							ViewerCount: extractViewerCount(v),
						})
					}
				}
			}
			// New schema: lockupViewModel with thumbnailBadgeViewModel
			if contentID, ok := v["contentId"].(string); ok && contentID != "" {
				if ct, _ := v["contentType"].(string); ct == "LOCKUP_CONTENT_TYPE_VIDEO" && isLiveLockupViewModel(v) {
					if _, exists := seen[contentID]; !exists {
						seen[contentID] = struct{}{}
						candidates = append(candidates, LiveStreamCandidate{
							VideoID:     contentID,
							Title:       extractLockupTitle(v),
							ViewerCount: extractLockupViewerCount(v),
						})
					}
				}
			}
			for _, val := range v {
				collect(val, depth+1)
			}
		case []interface{}:
			for _, item := range v {
				collect(item, depth+1)
			}
		}
	}
	collect(data, 0)
	return candidates
}

// isLiveLegacyRenderer reports whether a videoRenderer-shaped map carries the
// legacy LIVE thumbnail overlay.
func isLiveLegacyRenderer(v map[string]interface{}) bool {
	overlays, ok := v["thumbnailOverlays"].([]interface{})
	if !ok {
		return false
	}
	for _, overlay := range overlays {
		ovMap, ok := overlay.(map[string]interface{})
		if !ok {
			continue
		}
		ts, ok := ovMap["thumbnailOverlayTimeStatusRenderer"].(map[string]interface{})
		if !ok {
			continue
		}
		if style, _ := ts["style"].(string); style == "LIVE" {
			return true
		}
	}
	return false
}

// isLiveLockupViewModel reports whether a lockupViewModel-shaped map carries the
// new-schema LIVE badge. YouTube nests this at:
// contentImage.thumbnailViewModel.overlays[].thumbnailBottomOverlayViewModel.badges[].thumbnailBadgeViewModel.badgeStyle == "THUMBNAIL_OVERLAY_BADGE_STYLE_LIVE".
func isLiveLockupViewModel(v map[string]interface{}) bool {
	ci, _ := v["contentImage"].(map[string]interface{})
	tv, _ := ci["thumbnailViewModel"].(map[string]interface{})
	overlays, _ := tv["overlays"].([]interface{})
	for _, overlay := range overlays {
		om, ok := overlay.(map[string]interface{})
		if !ok {
			continue
		}
		bottom, _ := om["thumbnailBottomOverlayViewModel"].(map[string]interface{})
		badges, _ := bottom["badges"].([]interface{})
		for _, badge := range badges {
			bm, ok := badge.(map[string]interface{})
			if !ok {
				continue
			}
			tbvm, _ := bm["thumbnailBadgeViewModel"].(map[string]interface{})
			if style, _ := tbvm["badgeStyle"].(string); style == "THUMBNAIL_OVERLAY_BADGE_STYLE_LIVE" {
				return true
			}
		}
	}
	return false
}

// extractLockupTitle reads the stream title from a lockupViewModel map.
// Path: metadata.lockupMetadataViewModel.title.content.
func extractLockupTitle(v map[string]interface{}) string {
	md, _ := v["metadata"].(map[string]interface{})
	lmvm, _ := md["lockupMetadataViewModel"].(map[string]interface{})
	title, _ := lmvm["title"].(map[string]interface{})
	if content, ok := title["content"].(string); ok {
		return content
	}
	return ""
}

// extractLockupViewerCount reads "<N> watching" out of a lockupViewModel map.
// Path: metadata.lockupMetadataViewModel.metadata.contentMetadataViewModel.metadataRows[].metadataParts[].text.content.
// Returns -1 if no "watching" row is present (e.g. premieres, ended streams).
func extractLockupViewerCount(v map[string]interface{}) int {
	md, _ := v["metadata"].(map[string]interface{})
	lmvm, _ := md["lockupMetadataViewModel"].(map[string]interface{})
	inner, _ := lmvm["metadata"].(map[string]interface{})
	cmvm, _ := inner["contentMetadataViewModel"].(map[string]interface{})
	rows, _ := cmvm["metadataRows"].([]interface{})
	for _, row := range rows {
		rm, ok := row.(map[string]interface{})
		if !ok {
			continue
		}
		parts, _ := rm["metadataParts"].([]interface{})
		for _, part := range parts {
			pm, ok := part.(map[string]interface{})
			if !ok {
				continue
			}
			text, _ := pm["text"].(map[string]interface{})
			content, _ := text["content"].(string)
			if !strings.Contains(strings.ToLower(content), "watching") {
				continue
			}
			match := viewerCountRegex.FindString(content)
			if match == "" {
				return -1
			}
			cleaned := strings.NewReplacer(",", "", ".", "").Replace(match)
			count, err := strconv.Atoi(cleaned)
			if err != nil {
				return -1
			}
			return count
		}
	}
	return -1
}

// collectLiveVideoIDsFromBrowse is a convenience wrapper that returns only video IDs.
// Kept for backward compatibility with callers that don't need full candidate metadata.
func collectLiveVideoIDsFromBrowse(data interface{}) []string {
	candidates := collectLiveCandidatesFromBrowse(data)
	ids := make([]string, len(candidates))
	for i, c := range candidates {
		ids[i] = c.VideoID
	}
	return ids
}

// extractTitle extracts the stream title from a videoRenderer map.
// YouTube stores titles as runs: {"title": {"runs": [{"text": "..."}]}}.
func extractTitle(renderer map[string]interface{}) string {
	title, ok := renderer["title"].(map[string]interface{})
	if !ok {
		return ""
	}
	runs, ok := title["runs"].([]interface{})
	if !ok {
		return ""
	}
	var sb strings.Builder
	for _, run := range runs {
		if runMap, ok := run.(map[string]interface{}); ok {
			if text, ok := runMap["text"].(string); ok {
				sb.WriteString(text)
			}
		}
	}
	return sb.String()
}

// viewerCountRegex matches numbers in "1,234 watching now" or "1.234 watching" style text.
var viewerCountRegex = regexp.MustCompile(`[\d,.]+`)

// extractViewerCount extracts the viewer count from a videoRenderer map.
// YouTube provides this as viewCountText: {"simpleText": "1,234 watching now"}
// or as runs: [{"text": "1,234"}, {"text": " watching now"}].
// Returns -1 if the count cannot be determined.
func extractViewerCount(renderer map[string]interface{}) int {
	vct, ok := renderer["viewCountText"].(map[string]interface{})
	if !ok {
		return -1
	}

	var raw string

	// Try simpleText first
	if st, ok := vct["simpleText"].(string); ok {
		raw = st
	} else if runs, ok := vct["runs"].([]interface{}); ok && len(runs) > 0 {
		// Take text from first run (the number part)
		if runMap, ok := runs[0].(map[string]interface{}); ok {
			if text, ok := runMap["text"].(string); ok {
				raw = text
			}
		}
	}

	if raw == "" {
		return -1
	}

	// Extract numeric portion and strip thousands separators
	match := viewerCountRegex.FindString(raw)
	if match == "" {
		return -1
	}
	cleaned := strings.NewReplacer(",", "", ".", "").Replace(match)
	count, err := strconv.Atoi(cleaned)
	if err != nil {
		return -1
	}
	return count
}

// collectVideoIDsFromBrowse recursively collects all unique video IDs from a browse response.
// Returns up to 5 IDs to check for liveness (avoiding deep recursion on large responses).
func collectVideoIDsFromBrowse(data interface{}) []string {
	seen := map[string]struct{}{}
	var ids []string
	var collect func(interface{}, int)
	collect = func(data interface{}, depth int) {
		if len(ids) >= 5 || depth > maxCollectDepth {
			return
		}
		switch v := data.(type) {
		case map[string]interface{}:
			if videoID, ok := v["videoId"].(string); ok && videoID != "" {
				if _, exists := seen[videoID]; !exists {
					seen[videoID] = struct{}{}
					ids = append(ids, videoID)
				}
			}
			for _, val := range v {
				collect(val, depth+1)
			}
		case []interface{}:
			for _, item := range v {
				collect(item, depth+1)
			}
		}
	}
	collect(data, 0)
	return ids
}

// GetInitialContinuation fetches the initial continuation token for a live stream.
// Uses the InnerTube /next API to verify the stream is live and obtain visitorData,
// then generates the continuation token from scratch via protobuf encoding to
// guarantee "Live chat" (all messages) rather than "Top chat" (filtered).
func (d *Discovery) GetInitialContinuation(ctx context.Context, videoID, channelID string) (string, string, error) {
	d.logger.Info("fetching initial continuation token",
		zap.String("video_id", videoID),
		zap.String("channel_id", channelID),
	)

	nextURL := fmt.Sprintf("https://www.youtube.com/youtubei/v1/next?key=%s", d.apiKey)
	payload := map[string]interface{}{
		"context": map[string]interface{}{
			"client": map[string]interface{}{
				"clientName":    "WEB",
				"clientVersion": d.clientVersion,
			},
		},
		"videoId": videoID,
	}
	jsonPayload, err := json.Marshal(payload)
	if err != nil {
		return "", "", fmt.Errorf("marshal payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, nextURL, bytes.NewReader(jsonPayload))
	if err != nil {
		return "", "", fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/122.0.0.0 Safari/537.36")

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("fetch next API: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("unexpected status code from next API: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return "", "", fmt.Errorf("read response body: %w", err)
	}

	var nextData map[string]interface{}
	if err := json.Unmarshal(body, &nextData); err != nil {
		return "", "", fmt.Errorf("parse next API response: %w", err)
	}

	// Extract visitorData from responseContext
	var visitorData string
	if rc, ok := nextData["responseContext"].(map[string]interface{}); ok {
		if vd, ok := rc["visitorData"].(string); ok {
			visitorData = vd
		}
	}

	// Use YouTube's OWN continuation token from the /next response. A hand-rolled
	// token (the previous approach) is accepted by get_live_chat with HTTP 200 but
	// answered with ZERO actions — the listener goes blind while the stream is
	// clearly active. Verified 2026-07-17 against several live streams: the native
	// token captured the full chat (e.g. 55 msgs/25s) where the generated token
	// captured 0, which matched the "150 zero-action polls" refresh loop seen in
	// production and the "a lot of YouTube messages missing" user reports.
	//
	// YouTube's /next token defaults to "Top chat" (chattype=4), which silently
	// omits messages YouTube deems low-priority. forceChatTypeAll rewrites it to
	// "Live chat" (chattype=1, all messages); the subMenuItem "Live chat" token is
	// NOT usable directly (get_live_chat rejects it with HTTP 400).
	nativeToken := extractContinuationFromNextAPI(nextData)
	if nativeToken == "" {
		return "", "", fmt.Errorf("video %s: %w", videoID, ErrStreamEnded)
	}
	token := forceChatTypeAll(nativeToken)

	d.logger.Info("initial continuation token ready",
		zap.String("video_id", videoID),
		zap.Int("token_length", len(token)),
		zap.Bool("has_visitor_data", visitorData != ""),
	)

	return token, visitorData, nil
}

// extractContinuationFromNextAPI extracts the live chat continuation token from
// the InnerTube /next API response. For live streams, it's at:
// contents.twoColumnWatchNextResults.conversationBar.liveChatRenderer.continuations[].reloadContinuationData.continuation
func extractContinuationFromNextAPI(data map[string]interface{}) string {
	// Walk the known path
	contents, _ := data["contents"].(map[string]interface{})
	twoCol, _ := contents["twoColumnWatchNextResults"].(map[string]interface{})
	bar, _ := twoCol["conversationBar"].(map[string]interface{})
	renderer, _ := bar["liveChatRenderer"].(map[string]interface{})
	if renderer == nil {
		return ""
	}
	// isReplay=true means stream ended; its tokens are rejected by get_live_chat
	if isReplay, _ := renderer["isReplay"].(bool); isReplay {
		return ""
	}
	return extractContinuationFromLiveChatRenderer(renderer)
}

// extractLiveChatContinuation finds the live chat continuation token inside ytInitialData.
// It's located at: contents.twoColumnWatchNextResults.conversationBar.liveChatRenderer.continuations
func extractLiveChatContinuation(data map[string]interface{}) string {
	// Walk the known path first
	if token := walkPath(data,
		"contents", "twoColumnWatchNextResults", "conversationBar",
		"liveChatRenderer",
	); token != "" {
		return token
	}
	// Fall back to recursive search for liveChatRenderer anywhere in the page
	return searchLiveChatRenderer(data)
}

// walkPath navigates a nested map following the given keys, then extracts
// the continuation token from a liveChatRenderer at the final key.
func walkPath(data map[string]interface{}, keys ...string) string {
	current := interface{}(data)
	for i, key := range keys {
		m, ok := current.(map[string]interface{})
		if !ok {
			return ""
		}
		val, ok := m[key]
		if !ok {
			return ""
		}
		if i == len(keys)-1 {
			// Last key should be the liveChatRenderer - skip if it's a replay
			rendererMap, _ := val.(map[string]interface{})
			if isReplay, _ := rendererMap["isReplay"].(bool); isReplay {
				return ""
			}
			return extractContinuationFromLiveChatRenderer(val)
		}
		current = val
	}
	return ""
}

// searchLiveChatRenderer recursively searches for liveChatRenderer in any map.
// Skips renderers with isReplay=true (chat replay for ended streams uses a different API).
func searchLiveChatRenderer(data interface{}) string {
	switch v := data.(type) {
	case map[string]interface{}:
		if renderer, ok := v["liveChatRenderer"]; ok {
			rendererMap, _ := renderer.(map[string]interface{})
			// Skip replay chat - its tokens are rejected by get_live_chat endpoint
			if isReplay, _ := rendererMap["isReplay"].(bool); isReplay {
				return ""
			}
			if token := extractContinuationFromLiveChatRenderer(renderer); token != "" {
				return token
			}
		}
		for _, val := range v {
			if token := searchLiveChatRenderer(val); token != "" {
				return token
			}
		}
	case []interface{}:
		for _, item := range v {
			if token := searchLiveChatRenderer(item); token != "" {
				return token
			}
		}
	}
	return ""
}

// extractContinuationFromLiveChatRenderer extracts a continuation token from
// a liveChatRenderer object. This is the token GetInitialContinuation feeds to
// forceChatTypeAll and then polls — YouTube's own token, not a hand-rolled one.
func extractContinuationFromLiveChatRenderer(renderer interface{}) string {
	m, ok := renderer.(map[string]interface{})
	if !ok {
		return ""
	}

	continuations, ok := m["continuations"].([]interface{})
	if !ok {
		return ""
	}
	for _, cont := range continuations {
		contMap, ok := cont.(map[string]interface{})
		if !ok {
			continue
		}
		if reload, ok := contMap["reloadContinuationData"].(map[string]interface{}); ok {
			if token, ok := reload["continuation"].(string); ok && token != "" {
				return token
			}
		}
		if timed, ok := contMap["timedContinuationData"].(map[string]interface{}); ok {
			if token, ok := timed["continuation"].(string); ok && token != "" {
				return token
			}
		}
		if inv, ok := contMap["invalidationContinuationData"].(map[string]interface{}); ok {
			if token, ok := inv["continuation"].(string); ok && token != "" {
				return token
			}
		}
	}
	return ""
}
