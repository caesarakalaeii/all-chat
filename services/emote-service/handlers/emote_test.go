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

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/caesar/all-chat/services/emote-service/cache"
	"github.com/caesar/all-chat/services/emote-service/models"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// mockEmoteClient for testing
type mockEmoteClient struct {
	emotes      []models.Emote
	err         error
	provider    string
	fetchCalls  atomic.Int64
	lastChannel atomic.Value
}

func (m *mockEmoteClient) FetchEmotes(ctx context.Context, channel string) ([]models.Emote, error) {
	m.fetchCalls.Add(1)
	m.lastChannel.Store(channel)
	return m.emotes, m.err
}

func (m *mockEmoteClient) Provider() string {
	return m.provider
}

// mockEmoteCache for testing. The handler fans provider fetches out across goroutines,
// so this shared cache must be safe for concurrent Get/Set.
type mockEmoteCache struct {
	mu           sync.Mutex
	data         map[string][]models.Emote
	negativeKeys []string
}

func newMockEmoteCache() *mockEmoteCache {
	return &mockEmoteCache{
		data: make(map[string][]models.Emote),
	}
}

func (m *mockEmoteCache) Get(ctx context.Context, provider, channel string) ([]models.Emote, error) {
	key := provider + ":" + channel
	m.mu.Lock()
	defer m.mu.Unlock()
	emotes, ok := m.data[key]
	if !ok {
		return nil, cache.ErrCacheMiss
	}
	return emotes, nil
}

func (m *mockEmoteCache) Set(ctx context.Context, provider, channel string, emotes []models.Emote) error {
	key := provider + ":" + channel
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = emotes
	return nil
}

func (m *mockEmoteCache) SetNegative(ctx context.Context, provider, channel string) error {
	key := provider + ":" + channel
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = []models.Emote{}
	m.negativeKeys = append(m.negativeKeys, key)
	return nil
}

func TestEmoteHandler_GetChannelEmotes(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name           string
		channel        string
		setupClients   func() map[string]EmoteClient
		setupCache     func() EmoteCache
		wantStatusCode int
		wantEmoteCount int
		wantErr        bool
	}{
		{
			name:    "successful fetch from all providers",
			channel: "xqc",
			setupClients: func() map[string]EmoteClient {
				return map[string]EmoteClient{
					"7tv": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "OMEGALUL", URL: "https://7tv.app/1", Provider: "7tv", Channel: "xqc"},
						},
						provider: "7tv",
					},
					"bttv": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "xqcL", URL: "https://bttv.net/1", Provider: "bttv", Channel: "xqc"},
						},
						provider: "bttv",
					},
					"ffz": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "xqcT", URL: "https://ffz.com/1", Provider: "ffz", Channel: "xqc"},
						},
						provider: "ffz",
					},
				}
			},
			setupCache:     func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode: http.StatusOK,
			wantEmoteCount: 3,
			wantErr:        false,
		},
		{
			name:    "channel name with spaces",
			channel: "Caesar LP",
			setupClients: func() map[string]EmoteClient {
				return map[string]EmoteClient{
					"7tv": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "PogChamp", URL: "https://7tv.app/pogchamp", Provider: "7tv", Channel: "Caesar LP"},
						},
						provider: "7tv",
					},
				}
			},
			setupCache:     func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode: http.StatusOK,
			wantEmoteCount: 1,
			wantErr:        false,
		},
		{
			name:    "cache hit - no external API calls",
			channel: "shroud",
			setupClients: func() map[string]EmoteClient {
				return map[string]EmoteClient{
					"7tv": &mockEmoteClient{
						emotes:   []models.Emote{},
						err:      errors.New("should not be called"),
						provider: "7tv",
					},
				}
			},
			setupCache: func() EmoteCache {
				cache := newMockEmoteCache()
				cache.data["7tv:shroud"] = []models.Emote{
					{Code: "Cached", URL: "https://cached.com/1", Provider: "7tv", Channel: "shroud"},
				}
				cache.data["bttv:shroud"] = []models.Emote{}
				cache.data["ffz:shroud"] = []models.Emote{}
				return cache
			},
			wantStatusCode: http.StatusOK,
			wantEmoteCount: 1,
			wantErr:        false,
		},
		{
			name:    "missing channel parameter",
			channel: "",
			setupClients: func() map[string]EmoteClient {
				return map[string]EmoteClient{}
			},
			setupCache:     func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode: http.StatusNotFound, // Gin returns 404 for missing path params
			wantErr:        true,
		},
		{
			name:    "one provider fails, others succeed",
			channel: "xqc",
			setupClients: func() map[string]EmoteClient {
				return map[string]EmoteClient{
					"7tv": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "OMEGALUL", URL: "https://7tv.app/1", Provider: "7tv", Channel: "xqc"},
						},
						provider: "7tv",
					},
					"bttv": &mockEmoteClient{
						emotes:   nil,
						err:      errors.New("API error"),
						provider: "bttv",
					},
					"ffz": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "xqcT", URL: "https://ffz.com/1", Provider: "ffz", Channel: "xqc"},
						},
						provider: "ffz",
					},
				}
			},
			setupCache:     func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode: http.StatusOK,
			wantEmoteCount: 2, // Only 7TV and FFZ succeed
			wantErr:        false,
		},
		{
			name:    "invalid channel characters rejected",
			channel: "bad!channel",
			setupClients: func() map[string]EmoteClient {
				return map[string]EmoteClient{}
			},
			setupCache:     func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode: http.StatusBadRequest,
			wantErr:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger := zaptest.NewLogger(t)
			handler := NewEmoteHandler(tt.setupClients(), tt.setupCache(), logger, nil)

			router := gin.New()
			router.GET("/emotes/channel/:channel", handler.GetChannelEmotes)

			req, _ := http.NewRequest("GET", "/emotes/channel/"+tt.channel, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, tt.wantStatusCode, w.Code)

			if !tt.wantErr {
				var resp models.EmoteResponse
				err := json.Unmarshal(w.Body.Bytes(), &resp)
				require.NoError(t, err)
				assert.Equal(t, tt.channel, resp.Channel)
				assert.Len(t, resp.Emotes, tt.wantEmoteCount)
			}
		})
	}
}

