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

package enricher

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/caesar/all-chat/services/message-processor/cache"
	"go.uber.org/zap"
)

// gatedEmoteClient holds every user-aware lookup until gate is closed, the way
// a 7TV user lookup holds the request for 0.2-1s in production.
type gatedEmoteClient struct {
	*userAwareEmoteClient
	gate chan struct{}

	mu          sync.Mutex
	inFlight    int
	maxInFlight int
}

func (c *gatedEmoteClient) GetEmotesForChannelWithUser(ctx context.Context, channel, platform, userID, twitchChannel, seventvSetID string) ([]EmoteServiceEmote, error) {
	if userID != "" {
		c.mu.Lock()
		c.inFlight++
		c.maxInFlight = max(c.maxInFlight, c.inFlight)
		c.mu.Unlock()
		defer func() {
			c.mu.Lock()
			c.inFlight--
			c.mu.Unlock()
		}()
		select {
		case <-c.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.userAwareEmoteClient.GetEmotesForChannelWithUser(ctx, channel, platform, userID, twitchChannel, seventvSetID)
}

func (c *gatedEmoteClient) peakInFlight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.maxInFlight
}

// TestNewChatterIsServedTheChannelSetWithoutWaiting pins that a chatter whose
// own set is not cached yet is not held up by the lookup for it once the
// channel's set is cached. Blocking on it put a 7TV round trip (0.2-1s, up to
// 3s before emote-service cached the channel half) on the first message of
// every chatter, ~6% of all messages (2026-12-06).
func TestNewChatterIsServedTheChannelSetWithoutWaiting(t *testing.T) {
	store := newTwoKeyCacheStore()
	store.channel = []cache.CachedEmote{{Code: "KEKW", Provider: "7tv", URL: "https://example/channel"}}
	client := &gatedEmoteClient{
		userAwareEmoteClient: &userAwareEmoteClient{
			channel:  []EmoteServiceEmote{{Code: "KEKW", Provider: "7tv", URL: "https://example/channel"}},
			personal: map[string][]EmoteServiceEmote{"u1": {{Code: "MyOwn", Provider: "7tv", URL: "https://example/own"}}},
		},
		gate: make(chan struct{}),
	}
	e := NewEnricher(client, store, zap.NewNop())

	done := make(chan []cache.CachedEmote, 1)
	go func() {
		got, _ := e.fetchEmotes(context.Background(), "123", "twitch", "u1", "", "", false)
		done <- got
	}()
	select {
	case got := <-done:
		if len(got) != 1 || got[0].Code != "KEKW" {
			t.Fatalf("first message: want the channel set, got %#v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("first message waited on the chatter's own lookup")
	}

	close(client.gate)
	if !waitFor(func() bool { return len(store.perUserKeys()["u1"]) == 1 }) {
		t.Fatalf("chatter's own set was not cached in the background: %#v", store.perUserKeys())
	}

	got, err := e.fetchEmotes(context.Background(), "123", "twitch", "u1", "", "", false)
	if err != nil {
		t.Fatalf("fetchEmotes: %v", err)
	}
	codes := map[string]bool{}
	for _, emote := range got {
		codes[emote.Code] = true
	}
	if !codes["KEKW"] || !codes["MyOwn"] {
		t.Fatalf("second message: want channel + own set, got %#v", got)
	}
}

// TestBackgroundLookupsAreBounded pins that a burst of new chatters (a raid)
// cannot fan out an unbounded number of lookups into emote-service and 7TV.
// The synchronous path was bounded by the consumer's concurrency; the
// background one must be bounded on its own.
func TestBackgroundLookupsAreBounded(t *testing.T) {
	store := newTwoKeyCacheStore()
	store.channel = []cache.CachedEmote{{Code: "KEKW", Provider: "7tv", URL: "https://example/channel"}}
	client := &gatedEmoteClient{
		userAwareEmoteClient: &userAwareEmoteClient{channel: []EmoteServiceEmote{{Code: "KEKW", Provider: "7tv"}}},
		gate:                 make(chan struct{}),
	}
	e := NewEnricher(client, store, zap.NewNop())

	for i := 0; i < 3*maxBackgroundFetches; i++ {
		if _, err := e.fetchEmotes(context.Background(), "123", "twitch", fmt.Sprintf("raider%d", i), "", "", false); err != nil {
			t.Fatalf("fetchEmotes: %v", err)
		}
	}
	waitFor(func() bool { return client.peakInFlight() >= maxBackgroundFetches })
	time.Sleep(20 * time.Millisecond) // let any unbounded extra goroutine show up
	if peak := client.peakInFlight(); peak != maxBackgroundFetches {
		t.Fatalf("want at most %d background lookups in flight, saw %d", maxBackgroundFetches, peak)
	}
	close(client.gate)
}
