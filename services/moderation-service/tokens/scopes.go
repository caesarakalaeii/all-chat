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

package tokens

import (
	"context"
	"errors"

	"github.com/caesar/all-chat/services/moderation-service/models"
)

// credentialResolver is the subset of TwitchSource the scope checker needs.
// Declared as an interface so the checker is unit-testable with a fake.
type credentialResolver interface {
	Resolve(ctx context.Context, userID, channelID string) (*TwitchCredential, error)
}

// TwitchScopeChecker reports which moderation actions the owner's granted Twitch
// scopes currently allow. It satisfies handler.ScopeChecker. For non-Twitch
// platforms it returns no actions (their re-consent flows are later phases), so the
// capability handler reports missing_scope until those ship.
type TwitchScopeChecker struct {
	src credentialResolver
}

// NewTwitchScopeChecker wires a scope checker over a TwitchSource.
func NewTwitchScopeChecker(src *TwitchSource) *TwitchScopeChecker {
	return &TwitchScopeChecker{src: src}
}

// GrantedActions resolves the owner's Twitch credential and maps its granted scopes
// to moderation actions. A missing credential (the owner is not the broadcaster, or
// never opted in) yields no actions rather than an error, so the source is simply
// reported as not-yet-moderatable.
func (c *TwitchScopeChecker) GrantedActions(ctx context.Context, userID, platform, channelID string) ([]models.Action, error) {
	if platform != "twitch" {
		return nil, nil
	}
	cred, err := c.src.Resolve(ctx, userID, channelID)
	if errors.Is(err, ErrNoCredential) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return models.ActionsForTwitchScopes(cred.GrantedScopes), nil
}

// CanSend reports whether the owner's Twitch credential grants the chat-send scope
// (user:write:chat). A missing credential yields false, mirroring GrantedActions.
func (c *TwitchScopeChecker) CanSend(ctx context.Context, userID, platform, channelID string) (bool, error) {
	if platform != "twitch" {
		return false, nil
	}
	cred, err := c.src.Resolve(ctx, userID, channelID)
	if errors.Is(err, ErrNoCredential) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return models.CanSendForTwitchScopes(cred.GrantedScopes), nil
}

// ModLogGranted reports whether the owner's Twitch credential for this channel already holds
// every scope the moderation-log opt-in grants. A missing credential yields false, mirroring
// GrantedActions: there is nothing granted to find.
func (c *TwitchScopeChecker) ModLogGranted(ctx context.Context, userID, channelID string) (bool, error) {
	cred, err := c.src.Resolve(ctx, userID, channelID)
	if errors.Is(err, ErrNoCredential) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return models.ModLogGranted(cred.GrantedScopes), nil
}

// AdBreaksGranted reports whether the owner's Twitch credential for this channel holds the
// ad break opt-in scope. A missing credential yields false, mirroring ModLogGranted.
func (c *TwitchScopeChecker) AdBreaksGranted(ctx context.Context, userID, channelID string) (bool, error) {
	cred, err := c.src.Resolve(ctx, userID, channelID)
	if errors.Is(err, ErrNoCredential) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return models.AdBreaksGranted(cred.GrantedScopes), nil
}

// CanEditChannelInfo reports whether the owner's Twitch credential grants
// channel:manage:broadcast (stream title/category editing, ADR-0095). A missing
// credential yields false, mirroring GrantedActions.
func (c *TwitchScopeChecker) CanEditChannelInfo(ctx context.Context, userID, platform, channelID string) (bool, error) {
	if platform != "twitch" {
		return false, nil
	}
	cred, err := c.src.Resolve(ctx, userID, channelID)
	if errors.Is(err, ErrNoCredential) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return models.CanEditChannelInfoForScopes(platform, cred.GrantedScopes), nil
}

// facebookCredentialResolver is the subset of FacebookSource the scope checker needs.
type facebookCredentialResolver interface {
	Resolve(ctx context.Context, userID, channelID string) (*FacebookCredential, error)
}

// FacebookScopeChecker reports which moderation actions the owner's Facebook
// page credential allows. All supported actions share the single
// pages_manage_engagement permission (ADR-0060), granted at first consent —
// there is no separate moderation re-consent flow for Facebook. A missing
// credential yields no actions (reported missing_scope).
type FacebookScopeChecker struct {
	src facebookCredentialResolver
}

// NewFacebookScopeChecker wires a scope checker over a FacebookSource.
func NewFacebookScopeChecker(src *FacebookSource) *FacebookScopeChecker {
	return &FacebookScopeChecker{src: src}
}

// GrantedActions resolves the owner's Facebook credential and maps its granted
// scopes to moderation actions. A missing credential yields no actions.
func (c *FacebookScopeChecker) GrantedActions(ctx context.Context, userID, platform, channelID string) ([]models.Action, error) {
	if platform != "facebook" {
		return nil, nil
	}
	cred, err := c.src.Resolve(ctx, userID, channelID)
	if errors.Is(err, ErrNoCredential) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return models.ActionsForFacebookScopes(cred.GrantedScopes), nil
}