func TestEmoteHandler_GetProviderEmotes(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name           string
		provider       string
		channel        string
		setupClient    func() EmoteClient
		setupCache     func() EmoteCache
		wantStatusCode int
		wantEmoteCount int
	}{
		{
			name:     "7tv emotes",
			provider: "7tv",
			channel:  "xqc",
			setupClient: func() EmoteClient {
				return &mockEmoteClient{
					emotes: []models.Emote{
						{Code: "OMEGALUL", URL: "https://7tv.app/1", Provider: "7tv", Channel: "xqc"},
						{Code: "LULW", URL: "https://7tv.app/2", Provider: "7tv", Channel: "xqc"},
					},
					provider: "7tv",
				}
			},
			setupCache:     func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode: http.StatusOK,
			wantEmoteCount: 2,
		},
		{
			name:     "bttv emotes",
			provider: "bttv",
			channel:  "shroud",
			setupClient: func() EmoteClient {
				return &mockEmoteClient{
					emotes: []models.Emote{
						{Code: "shroudW", URL: "https://bttv.net/1", Provider: "bttv", Channel: "shroud"},
					},
					provider: "bttv",
				}
			},
			setupCache:     func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode: http.StatusOK,
			wantEmoteCount: 1,
		},
		{
			name:     "ffz emotes",
			provider: "ffz",
			channel:  "lirik",
			setupClient: func() EmoteClient {
				return &mockEmoteClient{
					emotes:   []models.Emote{},
					provider: "ffz",
				}
			},
			setupCache:     func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode: http.StatusOK,
			wantEmoteCount: 0,
		},
		{
			name:     "cache hit",
			provider: "7tv",
			channel:  "xqc",
			setupClient: func() EmoteClient {
				return &mockEmoteClient{
					emotes:   nil,
					err:      errors.New("should not be called"),
					provider: "7tv",
				}
			},
			setupCache: func() EmoteCache {
				cache := newMockEmoteCache()
				cache.data["7tv:xqc"] = []models.Emote{
					{Code: "Cached", URL: "https://cached.com/1", Provider: "7tv", Channel: "xqc"},
				}
				return cache
			},
			wantStatusCode: http.StatusOK,
			wantEmoteCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger := zaptest.NewLogger(t)
			clients := map[string]EmoteClient{
				tt.provider: tt.setupClient(),
			}
			handler := NewEmoteHandler(clients, tt.setupCache(), logger, nil)

			router := gin.New()
			router.GET("/emotes/:provider/:channel", handler.GetProviderEmotes)

			req, _ := http.NewRequest("GET", "/emotes/"+tt.provider+"/"+tt.channel, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, tt.wantStatusCode, w.Code)

			var resp models.EmoteResponse
			err := json.Unmarshal(w.Body.Bytes(), &resp)
			require.NoError(t, err)
			assert.Equal(t, tt.channel, resp.Channel)
			assert.Len(t, resp.Emotes, tt.wantEmoteCount)
		})
	}
}

