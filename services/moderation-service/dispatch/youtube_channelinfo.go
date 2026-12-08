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

package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/caesar/all-chat/services/moderation-service/clients"
	"github.com/caesar/all-chat/services/moderation-service/models"
	"github.com/caesar/all-chat/services/moderation-service/tokens"
	"github.com/caesar/all-chat/shared/quota"
	"go.uber.org/zap"
)

// youtubeChannelInfoAPI is the subset of clients.YouTubeClient the channel-info dispatcher
// calls. A YouTube channel edit is a videos.update on the LIVE BROADCAST's video, so the
// broadcast id comes from the resolver, not from the channel id.
type youtubeChannelInfoAPI interface {
	GetBroadcast(ctx context.Context, token, broadcastID string) (json.RawMessage, error)
	UpdateBroadcastTitle(ctx context.Context, token, broadcastID, title string) error
	UpdateBroadcastDescription(ctx context.Context, token, broadcastID, description string) error
}

// YouTubeChannelInfo dispatches channel-info reads/edits to the YouTube Data API with the
// overlay OWNER's credential (ADR-0095). The broadcast id is read from the listener's
// stream-state cache — no search.list fallback. Writes go through the ADR-0006 quota
// reserve/confirm/rollback path exactly like the moderation dispatches.
type YouTubeChannelInfo struct {
	tokens    youtubeTokenSource
	api       youtubeChannelInfoAPI
	broadcast broadcastIDResolver
	quota     quotaReserver
	logger    *zap.Logger
}

// broadcastIDResolver resolves a channel's live broadcast video id
// (clients.YouTubeLiveChatResolver.ResolveBroadcastID).
type broadcastIDResolver interface {
	ResolveBroadcastID(ctx context.Context, channelID string) (string, error)
}

// NewYouTubeChannelInfo wires the YouTube channel-info dispatcher.
func NewYouTubeChannelInfo(src youtubeTokenSource, api youtubeChannelInfoAPI, broadcast broadcastIDResolver, q quotaReserver, logger *zap.Logger) *YouTubeChannelInfo {
	return &YouTubeChannelInfo{tokens: src, api: api, broadcast: broadcast, quota: q, logger: logger}
}

// youtubeChannelInfoState is one resolved channel-info attempt: token, scopes and the
// broadcast id the write/read addresses.
type youtubeChannelInfoState struct {
	accessToken string
	scopes      []string
	broadcastID string
}

// resolve resolves the owner's credential, the broadcast id, and pre-checks force-ssl.
// A non-nil result with a nil state means the attempt is already decided.
func (d *YouTubeChannelInfo) resolve(ctx context.Context, ownerUserID, channelID string) (*youtubeChannelInfoState, models.ChannelInfoResult, error) {
	// The owner-reach anchor applies here as it does on the YouTube moderation path: the
	// credential lookup falls back to a channel-agnostic users row, so without it an owner
	// could act on any channel merely added as a read-only source.
	if err := d.tokens.OwnerYouTubeAnchor(ctx, ownerUserID, channelID); err != nil {
		if errors.Is(err, tokens.ErrOwnerChannelUnverified) {
			return nil, models.ChannelInfoResult{}, models.ErrChannelInfoNoCredential
		}
		return nil, models.ChannelInfoResult{}, fmt.Errorf("resolve owner youtube anchor: %w", err)
	}
	cred, err := d.tokens.Resolve(ctx, ownerUserID, channelID)
	if errors.Is(err, tokens.ErrNoCredential) {
		return nil, models.ChannelInfoResult{}, models.ErrChannelInfoNoCredential
	}
	if err != nil {
		return nil, models.ChannelInfoResult{}, fmt.Errorf("resolve youtube credential: %w", err)
	}
	need := models.RequiredChannelInfoScope("youtube")
	if need != "" && !hasScope(cred.GrantedScopes, need) {
		return nil, models.ChannelInfoResult{
			Outcome:       models.DispatchReauthRequired,
			MissingScopes: []string{need},
		}, nil
	}
	if !cred.ExpiresAt.IsZero() && time.Until(cred.ExpiresAt) < refreshLeadTime {
		if err := d.tokens.Refresh(ctx, cred); err != nil {
			d.logger.Warn("proactive youtube token refresh failed; attempting with current token",
				zap.String("channel_id", channelID), zap.Error(err))
		}
	}
	broadcastID, err := d.broadcast.ResolveBroadcastID(ctx, channelID)
	if err != nil {
		// Not live / not cached, or no broadcast id (the innertube parser marks stream_id
		// optional). Surfaced as a platform failure — there is nothing to re-consent.
		return nil, models.ChannelInfoResult{}, fmt.Errorf("resolve youtube broadcast: %w", err)
	}
	return &youtubeChannelInfoState{accessToken: cred.AccessToken, scopes: cred.GrantedScopes, broadcastID: broadcastID}, models.ChannelInfoResult{}, nil
}

