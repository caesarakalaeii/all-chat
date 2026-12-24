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

package models

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Channel-info editing (ADR-0095): switching stream title, category and per-platform extras
// from the moderation view.
//
// Every platform requires the BROADCASTER's own credential for these writes — Twitch and Kick
// have no delegated "edit someone else's channel" scope, and YouTube's videos.update likewise
// only accepts the video's owner. A delegated moderator therefore acts with the STREAMER's
// stored token, under All-Chat's own grant check (`overlay_moderators.channel_info`), audited
// with actor_user_id = moderator and credential_user_id = owner. That inversion of the
// ADR-0048 delegated-row invariant is deliberate and machine-visible; it is documented in
// ADR-0095 and never extended to any other action.

// Sentinel errors, declared in models (not handler) so clients/, dispatch/ and tokens/ can
// return them without importing the HTTP layer.
var (
	// ErrChannelInfoUnsupportedPlatform: the platform has no channel-info API All-Chat
	// can drive (TikTok, Discord, ...). A 422, never a silent no-op.
	ErrChannelInfoUnsupportedPlatform = errors.New("channel info: platform unsupported")
	// ErrChannelInfoNoCredential: the overlay owner holds no credential for this platform.
	// A 403 with the connect_required code — the same state as a moderation action's
	// DispatchNoCredential, and cleared by the same owner re-consent.
	ErrChannelInfoNoCredential = errors.New("channel info: owner credential missing")
	// ErrChannelInfoMissingScope: the credential exists but lacks the platform's
	// channel-info scope. A 403 with missing_scopes, like DispatchReauthRequired.
	ErrChannelInfoMissingScope = errors.New("channel info: missing scope")
	// ErrChannelInfoEmptyUpdate: a PATCH carried no settable field at all. Sending nothing
	// to every platform is always caller error, not a no-op.
	ErrChannelInfoEmptyUpdate = errors.New("channel info: empty update")
	// ErrChannelInfoUnsupportedField: the PATCH set a field this platform cannot store.
	// Refused rather than dropped, so a fan-out never pretends it succeeded everywhere.
	ErrChannelInfoUnsupportedField = errors.New("channel info: field not supported on this platform")
)

// ChannelInfoPlatformSupported reports whether channel-info editing exists for the platform.
// Only platforms with a real "set the channel's title/category" endpoint are listed; a
// platform absent here is reported unsupported rather than offered a button that cannot work.
func ChannelInfoPlatformSupported(platform string) bool {
	switch platform {
	case "twitch", "kick", "youtube":
		return true
	}
	return false
}

// Per-platform channel-info OAuth scopes. Twitch and Kick are requested ONLY through the
// dedicated owner re-consent (never bundled into login/add-source, ADR-0017); YouTube's
// force-ssl is already granted by the moderation re-consent and must not be re-requested at
// broader breadth.
const (
	// ScopeTwitchManageBroadcast authorizes PATCH /helix/channels (title, game_id, language).
	ScopeTwitchManageBroadcast = "channel:manage:broadcast"
	// ScopeKickChannelWrite authorizes PATCH /public/v1/channels (stream_title, category_id).
	ScopeKickChannelWrite = "channel:write"
	// ScopeYouTubeChannelInfo reuses the moderation force-ssl grant: videos.update accepts
	// youtube OR youtube.force-ssl, and requesting the broad youtube scope would force a second
	// Google consent screen for no capability gain. Must not be broadened to the bare
	// https://www.googleapis.com/auth/youtube.
	ScopeYouTubeChannelInfo = ScopeYouTubeModeration
)

// RequiredChannelInfoScope returns the scope a platform's channel-info WRITE needs, or ""
// when the platform has no channel-info support. Used to pre-check a resolved token and to
// populate missing_scopes on the re-auth body.
func RequiredChannelInfoScope(platform string) string {
	switch platform {
	case "twitch":
		return ScopeTwitchManageBroadcast
	case "kick":
		// Write scope alone: the capability check keys on what the PATCH needs. The consent
		// flow additionally requests channel:read for the GET, but a token that can write
		// always suffices for the capability decision.
		return ScopeKickChannelWrite
	case "youtube":
		return ScopeYouTubeChannelInfo
	default:
		return ""
	}
}

// CanEditChannelInfoForScopes reports whether a token's granted scopes allow channel-info
// edits on the platform. A platform with no channel-info support is always false.
func CanEditChannelInfoForScopes(platform string, scopes []string) bool {
	need := RequiredChannelInfoScope(platform)
	if need == "" {
		return false
	}
	return scopesContain(scopes, need)
}

// ChannelInfoField identifies one editable channel attribute, so a per-platform dispatcher can
// reject the fields its platform has no endpoint for.
type ChannelInfoField int

const (
	ChannelInfoFieldTitle ChannelInfoField = iota
	ChannelInfoFieldCategory
	ChannelInfoFieldLanguage
	ChannelInfoFieldDescription
)

