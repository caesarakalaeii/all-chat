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

package handler

import (
	"errors"
	"net/http"

	"github.com/caesar/all-chat/services/moderation-service/audit"
	"github.com/caesar/all-chat/services/moderation-service/clients"
	"github.com/caesar/all-chat/services/moderation-service/models"
	"github.com/caesar/all-chat/services/moderation-service/repository"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// Machine-readable codes specific to the channel-info endpoints. Deliberately narrow:
// everything the existing re-auth handling covers reuses the shared constants.
const (
	// codeUnsupportedField: the PATCH set a field this platform cannot store.
	codeUnsupportedField = "unsupported_field"
	// codeEmptyUpdate: the PATCH carried no settable field at all.
	codeEmptyUpdate = "empty_update"
	// codeNotLive: YouTube has no live broadcast to edit for this channel.
	codeNotLive = "not_live"
)

// Channel-info endpoints (ADR-0095): read/edit a stream source's title, category and
// per-platform extras from the moderation view.
// Authorization follows the action path's shape — role resolution, then the owner-keyed
// feature gate — but with two deliberate differences:
//
//   - The WRITE runs with the overlay OWNER's credential for every role (no platform
//     offers a delegated channel-editing scope), so a delegated moderator additionally
//     needs their grant's channel_info flag. The audit row records that inversion
//     (actor = moderator, credential = owner); ADR-0095 documents it.
//   - The capability pre-checks re-use OverlayAccess rather than MayPerform, because
//     channel_info is deliberately not an action (it must never reach the moderator's
//     consent screen).
//
// Missing scope / missing credential surface exactly like the action path's re-auth: 403
// with requires_reauth + missing_scopes, plus code connect_required for the no-credential
// case. No new code constant is introduced for the scope case.

// HandleGetChannelInfo reads the current channel state.
func (h *Handler) HandleGetChannelInfo(c *gin.Context) {
	cl := newCaller(c)
	if cl.userID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "missing user context"})
		return
	}
	platform, channelID, ok := h.channelInfoAuthorize(c, &cl, models.ChannelInfoFieldTitle)
	if !ok {
		return
	}
	ctx := c.Request.Context()

	res, err := h.chinfo.Current(ctx, cl.access.OwnerUserID, platform, channelID)
	if err != nil {
		h.channelInfoError(c, cl, platform, channelID, err)
		return
	}
	h.channelInfoRespond(c, cl, platform, channelID, models.ChannelInfoFieldTitle, "", res, nil, http.StatusOK)
}

// HandlePatchChannelInfo applies a partial update.
func (h *Handler) HandlePatchChannelInfo(c *gin.Context) {
	cl := newCaller(c)
	if cl.userID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "missing user context"})
		return
	}
	var req models.ChannelInfoUpdate
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// Authorize against the broadest field first; per-field refusals happen after binding.
	platform, channelID, ok := h.channelInfoAuthorize(c, &cl, models.ChannelInfoFieldTitle)
	if !ok {
		return
	}
	ctx := c.Request.Context()

	res, err := h.chinfo.Update(ctx, cl.access.OwnerUserID, platform, channelID, req)
	if err != nil {
		h.channelInfoError(c, cl, platform, channelID, err)
		return
	}
	h.channelInfoRespond(c, cl, platform, channelID, models.ChannelInfoFieldTitle, "", res, &req, http.StatusOK)
}

// HandleSearchChannelInfoCategories resolves a typed category name to ids.
func (h *Handler) HandleSearchChannelInfoCategories(c *gin.Context) {
	cl := newCaller(c)
	if cl.userID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "missing user context"})
		return
	}
	platform, channelID, ok := h.channelInfoAuthorize(c, &cl, models.ChannelInfoFieldTitle)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	query := models.ChannelInfoCategoriesSearchMaxQuery(c.Query("query"))
	if query == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "query parameter is required"})
		return
	}

	categories, err := h.chinfo.SearchCategories(ctx, cl.access.OwnerUserID, platform, channelID, query)
	if err != nil {
		h.channelInfoError(c, cl, platform, channelID, err)
		return
	}
	if categories == nil {
		categories = []models.ChannelInfoCategory{}
	}
	c.JSON(http.StatusOK, gin.H{"platform": platform, "query": query, "categories": categories})
}

