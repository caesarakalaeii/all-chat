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

// kickChannelInfoAPI is the subset of clients.KickClient the channel-info dispatcher calls.
type kickChannelInfoAPI interface {
	GetChannel(ctx context.Context, token, broadcasterID string) (json.RawMessage, error)
	UpdateChannel(ctx context.Context, token, broadcasterID string, title, categoryID *string) error
	SearchCategories(ctx context.Context, token, query string) (json.RawMessage, error)
}

// KickChannelInfo dispatches channel-info reads/edits to Kick's public API with the overlay
// OWNER's credential (ADR-0095). The broadcaster_user_id comes from the owner's own
// credential resolution, which is channel-scoped — the owner-reach anchor is a delegated-
// moderation concern and is not consulted here.
type KickChannelInfo struct {
	tokens kickTokenSource
	api    kickChannelInfoAPI
	logger *zap.Logger
}

// NewKickChannelInfo wires the Kick channel-info dispatcher.
func NewKickChannelInfo(src kickTokenSource, api kickChannelInfoAPI, logger *zap.Logger) *KickChannelInfo {
	return &KickChannelInfo{tokens: src, api: api, logger: logger}
}

// resolveOwnerCredential resolves the OWNER's Kick credential and pre-checks channel:write.
func (d *KickChannelInfo) resolveOwnerCredential(ctx context.Context, ownerUserID, channelID string) (*tokens.KickCredential, models.ChannelInfoResult, error) {
	cred, err := d.tokens.Resolve(ctx, ownerUserID, channelID)
	if errors.Is(err, tokens.ErrNoCredential) {
		return nil, models.ChannelInfoResult{}, models.ErrChannelInfoNoCredential
	}
	if err != nil {
		return nil, models.ChannelInfoResult{}, fmt.Errorf("resolve kick credential: %w", err)
	}
	need := models.RequiredChannelInfoScope("kick")
	if need != "" && !hasScope(cred.GrantedScopes, need) {
		return nil, models.ChannelInfoResult{
			Outcome:       models.DispatchReauthRequired,
			MissingScopes: []string{need},
		}, nil
	}
	if !cred.ExpiresAt.IsZero() && time.Until(cred.ExpiresAt) < refreshLeadTime {
		if err := d.tokens.Refresh(ctx, cred); err != nil {
			d.logger.Warn("proactive kick token refresh failed; attempting with current token",
				zap.String("channel_id", channelID), zap.Error(err))
		}
	}
	return cred, models.ChannelInfoResult{}, nil
}