// Current reads the live broadcast's snippet (title, description). YouTube has no game
// category, so CategoryID/Name stay empty.
func (d *YouTubeChannelInfo) Current(ctx context.Context, ownerUserID, platform, channelID string) (models.ChannelInfoResult, error) {
	if platform != "youtube" {
		return models.ChannelInfoResult{}, models.ErrChannelInfoUnsupportedPlatform
	}
	state, _, err := d.resolve(ctx, ownerUserID, channelID)
	if err != nil || state == nil {
		return models.ChannelInfoResult{}, err
	}
	payload, err := d.api.GetBroadcast(ctx, state.accessToken, state.broadcastID)
	if err != nil {
		return models.ChannelInfoResult{}, d.mapCallError(err)
	}
	info, err := decodeYouTubeBroadcast(payload)
	if err != nil {
		return models.ChannelInfoResult{}, err
	}
	return models.ChannelInfoResult{
		Outcome:          models.DispatchPerformed,
		CredentialUserID: ownerUserID,
		Info:             info,
	}, nil
}

// Update applies a partial broadcast update (title, description), refusing the fields
// YouTube's videos.update cannot carry (category in the game sense, language).
func (d *YouTubeChannelInfo) Update(ctx context.Context, ownerUserID, platform, channelID string, upd models.ChannelInfoUpdate) (models.ChannelInfoResult, error) {
	if platform != "youtube" {
		return models.ChannelInfoResult{}, models.ErrChannelInfoUnsupportedPlatform
	}
	if upd.IsEmpty() {
		return models.ChannelInfoResult{}, models.ErrChannelInfoEmptyUpdate
	}
	for _, f := range upd.Fields() {
		if !models.ChannelInfoSupportsField("youtube", f) {
			return models.ChannelInfoResult{}, fmt.Errorf("%w: youtube does not set field %d", models.ErrChannelInfoUnsupportedField, f)
		}
	}
	state, decided, err := d.resolve(ctx, ownerUserID, channelID)
	if err != nil || decided.Outcome != 0 || state == nil {
		return decided, err
	}

	// Reserve quota (ADR-0006) before the API call; confirm on success, roll back on
	// failure. videos.update costs the same 50 units the ban path accounts for
	// (quota.QuotaCostBan), which is the documented cost of any Data API write.
	ok, err := d.quota.Reserve(ctx, quota.QuotaCostBan)
	if err != nil {
		return models.ChannelInfoResult{}, fmt.Errorf("reserve youtube quota: %w", err)
	}
	if !ok {
		return models.ChannelInfoResult{}, errors.New("youtube daily quota exhausted; channel edit not attempted")
	}
	rollback := func() {
		if err := d.quota.Rollback(ctx, quota.QuotaCostBan); err != nil {
			d.logger.Warn("failed to roll back youtube quota after failed channel edit", zap.Error(err))
		}
	}

	err = d.apply(ctx, state, upd)
	if errors.Is(err, clients.ErrYouTubeUnauthorized) {
		if rerr := d.tokens.Refresh(ctx, d.refreshTarget(ctx, ownerUserID, channelID)); rerr != nil {
			d.logger.Warn("reactive youtube token refresh failed", zap.String("channel_id", channelID), zap.Error(rerr))
			rollback()
			return models.ChannelInfoResult{CredentialUserID: ownerUserID}, nil
		}
		err = d.apply(ctx, state, upd)
	}
	if err != nil {
		rollback()
		return models.ChannelInfoResult{CredentialUserID: ownerUserID}, d.mapCallError(err)
	}
	if cerr := d.quota.Confirm(ctx, quota.QuotaCostBan); cerr != nil {
		d.logger.Warn("failed to confirm youtube quota after successful channel edit", zap.Error(cerr))
	}

	// Read back so the response states what YouTube actually stored, not what we sent.
	payload, err := d.api.GetBroadcast(ctx, state.accessToken, state.broadcastID)
	if err != nil {
		return models.ChannelInfoResult{
			Outcome:          models.DispatchPerformed,
			CredentialUserID: ownerUserID,
		}, nil
	}
	info, err := decodeYouTubeBroadcast(payload)
	if err != nil {
		info = models.ChannelInfo{}
	}
	return models.ChannelInfoResult{
		Outcome:          models.DispatchPerformed,
		CredentialUserID: ownerUserID,
		Info:             info,
	}, nil
}