// channelInfoAuthorize runs the shared checks for every channel-info endpoint and returns
// the platform + channel id. On failure the response is already written and ok is false.
func (h *Handler) channelInfoAuthorize(c *gin.Context, cl *caller, field models.ChannelInfoField) (string, string, bool) {
	ctx := c.Request.Context()
	platform := c.Query("platform")
	channelID := c.Query("channel_id")

	access, err := h.repo.ResolveOverlayAccess(ctx, cl.overlayID, cl.userID)
	switch {
	case errors.Is(err, repository.ErrOverlayNotFound):
		h.denyUnauthorized(c, *cl, "unknown_overlay")
		return "", "", false
	case err != nil:
		h.logger.Error("channel-info: access resolution failed", zap.Error(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return "", "", false
	}
	cl.access = access
	if !access.Authorized() {
		h.denyUnauthorized(c, *cl, "no_role")
		return "", "", false
	}

	// Feature gate, keyed on the overlay OWNER (ADR-0095), failing closed.
	enabled, err := h.chinfoGate.ChannelInfoEnabled(ctx, access.OwnerUserID)
	if err != nil {
		h.logger.Error("channel-info gate check failed", zap.Error(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return "", "", false
	}
	if !enabled {
		msg := "stream info editing requires All-Chat premium"
		if !access.IsOwner() {
			msg = "this streamer's plan does not include stream info editing right now"
		}
		h.deny(c, *cl, platform, channelID, models.ActionChannelInfo, http.StatusForbidden, msg)
		return "", "", false
	}

	// A delegated moderator needs the grant's channel_info opt-in (migration 130). An owner
	// does not: their own credential carries the scopes.
	if !access.IsOwner() && !access.ChannelInfo {
		h.deny(c, *cl, platform, channelID, models.ActionChannelInfo, http.StatusForbidden,
			"the streamer has not given you stream info editing on this overlay")
		return "", "", false
	}

	if !models.ChannelInfoPlatformSupported(platform) {
		h.deny(c, *cl, platform, channelID, models.ActionChannelInfo, http.StatusUnprocessableEntity,
			"platform does not support stream info editing")
		return "", "", false
	}
	if channelID == "" {
		h.deny(c, *cl, platform, channelID, models.ActionChannelInfo, http.StatusUnprocessableEntity,
			"channel_id is required")
		return "", "", false
	}

	// Same shared_overlay / not-a-source invariant as the action path.
	moderatable, err := h.repo.IsModeratableSource(ctx, cl.overlayID, platform, channelID)
	if err != nil {
		h.logger.Error("channel-info source check failed", zap.Error(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return "", "", false
	}
	if !moderatable {
		h.deny(c, *cl, platform, channelID, models.ActionChannelInfo, http.StatusUnprocessableEntity,
			"channel is not a moderatable source on this overlay")
		return "", "", false
	}
	return platform, channelID, true
}

// channelInfoRespond writes the success body and the audit row.
func (h *Handler) channelInfoRespond(c *gin.Context, cl caller, platform, channelID string,
	_ models.ChannelInfoField, reason string, res models.ChannelInfoResult, upd *models.ChannelInfoUpdate, status int,
) {
	ctx := c.Request.Context()
	outcome := audit.OutcomeSuccess
	if res.Outcome == models.DispatchDryRun {
		outcome = audit.OutcomeDryRun
	}
	h.record(ctx, audit.Entry{
		OverlayID:        cl.overlayID,
		ActorUserID:      cl.userID,
		ActorRole:        cl.access.Role,
		OnBehalfOfUserID: cl.access.OwnerUserID,
		GrantID:          cl.access.GrantID,
		ImpersonatedBy:   cl.impersonatedBy,
		Platform:         platform,
		ChannelID:        channelID,
		Action:           string(models.ActionChannelInfo),
		Reason:           reason,
		Outcome:          outcome,
		PlatformStatus:   res.PlatformStatus,
		// Deliberate ADR-0095 exception: the owner's credential performs the call even when
		// a delegated moderator acts, so CredentialUserID is the OWNER, not the actor.
		CredentialUserID: res.CredentialUserID,
	})
	h.touchGrant(ctx, cl)
	c.JSON(status, gin.H{
		"platform":      platform,
		"channel_id":    channelID,
		"title":         res.Info.Title,
		"category_id":   res.Info.CategoryID,
		"category_name": res.Info.CategoryName,
		"language":      res.Info.Language,
		"description":   res.Info.Description,
		"outcome":       int(res.Outcome),
	})
}

// channelInfoError maps a dispatcher error to the HTTP response and writes the audit row.
func (h *Handler) channelInfoError(c *gin.Context, cl caller, platform, channelID string, err error) {
	ctx := c.Request.Context()
	switch {
	case errors.Is(err, models.ErrChannelInfoNoCredential):
		h.record(ctx, h.channelInfoEntry(cl, platform, channelID, audit.OutcomeNoCredential, err.Error()))
		c.JSON(http.StatusForbidden, gin.H{
			"error":           "the streamer's " + platform + " account isn't connected for this channel",
			"code":            codeConnectRequired,
			"requires_reauth": true,
			"missing_scopes":  []string{models.RequiredChannelInfoScope(platform)},
		})
		return
	case errors.Is(err, models.ErrChannelInfoMissingScope):
		h.record(ctx, h.channelInfoEntry(cl, platform, channelID, audit.OutcomeReauthRequired, err.Error()))
		c.JSON(http.StatusForbidden, gin.H{
			"error":           "stream info editing re-consent required",
			"requires_reauth": true,
			"missing_scopes":  []string{models.RequiredChannelInfoScope(platform)},
		})
		return
	case errors.Is(err, models.ErrChannelInfoUnsupportedPlatform):
		h.record(ctx, h.channelInfoEntry(cl, platform, channelID, audit.OutcomeDenied, err.Error()))
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "platform does not support stream info editing"})
		return
	case errors.Is(err, models.ErrChannelInfoEmptyUpdate):
		h.record(ctx, h.channelInfoEntry(cl, platform, channelID, audit.OutcomeDenied, err.Error()))
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "update carried no settable field", "code": codeEmptyUpdate})
		return
	case errors.Is(err, models.ErrChannelInfoUnsupportedField):
		h.record(ctx, h.channelInfoEntry(cl, platform, channelID, audit.OutcomeDenied, err.Error()))
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error(), "code": codeUnsupportedField})
		return
	case errors.Is(err, clients.ErrYouTubeNotLive):
		h.record(ctx, h.channelInfoEntry(cl, platform, channelID, audit.OutcomePlatformError, err.Error()))
		c.JSON(http.StatusConflict, gin.H{"error": "the channel is not live", "code": codeNotLive})
		return
	case errors.Is(err, clients.ErrRateLimited), errors.Is(err, clients.ErrKickRateLimited), errors.Is(err, clients.ErrYouTubeQuotaExceeded):
		h.record(ctx, h.channelInfoEntry(cl, platform, channelID, audit.OutcomePlatformError, err.Error()))
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "rate limited; try again shortly"})
		return
	default:
		h.logger.Error("channel-info dispatch failed", zap.Error(err), zap.String("platform", platform))
		h.record(ctx, h.channelInfoEntry(cl, platform, channelID, audit.OutcomePlatformError, err.Error()))
		c.JSON(http.StatusBadGateway, gin.H{"error": "failed to update stream info"})
		return
	}
}

// channelInfoEntry builds the audit row for an error path.
func (h *Handler) channelInfoEntry(cl caller, platform, channelID, outcome, status string) audit.Entry {
	return audit.Entry{
		OverlayID:        cl.overlayID,
		ActorUserID:      cl.userID,
		ActorRole:        cl.access.Role,
		OnBehalfOfUserID: cl.access.OwnerUserID,
		GrantID:          cl.access.GrantID,
		ImpersonatedBy:   cl.impersonatedBy,
		Platform:         platform,
		ChannelID:        channelID,
		Action:           string(models.ActionChannelInfo),
		Outcome:          outcome,
		PlatformStatus:   status,
	}
}
