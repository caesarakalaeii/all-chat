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

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/caesar/all-chat/services/api-gateway/models"
	"github.com/caesar/all-chat/shared/alerts"
)

// alertProfileLookup returns an overlay's saved profile for an event type;
// found is false when the overlay runs on the default.
type alertProfileLookup func(ctx context.Context, overlayID, eventType string) (p alerts.Profile, found bool, err error)

// buildAlertFrame wraps one overlay:{id}:alerts payload in a type "alert"
// WebSocket frame (ADR-0070): the alert envelope unchanged, plus "profile" —
// the overlay's saved or default profile for the event type, layered over the
// overlay's all-events base style (ADR-0075), with its text template already
// rendered. Event types without profiles are forwarded with
// no "profile" key. It returns a nil frame for a profile the streamer switched
// off. A failed lookup falls back to the default profile and is returned as
// the error alongside a usable frame: losing the alert is worse than showing
// the default text.
func buildAlertFrame(ctx context.Context, overlayID string, payload []byte, lookup alertProfileLookup, now time.Time) ([]byte, error) {
	var data map[string]json.RawMessage
	var alert alerts.Alert
	if err := json.Unmarshal(payload, &data); err != nil {
		return nil, fmt.Errorf("decode alert: %w", err)
	}
	if err := json.Unmarshal(payload, &alert); err != nil {
		return nil, fmt.Errorf("decode alert: %w", err)
	}

	// Goal and list_update frames (ADR-0072) ride the same channel; they carry
	// their own type and need no profile.
	var frameType string
	if raw, ok := data["type"]; ok && json.Unmarshal(raw, &frameType) == nil {
		switch models.WSMessageType(frameType) {
		case models.WSMessageTypeGoal, models.WSMessageTypeListUpdate:
			msg := models.WSMessage{Type: models.WSMessageType(frameType), Data: data, Timestamp: now}
			return msg.ToJSON()
		}
	}

	// A TikTok follow is published as the shared "follow" event type but has
	// its own profile (shared/alerts ProfileEventType).
	profileType := alerts.ProfileEventType(alert.Platform, alert.EventType)

	var lookupErr error
	if profile, known := alerts.DefaultProfile(profileType); known && profileType != alerts.AllEvents {
		saved, found, err := lookup(ctx, overlayID, profileType)
		if err != nil {
			lookupErr = fmt.Errorf("alert profile lookup: %w", err)
		} else if found {
			profile = saved
		} else if fallback, ok, err := legacyFollowProfile(ctx, overlayID, profileType, lookup); err != nil {
			lookupErr = fmt.Errorf("alert profile lookup: %w", err)
		} else if ok {
			profile, found = fallback, true
		}
		base, _ := alerts.DefaultProfile(alerts.AllEvents)
		if savedBase, baseFound, err := lookup(ctx, overlayID, alerts.AllEvents); err != nil {
			lookupErr = errors.Join(lookupErr, fmt.Errorf("alert base style lookup: %w", err))
		} else if baseFound {
			base = savedBase
		}
		profile = alerts.ApplyBase(profile, found, base)
		if !profile.Enabled {
			return nil, nil
		}
		resolved, err := json.Marshal(alerts.Resolve(profile, alert))
		if err != nil {
			return nil, err
		}
		data["profile"] = resolved
	}

	msg := models.WSMessage{Type: models.WSMessageTypeAlert, Data: data, Timestamp: now}
	frame, err := msg.ToJSON()
	if err != nil {
		return nil, err
	}
	return frame, lookupErr
}

// The two follow profile keys the fallback below bridges: TikTok follows
// resolved sharedFollowProfile until tiktokFollowProfile was split off it.
const (
	tiktokFollowProfile = "tiktok_follow"
	sharedFollowProfile = "follow"
)

// legacyFollowProfile is the saved "follow" profile an overlay falls back to
// for a TikTok follow it has no tiktok_follow profile for. TikTok follows used
// the shared "follow" profile until it was split, so a streamer who customised
// Follow keeps that alert on TikTok until they save a TikTok-specific one.
// Only an overlay with neither saved gets the built-in tiktok_follow default.
func legacyFollowProfile(ctx context.Context, overlayID, profileType string, lookup alertProfileLookup) (alerts.Profile, bool, error) {
	if profileType != tiktokFollowProfile {
		return alerts.Profile{}, false, nil
	}
	return lookup(ctx, overlayID, sharedFollowProfile)
}
