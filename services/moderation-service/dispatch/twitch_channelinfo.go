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
	"go.uber.org/zap"
)

// channelInfoAPI is the subset of clients.TwitchClient the channel-info dispatcher calls.
// Unlike the moderation writes, these carry the BROADCASTER's token (ADR-0095): Helix has
// no moderator_id path for channel edits, so a delegated moderator acts with the owner's
// stored credential and All-Chat's own grant check is the authority.
type channelInfoAPI interface {
	GetChannel(ctx context.Context, token, broadcasterID string) (json.RawMessage, error)
	UpdateChannel(ctx context.Context, token, broadcasterID string, title, categoryID, language *string) error
	SearchCategories(ctx context.Context, token, query string) (json.RawMessage, error)
}

// twitchChannelInfoDispatchers need a broadcaster-id source (the token source's Resolve
// yields one) — OwnerTwitchAnchor is reserved for the delegated moderation path and is not
// needed here, because the call is always made with the owner's own credential, whose
// Resolve IS channel-scoped.

// TwitchChannelInfo dispatches channel-info reads/edits to Twitch Helix with the overlay
// OWNER's credential (ADR-0095).
type TwitchChannelInfo struct {
	tokens twitchTokenSource
	api    channelInfoAPI
	logger *zap.Logger
}

// NewTwitchChannelInfo wires the Twitch channel-info dispatcher.
func NewTwitchChannelInfo(src twitchTokenSource, api channelInfoAPI, logger *zap.Logger) *TwitchChannelInfo {
	return &TwitchChannelInfo{tokens: src, api: api, logger: logger}
}

// twitchChannelInfo resolves the OWNER's credential and checks the scope, shared by
// Current/Update/SearchCategories.
func (d *TwitchChannelInfo) resolveOwnerCredential(ctx context.Context, ownerUserID, channelID string) (*tokens.TwitchCredential, models.ChannelInfoResult, error) {
	cred, err := d.tokens.Resolve(ctx, ownerUserID, channelID)
	if errors.Is(err, tokens.ErrNoCredential) {
		return nil, models.ChannelInfoResult{}, models.ErrChannelInfoNoCredential
	}
	if err != nil {
		return nil, models.ChannelInfoResult{}, fmt.Errorf("resolve twitch credential: %w", err)
	}
	need := models.RequiredChannelInfoScope("twitch")
	if need != "" && !hasScope(cred.GrantedScopes, need) {
		return nil, models.ChannelInfoResult{
			Outcome:       models.DispatchReauthRequired,
			MissingScopes: []string{need},
		}, nil
	}
	// Proactive refresh near expiry so a foreseeable expiry doesn't cost the attempt.
	if !cred.ExpiresAt.IsZero() && time.Until(cred.ExpiresAt) < refreshLeadTime {
		if err := d.tokens.Refresh(ctx, cred); err != nil {
			d.logger.Warn("proactive twitch token refresh failed; attempting with current token",
				zap.String("channel_id", channelID), zap.Error(err))
		}
	}
	return cred, models.ChannelInfoResult{}, nil
}

// Current reads the channel's title/category/language.
func (d *TwitchChannelInfo) Current(ctx context.Context, ownerUserID, platform, channelID string) (models.ChannelInfoResult, error) {
	if platform != "twitch" {
		return models.ChannelInfoResult{}, models.ErrChannelInfoUnsupportedPlatform
	}
	cred, decided, err := d.resolveOwnerCredential(ctx, ownerUserID, channelID)
	if err != nil || decided.Outcome != 0 {
		return decided, err
	}
	payload, err := d.api.GetChannel(ctx, cred.AccessToken, cred.BroadcasterID)
	if err != nil {
		return models.ChannelInfoResult{}, d.mapCallError(err)
	}
	info, err := decodeTwitchChannel(payload)
	if err != nil {
		return models.ChannelInfoResult{}, err
	}
	return models.ChannelInfoResult{
		Outcome:          models.DispatchPerformed,
		CredentialUserID: ownerUserID,
		Info:             info,
	}, nil
}

