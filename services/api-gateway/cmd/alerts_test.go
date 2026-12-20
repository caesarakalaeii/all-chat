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
	"testing"
	"time"

	"github.com/caesar/all-chat/shared/alerts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const bitsAlert = `{"alert_id":"a-1","overlay_id":"o-1","platform":"twitch","event_type":"bits",
"event_data":{"type":"bits","tier":"high","value":{"amount":100,"currency":"bits","display_text":"100 bits"},"duration":8,"is_update":false},
"user":{"id":"u-1","name":"SomeChatter","avatar_url":""},"message":"take my bits","occurred_at":"2026-10-16T12:00:00Z"}`

var frameTime = time.Date(2026, 10, 16, 12, 0, 1, 0, time.UTC)

func noProfile(context.Context, string, string) (alerts.Profile, bool, error) {
	return alerts.Profile{}, false, nil
}

func decodeFrame(t *testing.T, frame []byte) (string, map[string]json.RawMessage) {
	t.Helper()
	var env struct {
		Type string                     `json:"type"`
		Data map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(frame, &env), string(frame))
	return env.Type, env.Data
}

func TestBuildAlertFrame_ForwardsTheAlertWithTheDefaultProfile(t *testing.T) {
	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(bitsAlert), noProfile, frameTime)
	require.NoError(t, err)
	require.NotNil(t, frame)

	typ, data := decodeFrame(t, frame)
	assert.Equal(t, "alert", typ)
	for _, k := range []string{"alert_id", "overlay_id", "platform", "event_type", "event_data", "user", "message", "occurred_at"} {
		assert.Contains(t, data, k, "the alert envelope is forwarded unchanged")
	}
	var profile alerts.ResolvedProfile
	require.NoError(t, json.Unmarshal(data["profile"], &profile))
	def, _ := alerts.DefaultProfile("bits")
	assert.Equal(t, def, profile.Profile)
	assert.Equal(t, "SomeChatter cheered 100 bits!", profile.Text)
}

func TestBuildAlertFrame_UsesTheSavedProfile(t *testing.T) {
	saved, _ := alerts.DefaultProfile("bits")
	saved.TextTemplate = "{username}: {message} ({count} {nope})"
	saved.SoundURL = "https://media.allch.at/u/ding.mp3"
	saved.CustomHTML = "<b data-alert-text></b>"
	saved.CustomCSS = "b { color: gold }"
	saved.CustomJS = "onAlert(function () {})"
	lookup := func(_ context.Context, overlayID, eventType string) (alerts.Profile, bool, error) {
		assert.Equal(t, "o-1", overlayID)
		if eventType == alerts.AllEvents {
			return alerts.Profile{}, false, nil
		}
		assert.Equal(t, "bits", eventType)
		return saved, true, nil
	}

	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(bitsAlert), lookup, frameTime)
	require.NoError(t, err)
	_, data := decodeFrame(t, frame)
	var profile alerts.ResolvedProfile
	require.NoError(t, json.Unmarshal(data["profile"], &profile))
	assert.Equal(t, "SomeChatter: take my bits (100 {nope})", profile.Text)
	assert.Equal(t, saved.SoundURL, profile.SoundURL)
	// Custom code reaches the overlay in the frame: the renderer needs no second fetch.
	assert.Equal(t, saved.CustomHTML, profile.CustomHTML)
	assert.Equal(t, saved.CustomCSS, profile.CustomCSS)
	assert.Equal(t, saved.CustomJS, profile.CustomJS)
}

func TestBuildAlertFrame_DropsDisabledProfiles(t *testing.T) {
	off, _ := alerts.DefaultProfile("bits")
	off.Enabled = false
	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(bitsAlert),
		func(context.Context, string, string) (alerts.Profile, bool, error) { return off, true, nil }, frameTime)
	require.NoError(t, err)
	assert.Nil(t, frame, "a streamer who switched an event type off must not see it")
}

// profileLookup serves saved profiles by event type, AllEvents included.
func profileLookup(saved ...alerts.Profile) alertProfileLookup {
	return func(_ context.Context, _, eventType string) (alerts.Profile, bool, error) {
		for _, p := range saved {
			if p.EventType == eventType {
				return p, true, nil
			}
		}
		return alerts.Profile{}, false, nil
	}
}

func resolvedProfile(t *testing.T, frame []byte) alerts.ResolvedProfile {
	t.Helper()
	require.NotNil(t, frame)
	_, data := decodeFrame(t, frame)
	var profile alerts.ResolvedProfile
	require.NoError(t, json.Unmarshal(data["profile"], &profile))
	return profile
}

// One GIF set on the base style reaches every event type the streamer never
// configured on its own (ADR-0075).
func TestBuildAlertFrame_UnsavedEventTypesUseTheBaseStyle(t *testing.T) {
	base, _ := alerts.DefaultProfile(alerts.AllEvents)
	base.ImageURL = "https://static.klipy.com/party.gif"
	base.DurationMs = 9000

	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(bitsAlert), profileLookup(base), frameTime)
	require.NoError(t, err)
	profile := resolvedProfile(t, frame)
	assert.Equal(t, "bits", profile.EventType)
	assert.Equal(t, base.ImageURL, profile.ImageURL)
	assert.Equal(t, 9000, profile.DurationMs)
	assert.Equal(t, "SomeChatter cheered 100 bits!", profile.Text, "the text stays per event type")
}

func TestBuildAlertFrame_ASavedEventTypeOverridesTheBaseStyle(t *testing.T) {
	base, _ := alerts.DefaultProfile(alerts.AllEvents)
	base.ImageURL = "https://static.klipy.com/party.gif"
	base.SoundURL = "https://media.allch.at/ding.mp3"
	bits, _ := alerts.DefaultProfile("bits")
	bits.ImageURL = "https://static.klipy.com/bits.gif"

	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(bitsAlert), profileLookup(base, bits), frameTime)
	require.NoError(t, err)
	profile := resolvedProfile(t, frame)
	assert.Equal(t, bits.ImageURL, profile.ImageURL)
	assert.Equal(t, base.SoundURL, profile.SoundURL)
}

func TestBuildAlertFrame_ABaseStyleSwitchedOffDropsEveryAlert(t *testing.T) {
	base, _ := alerts.DefaultProfile(alerts.AllEvents)
	base.Enabled = false
	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(bitsAlert), profileLookup(base), frameTime)
	require.NoError(t, err)
	assert.Nil(t, frame)
}

func TestBuildAlertFrame_FallsBackToTheDefaultWhenTheLookupFails(t *testing.T) {
	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(bitsAlert),
		func(context.Context, string, string) (alerts.Profile, bool, error) {
			return alerts.Profile{}, false, errors.New("db down")
		}, frameTime)
	require.Error(t, err, "the caller logs the lookup failure")
	require.NotNil(t, frame, "but the alert still reaches the overlay")
	_, data := decodeFrame(t, frame)
	assert.Contains(t, data, "profile")
}

func TestBuildAlertFrame_EventTypesWithoutProfilesCarryNone(t *testing.T) {
	raw := `{"alert_id":"a-2","overlay_id":"o-1","platform":"tiktok","event_type":"like_aggregate","event_data":null,"user":{"id":"","name":"x","avatar_url":""},"occurred_at":"2026-10-16T12:00:00Z"}`
	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(raw), noProfile, frameTime)
	require.NoError(t, err)
	_, data := decodeFrame(t, frame)
	assert.NotContains(t, data, "profile")
	assert.Contains(t, data, "alert_id")
}

// A TikTok follow is published under the raw event type "follow", the one
// Twitch follows also use, but resolves the tiktok_follow profile so the two
// platforms can carry different media (shared/alerts ProfileEventType).
const tiktokFollowAlert = `{"alert_id":"a-3","overlay_id":"o-1","platform":"tiktok","event_type":"follow",
"event_data":{"type":"follow","tier":"low","value":{"amount":1,"currency":"follow","display_text":"New follower"},"duration":5,"is_update":false},
"user":{"id":"u-2","name":"SomeTikToker","avatar_url":""},"message":"","occurred_at":"2026-10-16T12:00:00Z"}`

const twitchFollowAlert = `{"alert_id":"a-4","overlay_id":"o-1","platform":"twitch","event_type":"follow",
"event_data":{"type":"follow","tier":"low","value":{"amount":1,"currency":"follow","display_text":"New follower"},"duration":5,"is_update":false},
"user":{"id":"u-3","name":"SomeTwitchUser","avatar_url":""},"message":"","occurred_at":"2026-10-16T12:00:00Z"}`

func TestBuildAlertFrame_ATikTokFollowUsesTheSavedTikTokFollowProfile(t *testing.T) {
	tiktok, _ := alerts.DefaultProfile("tiktok_follow")
	tiktok.ImageURL = "https://static.klipy.com/tiktok.gif"
	tiktok.TextTemplate = "{username} followed on TikTok!"
	follow, _ := alerts.DefaultProfile("follow")
	follow.ImageURL = "https://static.klipy.com/twitch.gif"

	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(tiktokFollowAlert), profileLookup(follow, tiktok), frameTime)
	require.NoError(t, err)
	profile := resolvedProfile(t, frame)
	assert.Equal(t, "tiktok_follow", profile.EventType)
	assert.Equal(t, tiktok.ImageURL, profile.ImageURL)
	assert.Equal(t, "SomeTikToker followed on TikTok!", profile.Text)
}

// A streamer who customised Follow before TikTok had its own profile keeps
// that alert until they save a TikTok-specific one.
func TestBuildAlertFrame_ATikTokFollowFallsBackToTheSavedFollowProfile(t *testing.T) {
	follow, _ := alerts.DefaultProfile("follow")
	follow.ImageURL = "https://static.klipy.com/heart.gif"
	follow.SoundURL = "https://media.allch.at/u/follow.mp3"
	follow.DurationMs = 7000
	base, _ := alerts.DefaultProfile(alerts.AllEvents)
	base.DurationMs = 9000

	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(tiktokFollowAlert), profileLookup(base, follow), frameTime)
	require.NoError(t, err)
	profile := resolvedProfile(t, frame)
	assert.Equal(t, follow.ImageURL, profile.ImageURL)
	assert.Equal(t, follow.SoundURL, profile.SoundURL)
	assert.Equal(t, 7000, profile.DurationMs, "the fallback counts as saved, so it keeps its own timing")
}

func TestBuildAlertFrame_ATikTokFollowWithNothingSavedUsesTheTikTokFollowDefault(t *testing.T) {
	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(tiktokFollowAlert), noProfile, frameTime)
	require.NoError(t, err)
	profile := resolvedProfile(t, frame)
	def, _ := alerts.DefaultProfile("tiktok_follow")
	assert.Equal(t, def, profile.Profile)
}

func TestBuildAlertFrame_ATwitchFollowIgnoresTheTikTokFollowProfile(t *testing.T) {
	tiktok, _ := alerts.DefaultProfile("tiktok_follow")
	tiktok.ImageURL = "https://static.klipy.com/tiktok.gif"

	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(twitchFollowAlert), profileLookup(tiktok), frameTime)
	require.NoError(t, err)
	profile := resolvedProfile(t, frame)
	assert.Equal(t, "follow", profile.EventType)
	assert.Empty(t, profile.ImageURL)
}

func TestBuildAlertFrame_ATikTokFollowSwitchedOffDropsTheFrame(t *testing.T) {
	off, _ := alerts.DefaultProfile("tiktok_follow")
	off.Enabled = false
	follow, _ := alerts.DefaultProfile("follow")

	frame, err := buildAlertFrame(context.Background(), "o-1", []byte(tiktokFollowAlert), profileLookup(follow, off), frameTime)
	require.NoError(t, err)
	assert.Nil(t, frame, "the TikTok profile wins, switched off included")
}

func TestBuildAlertFrame_RejectsGarbage(t *testing.T) {
	frame, err := buildAlertFrame(context.Background(), "o-1", []byte("not json"), noProfile, frameTime)
	assert.Error(t, err)
	assert.Nil(t, frame)
}

// Goal and list_update frames (ADR-0072) share the alerts channel but are not
// alerts: forwarded unchanged under their own WS type, with no profile lookup.
func TestBuildAlertFrame_ForwardsGoalAndListFramesUnderTheirOwnType(t *testing.T) {
	failLookup := func(context.Context, string, string) (alerts.Profile, bool, error) {
		t.Fatal("goal/list frames must not resolve an alert profile")
		return alerts.Profile{}, false, nil
	}
	for typ, payload := range map[string]string{
		"goal":        `{"type":"goal","overlay_id":"o-1","goal":"followers","current":12,"target":100,"title":"F"}`,
		"list_update": `{"type":"list_update","overlay_id":"o-1","category":"bits","entries":[{"rank":1,"name":"A","platform":"twitch","amount":5}]}`,
	} {
		frame, err := buildAlertFrame(context.Background(), "o-1", []byte(payload), failLookup, frameTime)
		require.NoError(t, err)
		gotType, data := decodeFrame(t, frame)
		assert.Equal(t, typ, gotType)
		assert.NotContains(t, data, "profile")
		assert.Contains(t, data, "overlay_id")
	}
}