// CanSend reports whether the owner's Facebook credential allows sending chat.
// Facebook has no streamer chat-send path (ADR-0060): always false.
func (c *FacebookScopeChecker) CanSend(ctx context.Context, userID, platform, channelID string) (bool, error) {
	return false, nil
}

// CanEditChannelInfo reports whether the owner's Facebook credential allows channel-info
// editing. Facebook has no stream-info write path (ADR-0060): always false.
func (c *FacebookScopeChecker) CanEditChannelInfo(ctx context.Context, userID, platform, channelID string) (bool, error) {
	return false, nil
}

// kickCredentialResolver is the subset of KickSource the scope checker needs.
type kickCredentialResolver interface {
	Resolve(ctx context.Context, userID, channelID string) (*KickCredential, error)
}

// KickScopeChecker reports which moderation actions the owner's granted Kick scopes
// currently allow. It satisfies handler.ScopeChecker. For non-Kick platforms it
// returns no actions.
type KickScopeChecker struct {
	src kickCredentialResolver
}

// NewKickScopeChecker wires a scope checker over a KickSource.
func NewKickScopeChecker(src *KickSource) *KickScopeChecker {
	return &KickScopeChecker{src: src}
}

// GrantedActions resolves the owner's Kick credential and maps its granted scopes to
// moderation actions. A missing credential (not the broadcaster, or never opted in)
// yields no actions, so the source is reported as not-yet-moderatable.
func (c *KickScopeChecker) GrantedActions(ctx context.Context, userID, platform, channelID string) ([]models.Action, error) {
	if platform != "kick" {
		return nil, nil
	}
	cred, err := c.src.Resolve(ctx, userID, channelID)
	if errors.Is(err, ErrNoCredential) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return models.ActionsForKickScopes(cred.GrantedScopes), nil
}

// CanSend reports whether the owner's Kick credential grants the chat-send scope
// (chat:write). A missing credential yields false.
func (c *KickScopeChecker) CanSend(ctx context.Context, userID, platform, channelID string) (bool, error) {
	if platform != "kick" {
		return false, nil
	}
	cred, err := c.src.Resolve(ctx, userID, channelID)
	if errors.Is(err, ErrNoCredential) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return models.CanSendForKickScopes(cred.GrantedScopes), nil
}

// youtubeCredentialResolver is the subset of YouTubeSource the scope checker needs.
type youtubeCredentialResolver interface {
	Resolve(ctx context.Context, userID, channelID string) (*YouTubeCredential, error)
}

// YouTubeScopeChecker reports which moderation actions the owner's granted YouTube
// scopes allow (force-ssl ⇒ ban). It satisfies handler.ScopeChecker.
type YouTubeScopeChecker struct {
	src youtubeCredentialResolver
}

// NewYouTubeScopeChecker wires a scope checker over a YouTubeSource.
func NewYouTubeScopeChecker(src *YouTubeSource) *YouTubeScopeChecker {
	return &YouTubeScopeChecker{src: src}
}

// GrantedActions resolves the owner's YouTube credential and maps its granted scopes to
// moderation actions. A missing credential yields no actions (reported missing_scope).
func (c *YouTubeScopeChecker) GrantedActions(ctx context.Context, userID, platform, channelID string) ([]models.Action, error) {
	if platform != "youtube" {
		return nil, nil
	}
	cred, err := c.src.Resolve(ctx, userID, channelID)
	if errors.Is(err, ErrNoCredential) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return models.ActionsForYouTubeScopes(cred.GrantedScopes), nil
}

// CanSend reports whether the owner's YouTube credential grants live-chat send
// (force-ssl, the same scope used for bans). A missing credential yields false.
func (c *YouTubeScopeChecker) CanSend(ctx context.Context, userID, platform, channelID string) (bool, error) {
	if platform != "youtube" {
		return false, nil
	}
	cred, err := c.src.Resolve(ctx, userID, channelID)
	if errors.Is(err, ErrNoCredential) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return models.CanSendForYouTubeScopes(cred.GrantedScopes), nil
}

// CanEditChannelInfo reports whether the owner's Kick credential grants channel:write
// (stream title/category editing, ADR-0095). A missing credential yields false, mirroring
// GrantedActions.
func (c *KickScopeChecker) CanEditChannelInfo(ctx context.Context, userID, platform, channelID string) (bool, error) {
	if platform != "kick" {
		return false, nil
	}
	cred, err := c.src.Resolve(ctx, userID, channelID)
	if errors.Is(err, ErrNoCredential) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return models.CanEditChannelInfoForScopes(platform, cred.GrantedScopes), nil
}

// CanEditChannelInfo reports whether the owner's YouTube credential grants force-ssl (the
// scope videos.update needs, shared with moderation). A missing credential yields false.
func (c *YouTubeScopeChecker) CanEditChannelInfo(ctx context.Context, userID, platform, channelID string) (bool, error) {
	if platform != "youtube" {
		return false, nil
	}
	cred, err := c.src.Resolve(ctx, userID, channelID)
	if errors.Is(err, ErrNoCredential) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return models.CanEditChannelInfoForScopes(platform, cred.GrantedScopes), nil
}