func TestEmoteHandler_GetChannelEmotes_WithTwitchGlobalForNonTwitchPlatform(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name            string
		channel         string
		platform        string
		twitchChannel   string
		setupClients    func() map[string]EmoteClient
		setupCache      func() EmoteCache
		wantStatusCode  int
		wantEmoteCount  int
		hasTwitchGlobal bool
		// wantGlobalLookup asserts BTTV/FFZ were fetched for "global" rather
		// than the platform id (mocks below capture the channel argument).
		wantGlobalLookup bool
	}{
		{
			name:          "YouTube channel with linked Twitch includes Twitch global + provider emotes",
			channel:       "somechannel",
			platform:      "youtube",
			twitchChannel: "linkedtwitch",
			setupClients: func() map[string]EmoteClient {
				return map[string]EmoteClient{
					"twitch": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "Kappa", URL: "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/2.0", Provider: "twitch", Channel: "global"},
							{Code: "PogChamp", URL: "https://static-cdn.jtvnw.net/emoticons/v2/305954156/default/dark/2.0", Provider: "twitch", Channel: "global"},
						},
						provider: "twitch",
					},
					"7tv": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "OMEGALUL", URL: "https://7tv.app/1", Provider: "7tv", Channel: "somechannel"},
						},
						provider: "7tv",
					},
				}
			},
			setupCache:      func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode:  http.StatusOK,
			wantEmoteCount:  5, // 2 Twitch global + 2 regular Twitch (from mock) + 1 7TV = 5 total
			hasTwitchGlobal: true,
		},
		{
			name:          "Kick channel with linked Twitch includes Twitch global + provider emotes",
			channel:       "kickstreamer",
			platform:      "kick",
			twitchChannel: "linkedtwitch",
			setupClients: func() map[string]EmoteClient {
				return map[string]EmoteClient{
					"twitch": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "Kappa", URL: "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/2.0", Provider: "twitch", Channel: "global"},
						},
						provider: "twitch",
					},
					"bttv": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "xqcL", URL: "https://bttv.net/1", Provider: "bttv", Channel: "kickstreamer"},
						},
						provider: "bttv",
					},
				}
			},
			setupCache:      func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode:  http.StatusOK,
			wantEmoteCount:  3, // 1 Twitch global + 1 regular Twitch (via linked channel) + 1 BTTV = 3 total
			hasTwitchGlobal: true,
		},
		{
			// ADR-0033 follow-up, revised: with no linked twitch_channel, Twitch-keyed
			// providers can't resolve a non-Twitch (YouTube) channel id — but their
			// GLOBAL sets still apply to every channel, so BTTV/FFZ are fetched for
			// "global" instead of skipped. Only the Twitch channel lookup is skipped
			// (its globals arrive via the dedicated twitch-global fetch below).
			name:     "Non-Twitch channel without linked Twitch fetches provider globals",
			channel:  "someYtChannel",
			platform: "youtube",
			setupClients: func() map[string]EmoteClient {
				return map[string]EmoteClient{
					"twitch": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "Kappa", URL: "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/2.0", Provider: "twitch", Channel: "global"},
							{Code: "PogChamp", URL: "https://static-cdn.jtvnw.net/emoticons/v2/305954156/default/dark/2.0", Provider: "twitch", Channel: "global"},
						},
						provider: "twitch",
					},
					"bttv": &mockEmoteClient{
						emotes:   []models.Emote{{Code: "xqcL", URL: "https://bttv.net/1", Provider: "bttv", Channel: "someYtChannel"}},
						provider: "bttv",
					},
					"ffz": &mockEmoteClient{
						emotes:   []models.Emote{{Code: "ZULUL", URL: "https://ffz.net/1", Provider: "ffz", Channel: "someYtChannel"}},
						provider: "ffz",
					},
				}
			},
			setupCache:       func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode:   http.StatusOK,
			wantEmoteCount:   4, // 2 Twitch global + BTTV global + FFZ global. Also pins the twitch channel-lookup skip: the twitch mock returns 2 emotes for any call, so wantEmoteCount: 4 fails if the channel fetch ran (it would add 2 duplicates).
			hasTwitchGlobal:  true,
			wantGlobalLookup: true,
		},
		{
			name:     "Twitch channel does NOT duplicate global emotes",
			channel:  "twitchstreamer",
			platform: "twitch",
			setupClients: func() map[string]EmoteClient {
				return map[string]EmoteClient{
					"twitch": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "Kappa", URL: "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/2.0", Provider: "twitch", Channel: "global"},
						},
						provider: "twitch",
					},
					"7tv": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "OMEGALUL", URL: "https://7tv.app/1", Provider: "7tv", Channel: "twitchstreamer"},
						},
						provider: "7tv",
					},
				}
			},
			setupCache:      func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode:  http.StatusOK,
			wantEmoteCount:  2, // 1 Twitch + 1 7TV (no duplicate fetch of global)
			hasTwitchGlobal: false,
		},
		{
			name:     "No platform specified - no Twitch global added",
			channel:  "somechannel",
			platform: "",
			setupClients: func() map[string]EmoteClient {
				return map[string]EmoteClient{
					"twitch": &mockEmoteClient{
						emotes: []models.Emote{
							{Code: "Kappa", URL: "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/2.0", Provider: "twitch", Channel: "somechannel"},
						},
						provider: "twitch",
					},
				}
			},
			setupCache:      func() EmoteCache { return newMockEmoteCache() },
			wantStatusCode:  http.StatusOK,
			wantEmoteCount:  1, // Just regular Twitch emotes
			hasTwitchGlobal: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger := zaptest.NewLogger(t)
			clients := tt.setupClients()
			handler := NewEmoteHandler(clients, tt.setupCache(), logger, nil)

			router := gin.New()
			router.GET("/emotes/channel/:channel", handler.GetChannelEmotes)

			url := "/emotes/channel/" + tt.channel
			if tt.platform != "" {
				url += "?platform=" + tt.platform
			}
			if tt.twitchChannel != "" {
				sep := "?"
				if tt.platform != "" {
					sep = "&"
				}
				url += sep + "twitch_channel=" + tt.twitchChannel
			}
			req, _ := http.NewRequest("GET", url, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, tt.wantStatusCode, w.Code)

			var resp models.EmoteResponse
			err := json.Unmarshal(w.Body.Bytes(), &resp)
			require.NoError(t, err)
			assert.Equal(t, tt.channel, resp.Channel)
			assert.Len(t, resp.Emotes, tt.wantEmoteCount)

			if tt.hasTwitchGlobal {
				// Verify at least one Twitch emote with channel="global" is present
				hasTwitchGlobal := false
				for _, emote := range resp.Emotes {
					if emote.Provider == "twitch" && emote.Channel == "global" {
						hasTwitchGlobal = true
						break
					}
				}
				assert.True(t, hasTwitchGlobal, "Expected Twitch global emotes to be present")
			}

			if tt.wantGlobalLookup {
				// BTTV/FFZ must be fetched for "global", not for the platform id
				// that those Twitch-keyed providers can't resolve.
				for _, provider := range []string{"bttv", "ffz"} {
					mock, ok := clients[provider].(*mockEmoteClient)
					require.True(t, ok, "expected a mockEmoteClient for %s", provider)
					assert.Equal(t, "global", mock.lastChannel.Load(),
						"%s must be fetched as 'global' for non-Twitch platforms without linked Twitch", provider)
				}
			}
		})
	}
}

