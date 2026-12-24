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

package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/caesar/all-chat/services/message-processor/registry"
	"github.com/caesar/all-chat/services/twitch-eventsub-listener/publisher"
	"github.com/caesar/all-chat/services/twitch-eventsub-listener/status"
	"github.com/caesar/all-chat/shared/twitchchat"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// newStatusTestHandler builds a Handler wired to an in-memory Redis with a REAL status publisher
// (so the platform:status pub/sub writes are observable). db/metrics are nil — the chat-message
// path does not touch them. The claim store is wired so refreshChatClaim stays on its normal path.
func newStatusTestHandler(t *testing.T) (*miniredis.Miniredis, *redis.Client, *Handler) {
	t.Helper()
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("miniredis: %v", err)
	}
	t.Cleanup(mr.Close)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rc.Close() })

	pub := publisher.NewStreamPublisher(rc, zap.NewNop())
	t.Cleanup(pub.Stop)
	statusPub := status.NewPublisher(rc, zap.NewNop())
	reg := registry.NewRedisRegistry(rc, time.Hour)
	h := NewHandler("secret", rc, nil, pub, nil, statusPub, twitchchat.NewClaimStore(rc), reg, zap.NewNop())
	return mr, rc, h
}

// subscribePlatformStatus subscribes to the platform:status Redis channel and returns the message
// channel. The subscription is confirmed (Receive) before returning so callers can publish
// immediately without racing the subscription registration.
func subscribePlatformStatus(t *testing.T, rc *redis.Client) <-chan *redis.Message {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	pubsub := rc.Subscribe(ctx, status.PlatformStatusChannel)
	t.Cleanup(func() { _ = pubsub.Close() })
	if _, err := pubsub.Receive(ctx); err != nil {
		t.Fatalf("subscribe to %s: %v", status.PlatformStatusChannel, err)
	}
	return pubsub.Channel()
}

