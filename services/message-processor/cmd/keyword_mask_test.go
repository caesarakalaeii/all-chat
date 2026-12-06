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
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/caesar/all-chat/services/message-processor/models"
	"github.com/caesar/all-chat/services/message-processor/normalizer"
	"github.com/caesar/all-chat/services/message-processor/publisher"
	"github.com/caesar/all-chat/services/message-processor/router"
	"github.com/caesar/all-chat/shared/metrics"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// Masking sits at the one point every path converges, so an event that reuses
// Message.Text (watch streaks, resubs, Super Chats) is censored as well as plain chat.
func TestMaskBlockedKeywords(t *testing.T) {
	maskSpam := router.OverlayConfig{
		BannedWords:   []string{"spam"},
		KeywordAction: router.KeywordActionMask,
	}

	t.Run("masks the keyword in mask mode", func(t *testing.T) {
		unified := &models.UnifiedChatMessage{Message: models.MessageInfo{Text: "pure spam here"}}

		maskBlockedKeywords(unified, maskSpam)

		assert.Equal(t, "pure **** here", unified.Message.Text)
	})

	t.Run("leaves the text alone in hide mode", func(t *testing.T) {
		unified := &models.UnifiedChatMessage{Message: models.MessageInfo{Text: "pure spam here"}}

		maskBlockedKeywords(unified, router.OverlayConfig{
			BannedWords:   []string{"spam"},
			KeywordAction: router.KeywordActionHide,
		})

		assert.Equal(t, "pure spam here", unified.Message.Text)
	})

	t.Run("leaves an empty text alone", func(t *testing.T) {
		unified := &models.UnifiedChatMessage{Message: models.MessageInfo{Text: ""}}

		maskBlockedKeywords(unified, maskSpam)

		assert.Equal(t, "", unified.Message.Text)
	})

	// An emote whose range covers masked characters would render its image over the
	// stars and put the keyword back on screen as a picture.
	t.Run("drops an emote that overlaps the mask", func(t *testing.T) {
		unified := &models.UnifiedChatMessage{Message: models.MessageInfo{
			Text: "spam Kappa",
			Emotes: []models.Emote{
				{Code: "spam", Positions: [][]int{{0, 3}}},
				{Code: "Kappa", Positions: [][]int{{5, 9}}},
			},
		}}

		maskBlockedKeywords(unified, maskSpam)

		assert.Equal(t, "**** Kappa", unified.Message.Text)
		if assert.Len(t, unified.Message.Emotes, 1) {
			assert.Equal(t, "Kappa", unified.Message.Emotes[0].Code)
		}
	})

	// One emote can carry several ranges. Only the occurrences inside a mask are
	// lost; the emote survives for the ones that are still visible.
	t.Run("keeps the occurrences of an emote that fall outside the mask", func(t *testing.T) {
		unified := &models.UnifiedChatMessage{Message: models.MessageInfo{
			Text: "Kappa spamKappa",
			Emotes: []models.Emote{
				{Code: "Kappa", Positions: [][]int{{0, 4}, {10, 14}}},
			},
		}}

		maskBlockedKeywords(unified, router.OverlayConfig{
			BannedWords:   []string{"spamKappa"},
			KeywordAction: router.KeywordActionMask,
		})

		assert.Equal(t, "Kappa *********", unified.Message.Text)
		if assert.Len(t, unified.Message.Emotes, 1) {
			assert.Equal(t, [][]int{{0, 4}}, unified.Message.Emotes[0].Positions)
		}
	})

	t.Run("leaves emotes alone when nothing matched", func(t *testing.T) {
		unified := &models.UnifiedChatMessage{Message: models.MessageInfo{
			Text:   "clean Kappa",
			Emotes: []models.Emote{{Code: "Kappa", Positions: [][]int{{6, 10}}}},
		}}

		maskBlockedKeywords(unified, maskSpam)

		assert.Equal(t, "clean Kappa", unified.Message.Text)
		assert.Len(t, unified.Message.Emotes, 1)
	})
}

// promauto panics on a second registration, so every test here shares one.
var maskTestMetrics = metrics.NewProcessorMetrics()