// ChannelInfoFields returns the fields a platform can set, so the handler can refuse a
// PATCH field the platform would ignore — silently dropping it would report success for a
// write that never happened.
func ChannelInfoFields(platform string) []ChannelInfoField {
	switch platform {
	case "twitch":
		return []ChannelInfoField{ChannelInfoFieldTitle, ChannelInfoFieldCategory, ChannelInfoFieldLanguage}
	case "kick":
		return []ChannelInfoField{ChannelInfoFieldTitle, ChannelInfoFieldCategory}
	case "youtube":
		return []ChannelInfoField{ChannelInfoFieldTitle, ChannelInfoFieldDescription}
	default:
		return nil
	}
}

// ChannelInfoSupportsField reports whether the platform can set this field.
func ChannelInfoSupportsField(platform string, f ChannelInfoField) bool {
	for _, supported := range ChannelInfoFields(platform) {
		if supported == f {
			return true
		}
	}
	return false
}

// ChannelInfo is the current, platform-specific channel state as read back from the platform.
type ChannelInfo struct {
	// Title is the stream title (all platforms).
	Title string `json:"title"`
	// CategoryID is the platform's category id (Twitch game_id, Kick category id), as a
	// string regardless of the platform's native numeric type. Empty when absent.
	CategoryID string `json:"category_id"`
	// CategoryName is the resolved display name when the read returned it.
	CategoryName string `json:"category_name"`
	// Language is Twitch's broadcast language (ISO 639-1 or "other"). Other platforms empty.
	Language string `json:"language,omitempty"`
	// Description is the YouTube live broadcast snippet description. Other platforms empty.
	Description string `json:"description,omitempty"`
}

// ChannelInfoUpdate is a PATCH request. Every field is optional; at least one must be set.
// Fields the target platform cannot store are refused (ErrChannelInfoUnsupportedField) rather
// than dropped, so the response never overstates what happened.
type ChannelInfoUpdate struct {
	// Title is set when non-nil.
	Title *string `json:"title,omitempty"`
	// CategoryID is set when non-nil, always a string in the API; the Kick client converts
	// to the integer its API expects.
	CategoryID *string `json:"category_id,omitempty"`
	// Language is set when non-nil (Twitch only).
	Language *string `json:"language,omitempty"`
	// Description is set when non-nil (YouTube only).
	Description *string `json:"description,omitempty"`
}

// IsEmpty reports whether the update would change nothing anywhere.
func (u ChannelInfoUpdate) IsEmpty() bool {
	return u.Title == nil && u.CategoryID == nil && u.Language == nil && u.Description == nil
}

// Fields returns the fields this update sets, in a stable order.
func (u ChannelInfoUpdate) Fields() []ChannelInfoField {
	var out []ChannelInfoField
	if u.Title != nil {
		out = append(out, ChannelInfoFieldTitle)
	}
	if u.CategoryID != nil {
		out = append(out, ChannelInfoFieldCategory)
	}
	if u.Language != nil {
		out = append(out, ChannelInfoFieldLanguage)
	}
	if u.Description != nil {
		out = append(out, ChannelInfoFieldDescription)
	}
	return out
}

// ChannelInfoResult is what a ChannelInfoDispatcher reports back to the handler. Outcome
// reuses DispatchOutcome so the handler's status mapping stays in one vocabulary.
type ChannelInfoResult struct {
	Outcome        DispatchOutcome
	MissingScopes  []string // populated on DispatchReauthRequired
	PlatformStatus string   // platform detail for the audit row
	// CredentialUserID is whose OAuth token performed the call — the OWNER's for every
	// channel-info write, including a delegated moderator's (ADR-0095).
	CredentialUserID string
	// Info is the post-write channel state, populated on success.
	Info ChannelInfo
}

// ChannelInfoDispatcher performs one channel-info read, write or category search for a single
// platform. The platform-specific dispatchers satisfy it; MultiChannelInfoDispatcher routes.
type ChannelInfoDispatcher interface {
	// Current reads the channel's editable state.
	Current(ctx context.Context, ownerUserID, platform, channelID string) (ChannelInfoResult, error)
	// Update applies a partial update.
	Update(ctx context.Context, ownerUserID, platform, channelID string, upd ChannelInfoUpdate) (ChannelInfoResult, error)
	// SearchCategories resolves a typed category name to ids, for the editor's picker.
	// A platform without category search returns ErrChannelInfoUnsupportedPlatform.
	SearchCategories(ctx context.Context, ownerUserID, platform, channelID, query string) ([]ChannelInfoCategory, error)
}

// ChannelInfoCategory is one search hit for the category picker.
type ChannelInfoCategory struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	BoxArtURL string `json:"box_art_url,omitempty"`
}