// Update applies a partial channel update, refusing fields Twitch cannot set.
func (d *TwitchChannelInfo) Update(ctx context.Context, ownerUserID, platform, channelID string, upd models.ChannelInfoUpdate) (models.ChannelInfoResult, error) {
	if platform != "twitch" {
		return models.ChannelInfoResult{}, models.ErrChannelInfoUnsupportedPlatform
	}
	if upd.IsEmpty() {
		return models.ChannelInfoResult{}, models.ErrChannelInfoEmptyUpdate
	}
	for _, f := range upd.Fields() {
		if !models.ChannelInfoSupportsField("twitch", f) {
			return models.ChannelInfoResult{}, fmt.Errorf("%w: twitch does not set field %d", models.ErrChannelInfoUnsupportedField, f)
		}
	}
	cred, decided, err := d.resolveOwnerCredential(ctx, ownerUserID, channelID)
	if err != nil || decided.Outcome != 0 {
		return decided, err
	}
	if err := d.api.UpdateChannel(ctx, cred.AccessToken, cred.BroadcasterID, upd.Title, upd.CategoryID, upd.Language); err != nil {
		return models.ChannelInfoResult{CredentialUserID: ownerUserID}, d.mapCallError(err)
	}
	// Read back so the response states what Twitch actually stored, not what we sent.
	payload, err := d.api.GetChannel(ctx, cred.AccessToken, cred.BroadcasterID)
	if err != nil {
		return models.ChannelInfoResult{
			Outcome:          models.DispatchPerformed,
			CredentialUserID: ownerUserID,
		}, nil
	}
	info, err := decodeTwitchChannel(payload)
	if err != nil {
		info = models.ChannelInfo{}
	}
	return models.ChannelInfoResult{
		Outcome:          models.DispatchPerformed,
		CredentialUserID: ownerUserID,
		Info:             info,
	}, nil
}

// SearchCategories resolves a typed name to Twitch game ids.
func (d *TwitchChannelInfo) SearchCategories(ctx context.Context, ownerUserID, platform, channelID, query string) ([]models.ChannelInfoCategory, error) {
	if platform != "twitch" {
		return nil, models.ErrChannelInfoUnsupportedPlatform
	}
	cred, decided, err := d.resolveOwnerCredential(ctx, ownerUserID, channelID)
	if err != nil || decided.Outcome != 0 {
		return nil, err
	}
	payload, err := d.api.SearchCategories(ctx, cred.AccessToken, query)
	if err != nil {
		return nil, d.mapCallError(err)
	}
	return decodeTwitchCategories(payload)
}

// mapCallError maps client sentinels to the handler's vocabulary. A 403 after the scope
// pre-check passed is Twitch refusing the write (not the grant), reported as a platform
// error rather than a re-auth loop.
func (d *TwitchChannelInfo) mapCallError(err error) error {
	switch {
	case errors.Is(err, clients.ErrUnauthorized):
		return fmt.Errorf("twitch channel-info: %w: unauthorized after refresh", models.ErrChannelInfoMissingScope)
	case errors.Is(err, clients.ErrForbidden):
		return fmt.Errorf("twitch refused the channel edit: %w", err)
	case errors.Is(err, clients.ErrRateLimited):
		return fmt.Errorf("twitch channel-info rate limited: %w", err)
	default:
		return err
	}
}

// decodeTwitchChannel reads Helix's GET /channels payload (a `data` array with one entry).
func decodeTwitchChannel(payload json.RawMessage) (models.ChannelInfo, error) {
	if len(payload) == 0 {
		return models.ChannelInfo{}, fmt.Errorf("twitch: empty channels response")
	}
	var parsed struct {
		Data []struct {
			BroadcasterLanguage string `json:"broadcaster_language"`
			CategoryName        string `json:"game_name"`
			CategoryID          string `json:"game_id"`
			Title               string `json:"title"`
		} `json:"data"`
	}
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return models.ChannelInfo{}, fmt.Errorf("twitch: decode channels response: %w", err)
	}
	if len(parsed.Data) == 0 {
		return models.ChannelInfo{}, fmt.Errorf("twitch: channels response carried no channel")
	}
	c := parsed.Data[0]
	return models.ChannelInfo{
		Title:        c.Title,
		CategoryID:   c.CategoryID,
		CategoryName: c.CategoryName,
		Language:     c.BroadcasterLanguage,
	}, nil
}

// decodeTwitchCategories reads Helix's search/categories payload.
func decodeTwitchCategories(payload json.RawMessage) ([]models.ChannelInfoCategory, error) {
	var parsed struct {
		Data []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			BoxArtURL string `json:"box_art_url"`
		} `json:"data"`
	}
	if len(payload) == 0 {
		return []models.ChannelInfoCategory{}, nil
	}
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return nil, fmt.Errorf("twitch: decode categories response: %w", err)
	}
	out := make([]models.ChannelInfoCategory, 0, len(parsed.Data))
	for _, c := range parsed.Data {
		out = append(out, models.ChannelInfoCategory{ID: c.ID, Name: c.Name, BoxArtURL: c.BoxArtURL})
	}
	return out, nil
}
