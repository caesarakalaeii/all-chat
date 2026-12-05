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
	"testing"

	"github.com/caesar/all-chat/services/message-processor/models"
	"github.com/caesar/all-chat/services/message-processor/router"
	"github.com/stretchr/testify/assert"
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