// A delivered chat message is the definitive proof that the channel.chat.message subscription is
// live, so the handler must republish platform:status "connected" (keyed by the lowercased login
// that overlay_chat_sources uses). This is what keeps the overlay indicator green across
// api-gateway / listener restarts — the challenge-time publish only fires once, when the
// subscription is first created.
func TestHandleChatMessage_PublishesConnectedStatus(t *testing.T) {
	_, rc, h := newStatusTestHandler(t)
	ch := subscribePlatformStatus(t, rc)

	if err := h.handleChatMessage(context.Background(), chatEventJSON(t, "CaesarLP", "67241623", "m1")); err != nil {
		t.Fatalf("handleChatMessage: %v", err)
	}

	select {
	case m := <-ch:
		var s status.Message
		if err := json.Unmarshal([]byte(m.Payload), &s); err != nil {
			t.Fatalf("unmarshal status payload: %v (payload=%q)", err, m.Payload)
		}
		if s.Platform != "twitch" || s.ChannelID != "caesarlp" || s.Status != "connected" {
			t.Fatalf("status = %+v, want platform=twitch channel_id=caesarlp status=connected", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected a platform:status connected publish on chat message, timed out")
	}
}

// The connected heartbeat is throttled per channel: a second message within the heartbeat interval
// must NOT trigger a second publish, but once the interval elapses the next message republishes
// (so a freshly-restarted api-gateway rehydrates its indicator state).
func TestHandleChatMessage_ConnectedStatusThrottled(t *testing.T) {
	_, rc, h := newStatusTestHandler(t)
	ch := subscribePlatformStatus(t, rc)
	ctx := context.Background()

	// First message publishes connected.
	if err := h.handleChatMessage(ctx, chatEventJSON(t, "chanA", "1", "a1")); err != nil {
		t.Fatalf("handleChatMessage: %v", err)
	}
	// Second message within the heartbeat interval is throttled — no second publish.
	if err := h.handleChatMessage(ctx, chatEventJSON(t, "chanA", "1", "a2")); err != nil {
		t.Fatalf("handleChatMessage: %v", err)
	}

	// Expect exactly the first publish.
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("expected first connected publish, timed out")
	}
	// No second publish should arrive.
	select {
	case m := <-ch:
		t.Fatalf("expected throttling, but received a second publish: %s", m.Payload)
	case <-time.After(300 * time.Millisecond):
		// good — throttled
	}

	// Expire the throttle and assert the next message republishes connected.
	h.statusMu.Lock()
	h.statusPublishedAt["chana"] = time.Now().Add(-2 * statusHeartbeatInterval)
	h.statusMu.Unlock()

	if err := h.handleChatMessage(ctx, chatEventJSON(t, "chanA", "1", "a3")); err != nil {
		t.Fatalf("handleChatMessage: %v", err)
	}
	select {
	case m := <-ch:
		var s status.Message
		if err := json.Unmarshal([]byte(m.Payload), &s); err != nil {
			t.Fatalf("unmarshal status payload: %v", err)
		}
		if s.ChannelID != "chana" || s.Status != "connected" {
			t.Fatalf("status = %+v, want channel_id=chana status=connected", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected a republish after throttle expiry, timed out")
	}
}

// newLinkedAccountHandler returns a status-test handler on a real Postgres holding two accounts: a
// Twitch-login one (broadcaster 777) and a Kick-login one that linked the Twitch channel
// "LinkedChan" (broadcaster 4242, ADR-0016). The Kick account's users row carries the Twitch id
// as well, as linking records it, and its username is the Kick name, not a Twitch login. Its
// older "RenamedAway" row is the login the channel had before a rename.
func newLinkedAccountHandler(t *testing.T) (*miniredis.Miniredis, *redis.Client, *Handler) {
	t.Helper()
	mr, rc, h := newStatusTestHandler(t)
	h.db = startStreamOnlineTestDB(t)
	if _, err := h.db.Exec(context.Background(), `
		CREATE TABLE users (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			twitch_id VARCHAR(50) UNIQUE,
			username VARCHAR(50) NOT NULL,
			auth_provider VARCHAR(20) NOT NULL,
			created_at TIMESTAMP DEFAULT NOW());
		CREATE TABLE twitch_oauth_tokens (
			user_id UUID NOT NULL REFERENCES users(id),
			twitch_user_id VARCHAR(50) NOT NULL,
			twitch_login VARCHAR(100) NOT NULL,
			created_at TIMESTAMP NOT NULL DEFAULT NOW());
		INSERT INTO users (twitch_id, username, auth_provider) VALUES
			('777', 'TwitchLogin', 'twitch'),
			('4242', 'kick_name', 'kick');
		INSERT INTO twitch_oauth_tokens (user_id, twitch_user_id, twitch_login, created_at)
			SELECT id, '4242', l.login, l.created_at
			FROM users, (VALUES ('RenamedAway', NOW() - INTERVAL '1 year'), ('LinkedChan', NOW())) AS l(login, created_at)
			WHERE username = 'kick_name'`); err != nil {
		t.Fatalf("seed accounts: %v", err)
	}
	return mr, rc, h
}

// postWebhook delivers body the way Twitch does, signed with the webhook secret and typed by
// header, so the request also passes signature verification and message-type routing.
func postWebhook(t *testing.T, h *Handler, messageType string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	const messageID = "msg-1"
	timestamp := time.Now().UTC().Format(time.RFC3339Nano)
	mac := hmac.New(sha256.New, h.secret)
	mac.Write([]byte(messageID + timestamp + string(body)))

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/webhooks/eventsub", bytes.NewReader(body))
	c.Request.Header.Set("Twitch-Eventsub-Message-Id", messageID)
	c.Request.Header.Set("Twitch-Eventsub-Message-Timestamp", timestamp)
	c.Request.Header.Set("Twitch-Eventsub-Message-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	c.Request.Header.Set("Twitch-Eventsub-Message-Type", messageType)
	h.HandleEventSubWebhook(c)
	return w
}

// wantChatStatus fails unless the next platform:status publish is state for channelID, the exact
// (lowercased) overlay_chat_sources.channel_id api-gateway matches a status against.
func wantChatStatus(t *testing.T, ch <-chan *redis.Message, channelID, state string) {
	t.Helper()
	select {
	case m := <-ch:
		var s status.Message
		if err := json.Unmarshal([]byte(m.Payload), &s); err != nil {
			t.Fatalf("unmarshal status payload: %v (payload=%q)", err, m.Payload)
		}
		if s.Platform != "twitch" || s.ChannelID != channelID || s.Status != state {
			t.Fatalf("status = %+v, want platform=twitch channel_id=%s status=%s", s, channelID, state)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("no platform:status %q published for %s", state, channelID)
	}
}

// Twitch verifying channel.chat.message is the only "connected" a channel gets before its first
// chat message, so a quiet channel whose verification publishes nothing looks broken in the
// monitor. The broadcaster id has to resolve for an account that logged in with another platform
// and linked Twitch, not only for a Twitch login (issue #1162).
func TestHandleChallenge_PublishesConnectedForLinkedAccount(t *testing.T) {
	_, rc, h := newLinkedAccountHandler(t)
	ch := subscribePlatformStatus(t, rc)

	for _, tc := range []struct{ name, broadcasterID, channelID string }{
		{"twitch-login account", "777", "twitchlogin"},
		{"linked account", "4242", "linkedchan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]interface{}{
				"challenge": "pong",
				"subscription": map[string]interface{}{
					"id":        "sub-1",
					"type":      "channel.chat.message",
					"status":    "webhook_callback_verification_pending",
					"version":   "1",
					"condition": map[string]interface{}{"broadcaster_user_id": tc.broadcasterID, "user_id": tc.broadcasterID},
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			w := postWebhook(t, h, "webhook_callback_verification", body)
			if w.Code != http.StatusOK || w.Body.String() != "pong" {
				t.Fatalf("challenge response = %d %q, want 200 \"pong\"", w.Code, w.Body.String())
			}
			wantChatStatus(t, ch, tc.channelID, "connected")
		})
	}
}

// A revoked chat subscription stops delivering, so the indicator must clear and the ownership
// claim must go for a linked account too.
func TestHandleRevocation_PublishesOfflineForLinkedAccount(t *testing.T) {
	mr, rc, h := newLinkedAccountHandler(t)
	ch := subscribePlatformStatus(t, rc)
	if err := h.claims.Claim(context.Background(), "linkedchan", "4242"); err != nil {
		t.Fatal(err)
	}

	postWebhook(t, h, "revocation", revocationBody(t, "channel.chat.message", "4242"))

	wantChatStatus(t, ch, "linkedchan", "offline")
	if mr.Exists(twitchchat.ClaimKey("linkedchan")) {
		t.Fatal("chat-ownership claim still held after the linked account's chat subscription was revoked")
	}
}

// A nil status publisher must not panic and must not block message handling (the heartbeat is an
// optimisation layered on top of delivery).
func TestHandleChatMessage_NilStatusPublisherIsSafe(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("miniredis: %v", err)
	}
	t.Cleanup(mr.Close)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rc.Close() })
	pub := publisher.NewStreamPublisher(rc, zap.NewNop())
	t.Cleanup(pub.Stop)

	h := NewHandler("secret", rc, nil, pub, nil, nil /* no status publisher */, nil, nil, zap.NewNop())
	if err := h.handleChatMessage(context.Background(), chatEventJSON(t, "chan", "1", "m1")); err != nil {
		t.Fatalf("handleChatMessage with nil status publisher: %v", err)
	}
}