// mockCombinedClient is a 7TV-like client: the channel set (FetchEmotes), a
// chatter's own set (FetchUserEmotes) and the all-in-one combined fetch.
type mockCombinedClient struct {
	mockEmoteClient
	userEmotes    []models.Emote
	userErr       error
	userCalls     atomic.Int64
	combinedCalls atomic.Int64
}

func (m *mockCombinedClient) FetchCombinedEmotes(ctx context.Context, channel, platform, userID, twitchChannel, seventvSetID string) ([]models.Emote, error) {
	m.combinedCalls.Add(1)
	return append(append([]models.Emote{}, m.emotes...), m.userEmotes...), m.err
}

func (m *mockCombinedClient) FetchUserEmotes(ctx context.Context, platform, userID string) ([]models.Emote, error) {
	m.userCalls.Add(1)
	return m.userEmotes, m.userErr
}

// A chatter's request must reuse the channel's cached 7TV set and look up only
// the chatter's own set. Fetching the whole combined set from 7TV for every new
// chatter chained four or five sequential 7TV calls (~1s each) into the first
// message of each chatter (emote-service p99 2.4s, 2026-12-06).
func TestEmoteHandler_UserRequestReusesCachedChannelSet(t *testing.T) {
	gin.SetMode(gin.TestMode)

	seventv := &mockCombinedClient{
		mockEmoteClient: mockEmoteClient{
			provider: "7tv",
			emotes: []models.Emote{
				{Code: "OMEGALUL", URL: "https://7tv.app/channel/1", Provider: "7tv"},
				{Code: "Shared", URL: "https://7tv.app/channel/shared", Provider: "7tv"},
			},
		},
		userEmotes: []models.Emote{
			{Code: "MyOwn", URL: "https://7tv.app/user/1", Provider: "7tv"},
			{Code: "Shared", URL: "https://7tv.app/user/shared", Provider: "7tv"},
		},
	}
	handler := NewEmoteHandler(map[string]EmoteClient{"7tv": seventv}, newMockEmoteCache(), zaptest.NewLogger(t), nil)
	router := gin.New()
	handler.RegisterRoutes(router)

	get := func(userID string) map[string]string {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/emotes/channel/xqc?platform=twitch&user_id="+userID, nil))
		require.Equal(t, http.StatusOK, w.Code)
		var resp models.EmoteResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		byCode := map[string]string{}
		for _, e := range resp.Emotes {
			_, dup := byCode[e.Code]
			require.False(t, dup, "code %s returned twice", e.Code)
			byCode[e.Code] = e.URL
		}
		return byCode
	}

	for _, user := range []string{"u1", "u2", "u3"} {
		emotes := get(user)
		assert.Equal(t, "https://7tv.app/channel/1", emotes["OMEGALUL"])
		assert.Equal(t, "https://7tv.app/user/1", emotes["MyOwn"])
		assert.Equal(t, "https://7tv.app/user/shared", emotes["Shared"], "the chatter's own emote wins a code collision")
	}
	// A repeat chatter is served from cache too.
	get("u1")

	assert.Equal(t, int64(1), seventv.fetchCalls.Load(), "channel set fetched once, then served from cache")
	assert.Equal(t, int64(3), seventv.userCalls.Load(), "one user lookup per distinct chatter")
	assert.Zero(t, seventv.combinedCalls.Load(), "no combined fetch for a plain chatter request")
}

// A failed user lookup still answers with the channel set, as the combined
// fetch did, and is not cached so the next message retries it.
func TestEmoteHandler_UserLookupFailureServesChannelSet(t *testing.T) {
	gin.SetMode(gin.TestMode)

	seventv := &mockCombinedClient{
		mockEmoteClient: mockEmoteClient{
			provider: "7tv",
			emotes:   []models.Emote{{Code: "OMEGALUL", URL: "https://7tv.app/channel/1", Provider: "7tv"}},
		},
		userErr: errors.New("7tv: status code 500"),
	}
	handler := NewEmoteHandler(map[string]EmoteClient{"7tv": seventv}, newMockEmoteCache(), zaptest.NewLogger(t), nil)
	router := gin.New()
	handler.RegisterRoutes(router)

	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/emotes/channel/xqc?platform=twitch&user_id=u1", nil))
		require.Equal(t, http.StatusOK, w.Code)
		var resp models.EmoteResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Len(t, resp.Emotes, 1)
		assert.Equal(t, "OMEGALUL", resp.Emotes[0].Code)
	}
	assert.Equal(t, int64(2), seventv.userCalls.Load(), "a failed lookup is retried, not cached")
}