// overlayWire returns the real publisher on an in-process Redis, and a function that
// yields the next frame published to any of the given overlays, decoded from the JSON
// the gateway would receive.
func overlayWire(t *testing.T, overlayIDs ...string) (*publisher.PubSubPublisher, func() *models.UnifiedChatMessage) {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = client.Close() })

	channels := make([]string, len(overlayIDs))
	for i, id := range overlayIDs {
		channels[i] = "overlay:" + id
	}
	ctx := context.Background()
	sub := client.Subscribe(ctx, channels...)
	t.Cleanup(func() { _ = sub.Close() })
	for range channels {
		_, err := sub.Receive(ctx)
		require.NoError(t, err)
	}
	frames := sub.Channel()

	next := func() *models.UnifiedChatMessage {
		t.Helper()
		select {
		case frame := <-frames:
			msg, err := models.FromJSON([]byte(frame.Payload))
			require.NoError(t, err)
			return msg
		case <-time.After(2 * time.Second):
			t.Fatal("nothing was published to the overlay channel")
			return nil
		}
	}
	return publisher.NewPubSubPublisher(client, zap.NewNop(), maskTestMetrics), next
}

// A redemption's text is repeated in event metadata, which is the listener's EventData
// map and therefore shared by every overlay the message fans out to. Each overlay has
// its own keyword list and action, so the copy has to be censored per overlay: stars
// written into the shared map would reach an overlay in hide mode, which then shows a
// message it was meant to drop.
func TestMaskBlockedKeywords_FanOutKeepsOverlaysApart(t *testing.T) {
	overlays := []struct {
		id   string
		cfg  router.OverlayConfig
		want string
	}{
		{"masks-spam", router.OverlayConfig{BannedWords: []string{"spam"}, KeywordAction: router.KeywordActionMask}, "**** and eggs"},
		{"hides-spam", router.OverlayConfig{BannedWords: []string{"spam"}, KeywordAction: router.KeywordActionHide}, "spam and eggs"},
		{"masks-eggs", router.OverlayConfig{BannedWords: []string{"eggs"}, KeywordAction: router.KeywordActionMask}, "spam and ****"},
	}
	pub, next := overlayWire(t, "masks-spam", "hides-spam", "masks-eggs")

	raw := &models.RawChatMessage{
		MessageID: "redemption-1",
		Platform:  "twitch",
		ChannelID: "streamer",
		UserID:    "42",
		Username:  "viewer",
		Text:      "spam and eggs",
		EventType: "channel_points",
		EventData: map[string]interface{}{
			"reward_title": "spam shoutout",
			"user_input":   "spam and eggs",
		},
	}

	twitch := normalizer.NewTwitchNormalizer()
	for _, overlay := range overlays {
		unified, err := twitch.NormalizeEvent(raw, overlay.id)
		require.NoError(t, err)
		maskBlockedKeywords(unified, overlay.cfg)
		require.NoError(t, pub.Publish(context.Background(), overlay.id, unified))
	}

	for _, overlay := range overlays {
		got := next()
		require.Equal(t, overlay.id, got.OverlayID)
		assert.Equal(t, overlay.want, got.Message.Text, overlay.id)
		assert.Equal(t, overlay.want, got.Event.Metadata["user_input"], overlay.id)
		assert.Equal(t, "spam shoutout", got.Event.Metadata["reward_title"], "the streamer wrote the reward title, not a viewer")
	}
	assert.Equal(t, "spam and eggs", raw.EventData["user_input"], "the listener's map is shared and must stay as received")
}

// The editor's test message is how a streamer checks a keyword setting. Published
// unmasked, it shows the blocked word in clear on an overlay set to mask, which reads
// as the setting not working.
func TestPublishMockMessage(t *testing.T) {
	configs := func(_ context.Context, overlayID string) (router.OverlayConfig, error) {
		if overlayID != "masks-spam" {
			return router.OverlayConfig{}, errors.New("config unavailable")
		}
		return router.OverlayConfig{BannedWords: []string{"spam"}, KeywordAction: router.KeywordActionMask}, nil
	}

	t.Run("masks like live chat", func(t *testing.T) {
		pub, next := overlayWire(t, "masks-spam")
		msg := buildMockMessage(&mockMessageRequest{OverlayID: "masks-spam", Text: "pure spam here"})

		require.NoError(t, publishMockMessage(context.Background(), pub, configs, msg))

		assert.Equal(t, "pure **** here", next().Message.Text)
	})

	// Same choice as the live path: a config read that fails must not swallow the message.
	t.Run("publishes uncensored when the overlay config cannot be read", func(t *testing.T) {
		pub, next := overlayWire(t, "unreadable")
		msg := buildMockMessage(&mockMessageRequest{OverlayID: "unreadable", Text: "pure spam here"})

		require.NoError(t, publishMockMessage(context.Background(), pub, configs, msg))

		assert.Equal(t, "pure spam here", next().Message.Text)
	})
}
