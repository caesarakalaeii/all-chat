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

package eventsub

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caesar/all-chat/services/twitch-eventsub-listener/channels"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestSubscribeToStreamOffline verifies that SubscribeToStreamOffline can
// be called on the SubscriptionManager (EXPIRY-02).
// Wave 0: RED stub — method does not exist yet.
func TestSubscribeToStreamOffline(t *testing.T) {
	// RED: SubscribeToStreamOffline method does not exist yet.
	log, _ := zap.NewDevelopment()
	sm := NewSubscriptionManager("client-id", "client-secret", "webhook-secret", "https://example.com/callback", log)
	require.NotNil(t, sm)

	// This will fail to compile until Wave 2 adds the method.
	_, err := sm.SubscribeToStreamOffline(context.Background(), "broadcaster-123")
	// We expect an error (no real Twitch API in test), but the call must exist.
	_ = err
}

// TestSubscribeToChatDeletionEvents verifies the chat-moderation subscription methods exist and are
// callable. Each shares channel.chat.message's own-channel condition + user:read:chat scope, so the
// listener can honor deletions (single message, user timeout/ban, full clear) on EventSub-owned
// channels. No real Twitch API in tests, so getAccessToken errors out before the POST — we only
// assert the methods exist and surface that error rather than panicking.
func TestSubscribeToChatDeletionEvents(t *testing.T) {
	log, _ := zap.NewDevelopment()
	sm := NewSubscriptionManager("client-id", "client-secret", "webhook-secret", "https://example.com/callback", log)
	require.NotNil(t, sm)

	ctx := context.Background()
	if _, err := sm.SubscribeToChatMessageDelete(ctx, "broadcaster-123"); err == nil {
		t.Error("expected an error without a real Twitch token endpoint")
	}
	if _, err := sm.SubscribeToChatClearUserMessages(ctx, "broadcaster-123"); err == nil {
		t.Error("expected an error without a real Twitch token endpoint")
	}
	if _, err := sm.SubscribeToChatClear(ctx, "broadcaster-123"); err == nil {
		t.Error("expected an error without a real Twitch token endpoint")
	}
}