// Current reads the channel's stream_title/category.
func (d *KickChannelInfo) Current(ctx context.Context, ownerUserID, platform, channelID string) (models.ChannelInfoResult, error) {
	if platform != "kick" {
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
	info, err := decodeKickChannel(payload)
	if err != nil {
		return models.ChannelInfoResult{}, err
	}
	return models.ChannelInfoResult{
		Outcome:          models.DispatchPerformed,
		CredentialUserID: ownerUserID,
		Info:             info,
	}, nil
}

// Update applies a partial channel update, refusing fields Kick cannot set.
func (d *KickChannelInfo) Update(ctx context.Context, ownerUserID, platform, channelID string, upd models.ChannelInfoUpdate) (models.ChannelInfoResult, error) {
	if platform != "kick" {
		return models.ChannelInfoResult{}, models.ErrChannelInfoUnsupportedPlatform
	}
	if upd.IsEmpty() {
		return models.ChannelInfoResult{}, models.ErrChannelInfoEmptyUpdate
	}
	for _, f := range upd.Fields() {
		if !models.ChannelInfoSupportsField("kick", f) {
			return models.ChannelInfoResult{}, fmt.Errorf("%w: kick does not set field %d", models.ErrChannelInfoUnsupportedField, f)
		}
	}
	cred, decided, err := d.resolveOwnerCredential(ctx, ownerUserID, channelID)
	if err != nil || decided.Outcome != 0 {
		return decided, err
	}
	if err := d.api.UpdateChannel(ctx, cred.AccessToken, cred.BroadcasterID, upd.Title, upd.CategoryID); err != nil {
		// A non-numeric category id surfaces from the client before any call is made.
		return models.ChannelInfoResult{CredentialUserID: ownerUserID}, d.mapCallError(err)
	}
	// Read back so the response states what Kick actually stored, not what we sent.
	payload, err := d.api.GetChannel(ctx, cred.AccessToken, cred.BroadcasterID)
	if err != nil {
		return models.ChannelInfoResult{
			Outcome:          models.DispatchPerformed,
			CredentialUserID: ownerUserID,
		}, nil
	}
	info, err := decodeKickChannel(payload)
	if err != nil {
		info = models.ChannelInfo{}
	}
	return models.ChannelInfoResult{
		Outcome:          models.DispatchPerformed,
		CredentialUserID: ownerUserID,
		Info:             info,
	}, nil
}

// SearchCategories resolves a typed name to Kick category ids.
func (d *KickChannelInfo) SearchCategories(ctx context.Context, ownerUserID, platform, channelID, query string) ([]models.ChannelInfoCategory, error) {
	if platform != "kick" {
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
	return decodeKickCategories(payload)
}

// mapCallError maps client sentinels to the handler's vocabulary.
func (d *KickChannelInfo) mapCallError(err error) error {
	switch {
	case errors.Is(err, clients.ErrKickUnauthorized):
		return fmt.Errorf("kick channel-info: %w: unauthorized after refresh", models.ErrChannelInfoMissingScope)
	case errors.Is(err, clients.ErrKickForbidden):
		return fmt.Errorf("kick refused the channel edit: %w", err)
	case errors.Is(err, clients.ErrKickRateLimited):
		return fmt.Errorf("kick channel-info rate limited: %w", err)
	default:
		return err
	}
}

// decodeKickChannel reads GET /channels payload (`data` array with one entry). Kick's
// category fields are integers per the published OpenAPI; they are read defensively as
// numbers and stringified for the API surface.
func decodeKickChannel(payload json.RawMessage) (models.ChannelInfo, error) {
	if len(payload) == 0 {
		return models.ChannelInfo{}, fmt.Errorf("kick: empty channels response")
	}
	var parsed struct {
		Data []struct {
			StreamTitle string          `json:"stream_title"`
			Category    json.RawMessage `json:"category"`
		} `json:"data"`
	}
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return models.ChannelInfo{}, fmt.Errorf("kick: decode channels response: %w", err)
	}
	if len(parsed.Data) == 0 {
		return models.ChannelInfo{}, fmt.Errorf("kick: channels response carried no channel")
	}
	c := parsed.Data[0]
	info := models.ChannelInfo{Title: c.StreamTitle}
	// The category object carries `id` and `name`; a missing/null category means "none set".
	if len(c.Category) > 0 && string(c.Category) != "null" {
		var cat struct {
			ID   any    `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(c.Category, &cat); err == nil {
			info.CategoryID = jsonNumberToString(cat.ID)
			info.CategoryName = cat.Name
		}
	}
	return info, nil
}

// jsonNumberToString renders a JSON number (float64) as its integer string form, the shape
// All-Chat's category ids use on every platform.
func jsonNumberToString(v any) string {
	switch n := v.(type) {
	case float64:
		if n == float64(int64(n)) {
			return fmt.Sprintf("%d", int64(n))
		}
	case string:
		return n
	}
	return ""
}

// decodeKickCategories reads GET /categories payload (`data` array).
func decodeKickCategories(payload json.RawMessage) ([]models.ChannelInfoCategory, error) {
	var parsed struct {
		Data []struct {
			ID        any    `json:"id"`
			Name      string `json:"name"`
			Thumbnail any    `json:"thumbnail"`
		} `json:"data"`
	}
	if len(payload) == 0 {
		return []models.ChannelInfoCategory{}, nil
	}
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return nil, fmt.Errorf("kick: decode categories response: %w", err)
	}
	out := make([]models.ChannelInfoCategory, 0, len(parsed.Data))
	for _, c := range parsed.Data {
		out = append(out, models.ChannelInfoCategory{ID: jsonNumberToString(c.ID), Name: c.Name})
	}
	return out, nil
}
