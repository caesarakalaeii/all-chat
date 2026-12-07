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

package clients

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caesar/all-chat/services/emote-service/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

type mockTwitchLookup struct {
	id        string
	err       error
	called    bool
	lastLogin string
}

func (m *mockTwitchLookup) GetUserID(ctx context.Context, login string) (string, error) {
	m.called = true
	m.lastLogin = login
	if m.err != nil {
		return "", m.err
	}
	return m.id, nil
}

type mockKickLookup struct {
	id       string
	err      error
	called   bool
	lastSlug string
}

func (m *mockKickLookup) GetUserID(ctx context.Context, slug string) (string, error) {
	m.called = true
	m.lastSlug = slug
	if m.err != nil {
		return "", m.err
	}
	return m.id, nil
}

func TestSevenTVClient_FetchEmotes(t *testing.T) {
	channelResponse := `{
		"emote_set": {
			"id": "set-123",
			"name": "Cool Emotes",
			"emotes": [
				{
					"id": "60ae7316f7c927fad14e6ca2",
					"name": "xqcL",
					"data": {
						"host": {
							"url": "//cdn.7tv.app/emote/60ae7316f7c927fad14e6ca2",
							"files": [
								{"name": "1x.webp", "width": 28},
								{"name": "2x.webp", "width": 56}
							]
						}
					}
				}
			]
		}
	}`

	globalResponse := `{
		"id": "global-set",
		"name": "Global Emotes",
		"emotes": [
			{
				"id": "603cac391cd55c0014d989be",
				"name": "Stare",
				"data": {
					"host": {
						"url": "//cdn.7tv.app/emote/603cac391cd55c0014d989be",
						"files": [
							{"name": "1x.webp", "width": 28}
						]
					}
				}
		},
		{
			"id": "603cac391cd55c0014d989bf",
			"name": "OMEGALUL",
			"data": {
				"host": {
					"url": "//cdn.7tv.app/emote/603cac391cd55c0014d989bf",
					"files": [
						{"name": "1x.webp", "width": 28}
					]
				}
			}
		}
	]}`

	// globalResponseWithCollision adds a global emote sharing the channel emote's
	// code (xqcL) with a different id, so a merge-order regression swaps the URL.
	globalResponseWithCollision := `{
		"id": "global-set",
		"name": "Global Emotes",
		"emotes": [
			{
				"id": "603cac391cd55c0014d989c0",
				"name": "xqcL",
				"data": {
					"host": {
						"url": "//cdn.7tv.app/emote/603cac391cd55c0014d989c0",
						"files": [
							{"name": "1x.webp", "width": 28}
						]
					}
				}
			}
		]
	}`

	tests := []struct {
		name                string
		channel             string
		mockTwitchID        string
		mockTwitchErr       error
		channelStatusCode   int
		channelResponse     string
		globalStatusCode    int
		globalResponse      string
		wantEmoteCount      int
		wantErr             bool
		wantErrIs           error
		errContains         string
		twitchCalled        bool
		expectChannelEmotes bool
		expectGlobalEmotes  bool
		wantURL             string
	}{
		{
			name:                "successful fetch with channel and global emotes",
			channel:             "xqc",
			mockTwitchID:        "71092938",
			channelStatusCode:   http.StatusOK,
			channelResponse:     channelResponse,
			globalStatusCode:    http.StatusOK,
			globalResponse:      globalResponse,
			wantEmoteCount:      3, // 1 channel + 2 global
			twitchCalled:        true,
			expectChannelEmotes: true,
			expectGlobalEmotes:  true,
		},
		{
			name:                "channel already numeric",
			channel:             "12345",
			channelStatusCode:   http.StatusOK,
			channelResponse:     channelResponse,
			globalStatusCode:    http.StatusOK,
			globalResponse:      globalResponse,
			wantEmoteCount:      3, // 1 channel + 2 global
			twitchCalled:        false,
			expectChannelEmotes: true,
			expectGlobalEmotes:  true,
		},
		{
			name:               "global emotes only",
			channel:            "global",
			globalStatusCode:   http.StatusOK,
			globalResponse:     globalResponse,
			wantEmoteCount:     2, // Only global emotes
			twitchCalled:       false,
			expectGlobalEmotes: true,
		},
		{
			name:               "channel not found falls back to globals",
			channel:            "missing",
			mockTwitchID:       "9999",
			channelStatusCode:  http.StatusNotFound,
			globalStatusCode:   http.StatusOK,
			globalResponse:     globalResponse,
			wantEmoteCount:     2, // only globals
			twitchCalled:       true,
			expectGlobalEmotes: true,
		},
		{
			name:              "channel not found with global fetch failure propagates error",
			channel:           "missing",
			mockTwitchID:      "9999",
			channelStatusCode: http.StatusNotFound,
			globalStatusCode:  http.StatusInternalServerError,
			wantErr:           true,
			errContains:       "failed to fetch emote set",
			twitchCalled:      true,
		},
		{
			name:              "channel with no 7TV emotes and global fetch failure propagates error",
			channel:           "emptyaccount",
			mockTwitchID:      "71092938",
			channelStatusCode: http.StatusOK,
			channelResponse: `{
				"emote_set": {
					"id": "set-123",
					"name": "Cool Emotes",
					"emotes": []
				}
			}`,
			globalStatusCode: http.StatusInternalServerError,
			wantErr:          true,
			errContains:      "failed to fetch emote set",
			twitchCalled:     true,
		},
		{
			name:              "channel miss with global 429 surfaces rate limit",
			channel:           "missing",
			mockTwitchID:      "9999",
			channelStatusCode: http.StatusNotFound,
			globalStatusCode:  http.StatusTooManyRequests,
			wantErr:           true,
			// The handler opens its cooldown via errors.Is, not the message.
			wantErrIs:    ErrRateLimited,
			twitchCalled: true,
		},
		{
			name:                "channel emotes take precedence on code collision",
			channel:             "xqc",
			mockTwitchID:        "71092938",
			channelStatusCode:   http.StatusOK,
			channelResponse:     channelResponse,
			globalStatusCode:    http.StatusOK,
			globalResponse:      globalResponseWithCollision,
			wantEmoteCount:      1, // both sets' xqcL collapse to the channel one
			twitchCalled:        true,
			expectChannelEmotes: true,
			// Channel emote id 60ae7316… must win over global id 603cac…c0;
			wantURL: "https://cdn.7tv.app/emote/60ae7316f7c927fad14e6ca2/2x.webp",
		},
		{
			name:              "invalid JSON response",
			channel:           "xqc",
			mockTwitchID:      "71092938",
			channelStatusCode: http.StatusOK,
			channelResponse:   `{invalid json}`,
			wantErr:           true,
			errContains:       "failed to decode",
			twitchCalled:      true,
		},
		{
			name:          "twitch lookup error",
			channel:       "xqc",
			mockTwitchErr: errors.New("boom"),
			wantErr:       true,
			errContains:   "failed to resolve",
			twitchCalled:  true,
		},
		{
			name:                "channel emotes with global fetch failure",
			channel:             "xqc",
			mockTwitchID:        "71092938",
			channelStatusCode:   http.StatusOK,
			channelResponse:     channelResponse,
			globalStatusCode:    http.StatusInternalServerError,
			wantEmoteCount:      1, // Only channel emotes (global fetch failed gracefully)
			twitchCalled:        true,
			expectChannelEmotes: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Handle global emote requests
				if strings.HasSuffix(r.URL.Path, "/v3/emote-sets/global") {
					w.WriteHeader(tt.globalStatusCode)
					if tt.globalResponse != "" {
						w.Write([]byte(tt.globalResponse))
					}
					return
				}

				// Handle channel emote requests
				if strings.Contains(r.URL.Path, "/v3/users/twitch/") {
					w.WriteHeader(tt.channelStatusCode)
					if tt.channelResponse != "" {
						w.Write([]byte(tt.channelResponse))
					}
					return
				}

				// Unknown path
				w.WriteHeader(http.StatusNotFound)
			}))
			defer server.Close()

			logger := zaptest.NewLogger(t)
			mockTwitch := &mockTwitchLookup{
				id:  tt.mockTwitchID,
				err: tt.mockTwitchErr,
			}

			client := NewSevenTVClient(logger, mockTwitch, &mockKickLookup{id: "0"})
			client.baseURL = server.URL

			emotes, err := client.FetchEmotes(context.Background(), tt.channel)

			if tt.wantErr {
				require.Error(t, err)
				if tt.wantErrIs != nil {
					assert.ErrorIs(t, err, tt.wantErrIs)
				}
				if tt.errContains != "" {
					assert.Contains(t, err.Error(), tt.errContains)
				}
			} else {
				require.NoError(t, err)
				assert.Len(t, emotes, tt.wantEmoteCount)

				// Verify emote properties
				emoteMap := make(map[string]models.Emote)
				for _, emote := range emotes {
					assert.NotEmpty(t, emote.Code)
					assert.NotEmpty(t, emote.URL)
					assert.Equal(t, "7tv", emote.Provider)
					assert.Equal(t, tt.channel, emote.Channel)
					assert.NoError(t, emote.Validate())
					emoteMap[emote.Code] = emote
				}

				// Verify specific emotes are present if expected
				if tt.expectChannelEmotes {
					_, hasChannelEmote := emoteMap["xqcL"]
					assert.True(t, hasChannelEmote, "Expected channel emote 'xqcL' to be present")
				}
				if tt.expectGlobalEmotes {
					_, hasGlobalEmote := emoteMap["Stare"]
					assert.True(t, hasGlobalEmote, "Expected global emote 'Stare' to be present")
				}
				if tt.wantURL != "" {
					assert.Equal(t, tt.wantURL, emoteMap["xqcL"].URL)
				}
			}

			assert.Equal(t, tt.twitchCalled, mockTwitch.called)
		})
	}
}

