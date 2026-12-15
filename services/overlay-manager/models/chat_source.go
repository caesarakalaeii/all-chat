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
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"time"
)

// ChatSource represents a chat source configuration for an overlay
type ChatSource struct {
	ID            string                 `json:"id"`
	OverlayID     string                 `json:"overlay_id"`
	Platform      string                 `json:"platform"`
	ChannelID     string                 `json:"channel_id"`
	ChannelName   string                 `json:"channel_name"`
	ChannelHandle *string                `json:"channel_handle,omitempty"`
	AuthRequired  bool                   `json:"auth_required"`
	Config        map[string]interface{} `json:"config"`
	IsActive      bool                   `json:"is_active"`
	ShareStatus   *string                `json:"share_status,omitempty"` // Only set for platform='shared_overlay'
	// ChatViaEventSub is true for a Twitch source whose channel owner granted the chat
	// scope (user:read:chat) and has a valid token — i.e. its chat is read via the
	// EventSub listener rather than IRC. Computed (not stored); only populated by
	// ListByOverlayID. The frontend uses it to show a badge / reconnect CTA.
	ChatViaEventSub bool `json:"chat_via_eventsub"`
	// IsOwnChannel is true when the requesting user owns this Twitch channel and can
	// therefore re-consent to enable EventSub chat — either via their Twitch-login
	// users row (username == channel_id) or a linked twitch_oauth_tokens row (ADR-0016).
	// Computed per-requester; only populated by ListByOverlayIDForUser (false otherwise).
	// Drives the IRC→EventSub re-consent nudge. Independent of ChatViaEventSub/token validity.
	IsOwnChannel bool `json:"is_own_channel"`
	// DiscoveryStatus is "paused" when this channel's stream discovery has parked itself
	// and needs the streamer to hit Rediscover — today only YouTube produces it, after
	// polling for an hour without finding a live stream. Empty (and so omitted from JSON)
	// means no such state is known, which is NOT the same as healthy: the last-known
	// status snapshot may have expired, never been written, or be unreadable. Callers must
	// render nothing for the empty case. Computed (not stored); only populated by the
	// overlay source list handler.
	DiscoveryStatus string    `json:"discovery_status,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// RelayWebhookURLKey is the config key holding the Discord webhook discord-listener provisioned
// for a relay. It is a credential (anyone holding it can post into the channel), stored
// encrypted and owned by the server: it is never sent to a client nor taken from one (ADR-0091).
const RelayWebhookURLKey = "relay_webhook_url"

// MarshalJSON leaves the relay webhook out of every API response.
func (s ChatSource) MarshalJSON() ([]byte, error) {
	type plain ChatSource // drops this method, so json.Marshal does not recurse
	p := plain(s)
	if _, ok := s.Config[RelayWebhookURLKey]; ok {
		p.Config = maps.Clone(s.Config)
		delete(p.Config, RelayWebhookURLKey)
	}
	return json.Marshal(p)
}

// Valid platforms
var validPlatforms = map[string]bool{
	"twitch":         true,
	"youtube":        true,
	"kick":           true,
	"tiktok":         true,
	"shared_overlay": true, // Phase 16: shared overlay sources
	"discord":        true, // Phase 27: Discord Listener
	"facebook":       true, // ADR-0060: Facebook Live comments via Graph API; the source IS the streamer's Page
	"instagram":      true, // ADR-0062: Instagram Live comments via Graph API; the source IS the streamer's IG account
	"owncast":        true, // ADR-0058: Owncast instance URL as the channel
	"goodgame":       true, // GoodGame.ru chat websocket; channel key resolves to a numeric chat id
	"picarto":        true, // ADR-0059: unofficial Picarto pop-out chat websocket
	"altstream":      true, // ADR-0082: Altstream public SSE chat API; channel is the lowercased username
}

// altstreamUsername is a stored Altstream channel: the username, lowercased by
// the add-source handler (Altstream treats usernames case-insensitively).
var altstreamUsername = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// tiktokHandle is a stored TikTok channel: the @handle without the @, lowercased by the
// add-source handlers. Same shape the tiktok-listener validates before it dials
// (validateTikTokUsername); a display name such as "Name Name | Tag" passed this model
// before and was then refused by the listener on every demand update, forever.
var tiktokHandle = regexp.MustCompile(`^[a-z0-9_.]{2,24}$`)

// Validate validates the chat source fields
func (c *ChatSource) Validate() error {
	if c.OverlayID == "" {
		return errors.New("overlay_id is required")
	}

	if c.Platform == "" {
		return errors.New("platform is required")
	}

	if !c.IsValidPlatform() {
		return errors.New("invalid platform")
	}

	if c.ChannelID == "" {
		return errors.New("channel_id is required")
	}

	if c.ChannelName == "" {
		return errors.New("channel_name is required")
	}

	if c.Platform == "altstream" && !altstreamUsername.MatchString(c.ChannelID) {
		return errors.New("invalid Altstream username: use the name from the channel URL, altstream.online/<username>")
	}

	if c.Platform == "tiktok" && !tiktokHandle.MatchString(c.ChannelID) {
		return errors.New("invalid TikTok username: use the @handle from the profile URL, tiktok.com/@<handle>, not the display name")
	}

	return nil
}

// IsValidPlatform checks if the platform is supported
func (c *ChatSource) IsValidPlatform() bool {
	return validPlatforms[c.Platform]
}