// Test409RepopulatesCacheAndAllowsUnsubscribe verifies the M5 fix: when Twitch returns HTTP 409
// ("subscription already exists") for a POST, the manager reconciles the existing subscription id
// via a GET and repopulates the in-memory cache, so a subsequent UnsubscribeType actually issues
// the DELETE (rather than becoming a silent no-op that leaks the live subscription).
func Test409RepopulatesCacheAndAllowsUnsubscribe(t *testing.T) {
	log, _ := zap.NewDevelopment()

	var mu sync.Mutex
	var deletedIDs []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/oauth2/token"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token":"app-token","expires_in":3600,"token_type":"bearer"}`))
		case strings.Contains(r.URL.Path, "/eventsub/subscriptions"):
			switch r.Method {
			case http.MethodPost:
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"Conflict","status":409,"message":"subscription already exists"}`))
			case http.MethodGet:
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"data":[{"id":"sub-existing-123","status":"enabled","type":"channel.poll.begin"}],"total":1}`))
			case http.MethodDelete:
				mu.Lock()
				deletedIDs = append(deletedIDs, r.URL.Query().Get("id"))
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	sm := NewSubscriptionManager("client-id", "client-secret", "webhook-secret", "https://example.com/callback", log)
	sm.apiURL = server.URL + "/helix/eventsub/subscriptions"
	sm.tokenURL = server.URL + "/oauth2/token"

	ctx := context.Background()

	id, err := sm.Subscribe(ctx, "channel.poll.begin", "b-1", "1")
	require.NoError(t, err)
	require.Equal(t, "sub-existing-123", id)

	sm.mu.RLock()
	cached := sm.subscriptions["b-1:channel.poll.begin"]
	sm.mu.RUnlock()
	require.Equal(t, "sub-existing-123", cached, "409 must repopulate the cache with the existing subscription id")

	err = sm.UnsubscribeType(ctx, "b-1", "channel.poll.begin")
	require.NoError(t, err)

	mu.Lock()
	gotDeletes := append([]string(nil), deletedIDs...)
	mu.Unlock()
	require.Contains(t, gotDeletes, "sub-existing-123", "UnsubscribeType must issue a DELETE for the reconciled subscription id")

	sm.mu.RLock()
	_, stillCached := sm.subscriptions["b-1:channel.poll.begin"]
	sm.mu.RUnlock()
	require.False(t, stillCached, "cache entry must be removed after UnsubscribeType")
}

// Test409GetExistingFails verifies that if the reconciliation GET fails after a 409, Subscribe
// surfaces an error and does NOT populate the cache (so a later teardown won't falsely believe it
// owns a subscription id).
func Test409GetExistingFails(t *testing.T) {
	log, _ := zap.NewDevelopment()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/oauth2/token"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token":"app-token","expires_in":3600,"token_type":"bearer"}`))
		case strings.Contains(r.URL.Path, "/eventsub/subscriptions"):
			switch r.Method {
			case http.MethodPost:
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"Conflict","status":409,"message":"subscription already exists"}`))
			case http.MethodGet:
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(``))
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	sm := NewSubscriptionManager("client-id", "client-secret", "webhook-secret", "https://example.com/callback", log)
	sm.apiURL = server.URL + "/helix/eventsub/subscriptions"
	sm.tokenURL = server.URL + "/oauth2/token"

	ctx := context.Background()

	_, err := sm.Subscribe(ctx, "channel.poll.begin", "b-1", "1")
	require.Error(t, err)

	sm.mu.RLock()
	_, cached := sm.subscriptions["b-1:channel.poll.begin"]
	sm.mu.RUnlock()
	require.False(t, cached, "cache must not be populated when reconciliation GET fails")
}

// ForgetSubscription drops a revoked subscription's cached id WITHOUT calling Twitch. This is what
// makes a revocation recoverable: subscribeChatScoped/Subscribe return early on a cache hit, so a
// stale entry turns every future re-subscribe into a silent no-op and the subscription can never
// come back while the pod lives (ADR-0046).
func TestForgetSubscription(t *testing.T) {
	log := zap.NewNop()

	var deleteCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleteCalls++
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	sm := NewSubscriptionManager("client-id", "client-secret", "webhook-secret", "https://example.com/callback", log)
	sm.apiURL = server.URL + "/helix/eventsub/subscriptions"
	sm.tokenURL = server.URL + "/oauth2/token"

	sm.mu.Lock()
	sm.subscriptions["b-1:channel.chat.notification"] = "sub-abc"
	sm.mu.Unlock()

	require.True(t, sm.HasSubscription("b-1", "channel.chat.notification"))

	require.True(t, sm.ForgetSubscription("b-1", "channel.chat.notification"),
		"forgetting a cached subscription must report that an entry was removed")
	require.False(t, sm.HasSubscription("b-1", "channel.chat.notification"),
		"the cache entry must be gone so the repair pass can recreate the subscription")
	require.Equal(t, 0, deleteCalls,
		"a revoked subscription no longer exists on Twitch — ForgetSubscription must not issue a DELETE")

	// Idempotent, and never invents entries for unknown keys.
	require.False(t, sm.ForgetSubscription("b-1", "channel.chat.notification"))
	require.False(t, sm.ForgetSubscription("", "channel.chat.notification"))
	require.False(t, sm.ForgetSubscription("b-1", ""))
	require.False(t, sm.HasSubscription("b-1", ""))
	require.False(t, sm.HasSubscription("", ""))
}

// HasSubscription must be scoped per (broadcaster, type) so repairing one channel's notice feed
// never masks another channel's missing one.
func TestHasSubscriptionIsScopedPerBroadcasterAndType(t *testing.T) {
	sm := NewSubscriptionManager("client-id", "client-secret", "webhook-secret", "https://example.com/callback", zap.NewNop())

	sm.mu.Lock()
	sm.subscriptions["b-1:channel.chat.message"] = "sub-1"
	sm.mu.Unlock()

	require.True(t, sm.HasSubscription("b-1", "channel.chat.message"))
	require.False(t, sm.HasSubscription("b-1", "channel.chat.notification"), "different type")
	require.False(t, sm.HasSubscription("b-2", "channel.chat.message"), "different broadcaster")
}

// Twitch can invalidate the app access token long before its expires_in. The cached token must be
// discarded on the first 401 so the next call fetches a new one; before this, every create and
// delete kept sending the dead token until the pod restarted (2026-11-03 outage).
func TestAppToken401EvictsCachedTokenAndRecovers(t *testing.T) {
	var mu sync.Mutex
	tokenRequests := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/oauth2/token") {
			mu.Lock()
			tokenRequests++
			n := tokenRequests
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token":"token-` + strconv.Itoa(n) + `","expires_in":5000000,"token_type":"bearer"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer token-2" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"Unauthorized","status":401,"message":"Invalid OAuth token"}`))
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"data":[{"id":"sub-1","status":"webhook_callback_verification_pending","type":"stream.online"}],"total":1}`))
	}))
	defer server.Close()

	sm := NewSubscriptionManager("client-id", "client-secret", "webhook-secret", "https://example.com/callback", zap.NewNop())
	sm.apiURL = server.URL + "/helix/eventsub/subscriptions"
	sm.tokenURL = server.URL + "/oauth2/token"
	ctx := context.Background()

	_, err := sm.SubscribeToStreamOnline(ctx, "b-1")
	require.ErrorContains(t, err, "401", "the rejected token surfaces as a failure")

	id, err := sm.SubscribeToStreamOnline(ctx, "b-1")
	require.NoError(t, err, "the next call must fetch a new token instead of reusing the rejected one")
	require.Equal(t, "sub-1", id)

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 2, tokenRequests)
}

// A 401 that answered an older token must not evict a token another call has already replaced:
// that would throw away a working token and cost an extra client-credentials round trip.
func TestEvictAppTokenIgnoresStaleToken(t *testing.T) {
	sm := NewSubscriptionManager("client-id", "client-secret", "webhook-secret", "https://example.com/callback", zap.NewNop())
	sm.accessToken = "current"
	sm.tokenExpiry = time.Now().Add(time.Hour)

	sm.evictAppToken("older")
	require.Equal(t, "current", sm.accessToken)

	sm.evictAppToken("current")
	require.Empty(t, sm.accessToken)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The channel manager caches a verdict on one login for an hour and treats every other failure
// as a condition of Helix or of the app token that pauses all resolves, so the two must be told
// apart here. A verdict on the login is an empty 200, a 400 or a 404: Get Users documents 400 for
// malformed input and nothing per login beyond that. A 403 (Client-Id and token mismatch), a
// rejected token, a timeout, a rate limit, a 5xx or a failed connection says nothing about the
// login; counted as a verdict, a global 403 would pin every channel for an hour.
func TestGetUserIDByLogin_TellsLoginVerdictsFromOutages(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int // 0: the request never gets an answer
		body         string
		loginVerdict bool
	}{
		{"no such user", http.StatusOK, `{"data":[]}`, true},
		{"request rejected", http.StatusBadRequest, `{"status":400,"message":"Invalid login names, emails or IDs in request"}`, true},
		{"not found", http.StatusNotFound, ``, true},
		{"app token rejected", http.StatusUnauthorized, `{"status":401,"message":"Invalid OAuth token"}`, false},
		{"request timeout", http.StatusRequestTimeout, ``, false},
		{"rate limited", http.StatusTooManyRequests, ``, false},
		{"forbidden", http.StatusForbidden, `{"status":403,"message":"Client ID and OAuth token do not match"}`, false},
		{"helix unavailable", http.StatusServiceUnavailable, ``, false},
		{"no connection", 0, ``, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sm := NewSubscriptionManager("client-id", "client-secret", "webhook-secret", "https://example.com/callback", zap.NewNop())
			sm.accessToken = "app-token"
			sm.tokenExpiry = time.Now().Add(time.Hour)
			sm.httpClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				if tc.status == 0 {
					return nil, errors.New("dial tcp: connection refused")
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}

			_, err := sm.GetUserIDByLogin(context.Background(), "somelogin")
			require.Error(t, err)
			require.Equal(t, tc.loginVerdict, errors.Is(err, channels.ErrUserNotFound), "err = %v", err)
		})
	}
}

// A stored login Twitch could never have issued (a pasted newline, a URL with its own query)
// must still reach Helix as that login, so Helix rejects it and the rejection stays with that
// one channel. Spliced into the URL unescaped, a control character fails before any request is
// sent, which looks like an outage and would pause every other login, every window, for good.
func TestGetUserIDByLogin_SendsAnyLoginAsOneQueryValue(t *testing.T) {
	const login = "bad\nlogin&id=1"
	var sent string
	sm := NewSubscriptionManager("client-id", "client-secret", "webhook-secret", "https://example.com/callback", zap.NewNop())
	sm.accessToken = "app-token"
	sm.tokenExpiry = time.Now().Add(time.Hour)
	sm.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sent = r.URL.Query().Get("login")
		require.Empty(t, r.URL.Query().Get("id"), "the login must not be able to add a parameter")
		return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(``))}, nil
	})}

	_, err := sm.GetUserIDByLogin(context.Background(), login)
	require.Equal(t, login, sent, "err = %v", err)
	require.ErrorIs(t, err, channels.ErrUserNotFound)
}