func TestSevenTVClient_FetchEmotes_NullEmoteSet(t *testing.T) {
	// Since 2026-08-03, /v3/users/{platform}/{platform_id} returns emote_set as
	// null and only carries emote_set_id; the set contents must be fetched via
	// a follow-up /v3/emote-sets/{id} call.
	connectionResponse := `{
		"id": "71092938",
		"platform": "TWITCH",
		"username": "xqc",
		"emote_set_id": "set-123",
		"emote_set": null
	}`

	setResponse := `{
		"id": "set-123",
		"name": "Cool Emotes",
		"emotes": [
			{
				"id": "60ae7316f7c927fad14e6ca2",
				"name": "xqcL",
				"data": {
					"host": {
						"url": "//cdn.7tv.app/emote/60ae7316f7c927fad14e6ca2",
						"files": [{"name": "1x.webp", "width": 28}]
					}
				}
			}
		]
	}`

	globalResponse := `{
		"id": "global-set",
		"name": "Global Emotes",
		"emotes": [
			{
				"id": "603cac391cd55c0014d989be",
				"name": "Stare",
				"data": {
					"host": {
						"url": "//cdn.7tv.app/emote/603cac391cd55c0014d989be",
						"files": [{"name": "1x.webp", "width": 28}]
					}
				}
			}
		]
	}`

	tests := []struct {
		name               string
		connectionResponse string
		setStatusCode      int
		setResponse        string
		wantEmotes         []string
		wantMissingEmotes  []string
		wantSetFetch       bool
	}{
		{
			name:               "null emote_set resolves via emote_set_id follow-up fetch",
			connectionResponse: connectionResponse,
			setStatusCode:      http.StatusOK,
			setResponse:        setResponse,
			wantEmotes:         []string{"xqcL", "Stare"},
			wantSetFetch:       true,
		},
		{
			name:               "null emote_set and null emote_set_id yields globals only",
			connectionResponse: `{"id": "71092938", "platform": "TWITCH", "username": "xqc", "emote_set_id": null, "emote_set": null}`,
			wantEmotes:         []string{"Stare"},
			wantMissingEmotes:  []string{"xqcL"},
		},
		{
			name:               "dangling emote_set_id (set deleted) degrades to globals only",
			connectionResponse: connectionResponse,
			setStatusCode:      http.StatusNotFound,
			wantEmotes:         []string{"Stare"},
			wantMissingEmotes:  []string{"xqcL"},
			wantSetFetch:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sawSetFetch := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/v3/emote-sets/global"):
					w.WriteHeader(http.StatusOK)
					w.Write([]byte(globalResponse))
				case strings.Contains(r.URL.Path, "/v3/emote-sets/set-123"):
					sawSetFetch = true
					w.WriteHeader(tt.setStatusCode)
					if tt.setResponse != "" {
						w.Write([]byte(tt.setResponse))
					}
				case strings.Contains(r.URL.Path, "/v3/users/twitch/"):
					w.WriteHeader(http.StatusOK)
					w.Write([]byte(tt.connectionResponse))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			logger := zaptest.NewLogger(t)
			client := NewSevenTVClient(logger, &mockTwitchLookup{id: "71092938"}, &mockKickLookup{id: "0"})
			client.baseURL = server.URL

			emotes, err := client.FetchEmotes(context.Background(), "xqc")

			require.NoError(t, err)
			assert.Equal(t, tt.wantSetFetch, sawSetFetch, "emote-set follow-up fetch expectation")

			emoteMap := make(map[string]models.Emote)
			for _, e := range emotes {
				emoteMap[e.Code] = e
			}
			for _, code := range tt.wantEmotes {
				assert.Contains(t, emoteMap, code)
			}
			for _, code := range tt.wantMissingEmotes {
				assert.NotContains(t, emoteMap, code)
			}
		})
	}
}