// MultiChannelInfoDispatcher routes a channel-info operation to the dispatcher registered for
// the platform, mirroring dispatch.Multi. A platform with no registered dispatcher reports a
// dry-run read / unsupported-platform write, so the feature degrades to "nothing configured"
// rather than pretending to work.
type MultiChannelInfoDispatcher map[string]ChannelInfoDispatcher

// Current delegates to the per-platform dispatcher.
func (m MultiChannelInfoDispatcher) Current(ctx context.Context, ownerUserID, platform, channelID string) (ChannelInfoResult, error) {
	if d, ok := m[platform]; ok && d != nil {
		return d.Current(ctx, ownerUserID, platform, channelID)
	}
	return ChannelInfoResult{}, ErrChannelInfoUnsupportedPlatform
}

// Update delegates to the per-platform dispatcher.
func (m MultiChannelInfoDispatcher) Update(ctx context.Context, ownerUserID, platform, channelID string, upd ChannelInfoUpdate) (ChannelInfoResult, error) {
	if d, ok := m[platform]; ok && d != nil {
		return d.Update(ctx, ownerUserID, platform, channelID, upd)
	}
	return ChannelInfoResult{}, ErrChannelInfoUnsupportedPlatform
}

// SearchCategories delegates to the per-platform dispatcher.
func (m MultiChannelInfoDispatcher) SearchCategories(ctx context.Context, ownerUserID, platform, channelID, query string) ([]ChannelInfoCategory, error) {
	if d, ok := m[platform]; ok && d != nil {
		return d.SearchCategories(ctx, ownerUserID, platform, channelID, query)
	}
	return nil, ErrChannelInfoUnsupportedPlatform
}

// NoChannelInfoDispatcher performs nothing: dry-run reads, unsupported writes. The default
// until platform dispatchers are wired, mirroring DryRunDispatcher.
type NoChannelInfoDispatcher struct{}

// Current always reports a dry run with empty info.
func (NoChannelInfoDispatcher) Current(context.Context, string, string, string) (ChannelInfoResult, error) {
	return ChannelInfoResult{Outcome: DispatchDryRun}, nil
}

// Update always reports unsupported.
func (NoChannelInfoDispatcher) Update(context.Context, string, string, string, ChannelInfoUpdate) (ChannelInfoResult, error) {
	return ChannelInfoResult{}, ErrChannelInfoUnsupportedPlatform
}

// SearchCategories always reports unsupported.
func (NoChannelInfoDispatcher) SearchCategories(context.Context, string, string, string, string) ([]ChannelInfoCategory, error) {
	return nil, ErrChannelInfoUnsupportedPlatform
}

// ChannelInfoScopeChecker reports whether a user's credential can edit channel info on a
// (platform, channel). Mirrors SendChecker.
type ChannelInfoScopeChecker interface {
	CanEditChannelInfo(ctx context.Context, userID, platform, channelID string) (bool, error)
}

// MultiChannelInfoScopeChecker routes the check to the per-platform checker, mirroring
// MultiSendChecker. An unregistered platform reports false — the correct default.
type MultiChannelInfoScopeChecker map[string]ChannelInfoScopeChecker

// CanEditChannelInfo delegates to the per-platform checker.
func (m MultiChannelInfoScopeChecker) CanEditChannelInfo(ctx context.Context, userID, platform, channelID string) (bool, error) {
	if c, ok := m[platform]; ok && c != nil {
		return c.CanEditChannelInfo(ctx, userID, platform, channelID)
	}
	return false, nil
}

// NoChannelInfoScopeChecker reports no channel-info capability for any source. The default
// until checkers are wired, mirroring NoSendChecker.
type NoChannelInfoScopeChecker struct{}

// CanEditChannelInfo always reports false.
func (NoChannelInfoScopeChecker) CanEditChannelInfo(context.Context, string, string, string) (bool, error) {
	return false, nil
}

// ChannelInfoGate reports whether the channel_info feature gate (ADR-0008) is open for a
// user, keyed on the overlay OWNER like every other moderation gate. Mirrors FeatureGate's
// two methods; kept as its own interface so a deployment can open channel-info independently.
type ChannelInfoGate interface {
	ChannelInfoEnabled(ctx context.Context, userID string) (bool, error)
}

// OpenChannelInfoGate enables channel-info for everyone. The default when no gate cache is
// wired (local / dry-run deployments), mirroring OpenGate.
type OpenChannelInfoGate struct{}

// ChannelInfoEnabled always reports enabled.
func (OpenChannelInfoGate) ChannelInfoEnabled(context.Context, string) (bool, error) {
	return true, nil
}

// ChannelInfoCategoriesSearchMaxQuery bounds the category-search query string, so a hostile
// query cannot fan out into an unbounded platform request.
func ChannelInfoCategoriesSearchMaxQuery(query string) string {
	return fmt.Sprintf("%.*s", 64, strings.TrimSpace(query))
}