// apply performs the actual videos.update call(s) for the fields the update sets.
func (d *YouTubeChannelInfo) apply(ctx context.Context, state *youtubeChannelInfoState, upd models.ChannelInfoUpdate) error {
	if upd.Title != nil {
		if err := d.api.UpdateBroadcastTitle(ctx, state.accessToken, state.broadcastID, *upd.Title); err != nil {
			return err
		}
	}
	if upd.Description != nil {
		if err := d.api.UpdateBroadcastDescription(ctx, state.accessToken, state.broadcastID, *upd.Description); err != nil {
			return err
		}
	}
	return nil
}

// refreshTarget re-resolves the owner's credential for the reactive-refresh retry.
func (d *YouTubeChannelInfo) refreshTarget(ctx context.Context, ownerUserID, channelID string) *tokens.YouTubeCredential {
	cred, err := d.tokens.Resolve(ctx, ownerUserID, channelID)
	if err != nil {
		d.logger.Warn("could not re-resolve youtube credential for refresh", zap.Error(err))
		return &tokens.YouTubeCredential{}
	}
	return cred
}

// SearchCategories: YouTube has no game-category search — its categoryId is the coarse
// "Gaming/Music/…" list, not a game, so nothing here can resolve a typed name to.
func (d *YouTubeChannelInfo) SearchCategories(context.Context, string, string, string, string) ([]models.ChannelInfoCategory, error) {
	return nil, models.ErrChannelInfoUnsupportedPlatform
}

// mapCallError maps client sentinels to the handler's vocabulary. NotLive is a 409-worthy
// platform failure, not a re-auth.
func (d *YouTubeChannelInfo) mapCallError(err error) error {
	switch {
	case errors.Is(err, clients.ErrYouTubeUnauthorized):
		return fmt.Errorf("youtube channel-info: %w: unauthorized after refresh", models.ErrChannelInfoMissingScope)
	case errors.Is(err, clients.ErrYouTubeForbidden):
		return fmt.Errorf("youtube refused the channel edit: %w", err)
	case errors.Is(err, clients.ErrYouTubeNotLive):
		return fmt.Errorf("youtube channel not live: %w", err)
	case errors.Is(err, clients.ErrYouTubeQuotaExceeded):
		return fmt.Errorf("youtube channel-info refused for quota reasons: %w", err)
	default:
		return err
	}
}

// decodeYouTubeBroadcast reads videos.list payload (`items` array with one entry).
func decodeYouTubeBroadcast(payload json.RawMessage) (models.ChannelInfo, error) {
	if len(payload) == 0 {
		return models.ChannelInfo{}, fmt.Errorf("youtube: empty videos response")
	}
	var parsed struct {
		Items []struct {
			Snippet struct {
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"snippet"`
		} `json:"items"`
	}
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return models.ChannelInfo{}, fmt.Errorf("youtube: decode videos response: %w", err)
	}
	if len(parsed.Items) == 0 {
		return models.ChannelInfo{}, fmt.Errorf("youtube: videos response carried no broadcast")
	}
	c := parsed.Items[0].Snippet
	return models.ChannelInfo{Title: c.Title, Description: c.Description}, nil
}