// A chatter's own emotes are their 7TV personal set (the PERSONAL flag, 4), not
// emote_set_id: that is the set active in the chatter's own channel, up to 1000
// emotes that 7TV never shows on their messages in other channels. Using it
// turned ordinary words into emotes for anyone who runs a 7TV channel.
func TestSevenTVClient_FetchUserEmotes_ReturnsPersonalSetNotChannelSet(t *testing.T) {
	var channelSetFetched atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/v3/emote-sets/personal-set"):
			w.Write([]byte(`{"id": "personal-set", "name": "Personal Emotes", "flags": 4, "emotes": [{
				"id": "emote-1", "name": "myEmote",
				"data": {"host": {"url": "//cdn.7tv.app/emote/emote-1", "files": [{"name": "1x.webp", "width": 28}]}}
			}]}`))
		case strings.Contains(r.URL.Path, "/v3/emote-sets/channel-set"):
			channelSetFetched.Store(true)
			w.Write([]byte(`{"id": "channel-set", "name": "My Channel", "emotes": [{
				"id": "emote-2", "name": "Clap",
				"data": {"host": {"url": "//cdn.7tv.app/emote/emote-2", "files": [{"name": "1x.webp", "width": 28}]}}
			}]}`))
		case strings.Contains(r.URL.Path, "/v3/users/twitch/"):
			w.Write([]byte(`{"id": "123", "platform": "TWITCH", "emote_set_id": "channel-set", "emote_set": null,
				"user": {"emote_sets": [{"id": "channel-set", "flags": 0}, {"id": "personal-set", "flags": 4}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := NewSevenTVClient(zaptest.NewLogger(t), &mockTwitchLookup{id: "123"}, &mockKickLookup{id: "0"})
	client.baseURL = server.URL

	emotes, err := client.FetchUserEmotes(context.Background(), "twitch", "123")

	require.NoError(t, err)
	require.Len(t, emotes, 1)
	assert.Equal(t, "myEmote", emotes[0].Code)
	assert.False(t, channelSetFetched.Load(), "the chatter's channel set must not be fetched")
}

// Most chatters have no personal set (it needs a 7TV subscription): no emotes,
// and no follow-up set fetch.
func TestSevenTVClient_FetchUserEmotes_NoPersonalSet(t *testing.T) {
	var setFetches atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/v3/emote-sets/"):
			setFetches.Add(1)
			w.Write([]byte(`{"id": "channel-set", "emotes": []}`))
		case strings.Contains(r.URL.Path, "/v3/users/twitch/"):
			w.Write([]byte(`{"id": "123", "emote_set_id": "channel-set", "user": {"emote_sets": [{"id": "channel-set", "flags": 0}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := NewSevenTVClient(zaptest.NewLogger(t), &mockTwitchLookup{id: "123"}, &mockKickLookup{id: "0"})
	client.baseURL = server.URL

	emotes, err := client.FetchUserEmotes(context.Background(), "twitch", "123")

	require.NoError(t, err)
	assert.Empty(t, emotes)
	assert.Zero(t, setFetches.Load())
}

func TestSevenTVClient_Provider(t *testing.T) {
	logger := zaptest.NewLogger(t)
	client := NewSevenTVClient(logger, &mockTwitchLookup{id: "1"}, &mockKickLookup{id: "0"})
	assert.Equal(t, "7tv", client.Provider())
}

func TestSevenTVClient_FetchCombinedEmotes_NonTwitchPlatform_NoConnection(t *testing.T) {
	// Verifies fallback behavior: when a non-Twitch platform has no 7TV connection
	// (and no twitch_channel hint), only global emotes are returned. The platform
	// connection lookup is attempted and gracefully degrades on 404.
	globalResponse := `{
		"id": "global-set",
		"name": "Global Emotes",
		"emotes": [
			{
				"id": "603cac391cd55c0014d989be",
				"name": "POGGERS",
				"data": {
					"host": {
						"url": "//cdn.7tv.app/emote/603cac391cd55c0014d989be",
						"files": [
							{"name": "1x.webp", "width": 28}
						]
					}
				}
			}
		]
	}`

	tests := []struct {
		name               string
		platform           string
		channel            string
		userID             string
		wantPlatformLookup string
		kickLookupCalled   bool
	}{
		{
			name:               "youtube — connection lookup attempted, falls back to globals on 404",
			platform:           "youtube",
			channel:            "UCxxxxxxxxxxxxxx",
			userID:             "UCyyyyyy",
			wantPlatformLookup: "youtube",
		},
		{
			name:               "kick — slug resolved, connection lookup attempted, falls back to globals",
			platform:           "kick",
			channel:            "xqc",
			userID:             "12345",
			wantPlatformLookup: "kick",
			kickLookupCalled:   true,
		},
		{
			name:     "tiktok — no connection support, globals only",
			platform: "tiktok",
			channel:  "@someuser",
			userID:   "67890",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var sawPlatformLookup string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/v3/emote-sets/global") {
					w.WriteHeader(http.StatusOK)
					w.Write([]byte(globalResponse))
					return
				}
				if strings.Contains(r.URL.Path, "/v3/users/youtube/") {
					sawPlatformLookup = "youtube"
				}
				if strings.Contains(r.URL.Path, "/v3/users/kick/") {
					sawPlatformLookup = "kick"
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer server.Close()

			logger := zaptest.NewLogger(t)
			mockTwitch := &mockTwitchLookup{id: "ignored"}
			mockKick := &mockKickLookup{id: "12345"}

			client := NewSevenTVClient(logger, mockTwitch, mockKick)
			client.baseURL = server.URL

			emotes, err := client.FetchCombinedEmotes(context.Background(), tt.channel, tt.platform, tt.userID, "", "")

			require.NoError(t, err)
			assert.False(t, mockTwitch.called, "Twitch lookup should not be called for non-Twitch platforms without hint")
			assert.Equal(t, tt.kickLookupCalled, mockKick.called, "Kick lookup invocation expectation")
			assert.Equal(t, tt.wantPlatformLookup, sawPlatformLookup, "Expected platform connection lookup")

			found := false
			for _, e := range emotes {
				if e.Code == "POGGERS" {
					found = true
				}
			}
			assert.True(t, found, "Expected global emote 'POGGERS' to be present")
		})
	}
}

func TestSevenTVClient_FetchCombinedEmotes_NonTwitchPlatform_ConnectionFound(t *testing.T) {
	// Verifies the new behavior: when a non-Twitch platform DOES have a 7TV
	// connection, channel-specific emotes are returned alongside globals.
	youtubeChannelResponse := `{
		"emote_set": {
			"id": "yt-set",
			"name": "YouTuber Emotes",
			"emotes": [{
				"id": "yt-emote-1",
				"name": "ytPog",
				"data": {"host": {"url": "//cdn.7tv.app/emote/yt-emote-1", "files": [{"name": "1x.webp", "width": 28}]}}
			}]
		}
	}`
	kickChannelResponse := `{
		"emote_set": {
			"id": "kick-set",
			"name": "Kick Streamer Emotes",
			"emotes": [{
				"id": "kick-emote-1",
				"name": "kickW",
				"data": {"host": {"url": "//cdn.7tv.app/emote/kick-emote-1", "files": [{"name": "1x.webp", "width": 28}]}}
			}]
		}
	}`
	globalResponse := `{
		"id": "global-set",
		"name": "Global Emotes",
		"emotes": [{
			"id": "global-1",
			"name": "POGGERS",
			"data": {"host": {"url": "//cdn.7tv.app/emote/global-1", "files": [{"name": "1x.webp", "width": 28}]}}
		}]
	}`

	tests := []struct {
		name             string
		platform         string
		channel          string
		response         string
		expectedEmote    string
		kickLookupCalled bool
	}{
		{
			name:          "youtube connection returns channel emotes",
			platform:      "youtube",
			channel:       "UCxxxxxxxxxxxxxx",
			response:      youtubeChannelResponse,
			expectedEmote: "ytPog",
		},
		{
			name:             "kick slug resolves and connection returns channel emotes",
			platform:         "kick",
			channel:          "somekickslug",
			response:         kickChannelResponse,
			expectedEmote:    "kickW",
			kickLookupCalled: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/v3/emote-sets/global") {
					w.WriteHeader(http.StatusOK)
					w.Write([]byte(globalResponse))
					return
				}
				if strings.Contains(r.URL.Path, "/v3/users/youtube/") || strings.Contains(r.URL.Path, "/v3/users/kick/") {
					w.WriteHeader(http.StatusOK)
					w.Write([]byte(tt.response))
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer server.Close()

			logger := zaptest.NewLogger(t)
			mockKick := &mockKickLookup{id: "98765"}
			client := NewSevenTVClient(logger, &mockTwitchLookup{}, mockKick)
			client.baseURL = server.URL

			emotes, err := client.FetchCombinedEmotes(context.Background(), tt.channel, tt.platform, "", "", "")

			require.NoError(t, err)
			assert.Equal(t, tt.kickLookupCalled, mockKick.called, "Kick lookup invocation expectation")

			emoteMap := make(map[string]models.Emote)
			for _, e := range emotes {
				emoteMap[e.Code] = e
			}
			assert.Contains(t, emoteMap, tt.expectedEmote, "Expected channel emote from platform connection")
			assert.Contains(t, emoteMap, "POGGERS", "Expected global emote alongside channel emotes")
		})
	}
}

func TestSevenTVClient_FetchCombinedEmotes_TwitchChannelHint(t *testing.T) {
	channelResponse := `{
		"emote_set": {
			"id": "set-123",
			"name": "Channel Emotes",
			"emotes": [
				{
					"id": "emote-abc",
					"name": "ariW",
					"data": {
						"host": {
							"url": "//cdn.7tv.app/emote/emote-abc",
							"files": [{"name": "1x.webp", "width": 28}]
						}
					}
				}
			]
		}
	}`

	globalResponse := `{
		"id": "global-set",
		"name": "Global Emotes",
		"emotes": [
			{
				"id": "emote-global",
				"name": "POGGERS",
				"data": {
					"host": {
						"url": "//cdn.7tv.app/emote/emote-global",
						"files": [{"name": "1x.webp", "width": 28}]
					}
				}
			}
		]
	}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v3/emote-sets/global") {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(globalResponse))
			return
		}
		if strings.Contains(r.URL.Path, "/v3/users/twitch/") {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(channelResponse))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	logger := zaptest.NewLogger(t)
	mockTwitch := &mockTwitchLookup{id: "71092938"}

	client := NewSevenTVClient(logger, mockTwitch, &mockKickLookup{id: "0"})
	client.baseURL = server.URL

	// YouTube message with twitch_channel hint should get channel emotes via the Twitch channel
	emotes, err := client.FetchCombinedEmotes(context.Background(), "UCxxxxxx", "youtube", "", "xqc", "")

	require.NoError(t, err)
	assert.True(t, mockTwitch.called, "Twitch lookup should be called when twitch_channel hint is provided")

	emoteMap := make(map[string]models.Emote)
	for _, e := range emotes {
		emoteMap[e.Code] = e
	}
	assert.Contains(t, emoteMap, "ariW", "Expected channel emote 'ariW' from Twitch hint")
	assert.Contains(t, emoteMap, "POGGERS", "Expected global emote 'POGGERS'")
}

func TestSevenTVClient_Timeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	logger := zaptest.NewLogger(t)
	client := NewSevenTVClient(logger, &mockTwitchLookup{id: "1"}, &mockKickLookup{id: "0"})
	client.baseURL = server.URL
	client.httpClient.Timeout = 50 * time.Millisecond

	ctx := context.Background()
	_, err := client.FetchEmotes(ctx, "xqc")

	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "deadline") || strings.Contains(err.Error(), "Timeout"))
}
