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

package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/caesar/all-chat/services/message-processor/models"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

// Repository handles database queries for overlay routing
type Repository struct {
	db *pgxpool.Pool
}

// NewRepository creates a new overlay router repository
func NewRepository(db *pgxpool.Pool) *Repository {
	return &Repository{db: db}
}

// findOverlaysForMessageSQL routes a chat:raw message to chat overlays only.
// Alerts/goal/list overlays carry the same source rows (ADR-0070) but are fed
// by the alert-processor on overlay:{id}:alerts; delivering chat to them would
// fill their replay buffer, credit-roll sessions and TTS with lines nothing
// renders. The sender side of the share fan-out (o2) is not filtered: what a
// recipient chat overlay receives depends on its own kind, not the sender's.
// The fan-out needs an accepted share TO the recipient overlay's owner: the same
// overlay is often shared with several people, and one live share must not keep
// a revoked or expired recipient subscribed. ocs.is_active is no guard here, it
// follows the recipient overlay's websocket connection.
const findOverlaysForMessageSQL = `
		-- Direct platform sources (overlays that have this platform/channel directly)
		SELECT DISTINCT o.id, o.user_id
		FROM overlays o
		JOIN overlay_chat_sources ocs ON o.id = ocs.overlay_id
		WHERE o.is_active = true
		  AND o.overlay_type = 'chat'
		  AND ocs.is_active = true
		  AND ocs.platform = $1
		  AND ocs.channel_id = $2

		UNION

		-- Shared overlay fan-out: recipient overlays that subscribed to sender overlay
		SELECT DISTINCT o.id, o.user_id
		FROM overlays o
		JOIN overlay_chat_sources ocs
		    ON o.id = ocs.overlay_id
		    AND ocs.platform = 'shared_overlay'
		    AND ocs.is_active = true
		JOIN share_requests sr
		    ON sr.sender_overlay_id = ocs.channel_id::uuid
		    AND sr.recipient_user_id = o.user_id
		    AND sr.status = 'accepted'
		WHERE o.is_active = true
		  AND o.overlay_type = 'chat'
		  AND sr.sender_overlay_id IN (
		      SELECT o2.id
		      FROM overlays o2
		      JOIN overlay_chat_sources ocs2 ON o2.id = ocs2.overlay_id
		      WHERE o2.is_active = true
		        AND ocs2.is_active = true
		        AND ocs2.platform = $1
		        AND ocs2.channel_id = $2
		  )
	`

// FindOverlaysForMessage finds all overlays that should receive this message.
// It uses a UNION to include both direct platform sources and recipient overlays
// that have subscribed to a sender overlay via a shared_overlay source.
func (r *Repository) FindOverlaysForMessage(ctx context.Context, platform, channelID string) ([]models.OverlayTarget, error) {
	rows, err := r.db.Query(ctx, findOverlaysForMessageSQL, platform, channelID)
	if err != nil {
		return nil, fmt.Errorf("failed to query overlays: %w", err)
	}
	defer rows.Close()

	var overlays []models.OverlayTarget
	for rows.Next() {
		var target models.OverlayTarget
		if err := rows.Scan(&target.OverlayID, &target.UserID); err != nil {
			return nil, fmt.Errorf("failed to scan overlay row: %w", err)
		}
		overlays = append(overlays, target)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating overlay rows: %w", err)
	}

	return overlays, nil
}

// FindTwitchChannelForOverlay returns the channel_name of the first active Twitch source
// on the given overlay. Returns empty string if no Twitch source exists.
func (r *Repository) FindTwitchChannelForOverlay(ctx context.Context, overlayID string) (string, error) {
	query := `
		SELECT ocs.channel_name
		FROM overlay_chat_sources ocs
		WHERE ocs.overlay_id = $1
		  AND ocs.platform = 'twitch'
		  AND ocs.is_active = true
		LIMIT 1
	`

	var channelName string
	err := r.db.QueryRow(ctx, query, overlayID).Scan(&channelName)
	if err != nil {
		// No Twitch source found — not an error, just return empty
		return "", nil
	}
	return channelName, nil
}

// Values of filter_settings.keyword_action: what a blocked-keyword match does to a
// message. Hide drops the whole message (the only behaviour before issue #1325);
// mask stars out the matched text in the backend and delivers the rest.
const (
	KeywordActionHide = "hide"
	KeywordActionMask = "mask"
)

// OverlayConfig is the per-overlay config the chat path reads once per message and overlay.
type OverlayConfig struct {
	// SevenTVEmoteSetID is the explicit 7TV emote-set override, empty when none is set.
	SevenTVEmoteSetID string
	// ShowPronouns is the overlay's pronoun display toggle; the pronoun lookup runs only
	// when it is on.
	ShowPronouns bool
	// BannedWords are the overlay's blocked-keyword patterns (case-insensitive regexes,
	// where a literal string is a valid pattern). Nil when none are configured.
	BannedWords []string
	// KeywordAction is KeywordActionHide or KeywordActionMask, never anything else.
	KeywordAction string
}

const findOverlayConfigSQL = `
		SELECT COALESCE(seventv_emote_set_id, ''),
		       display_settings -> 'show_pronouns',
		       visual_settings -> 'showPronouns',
		       filter_settings -> 'banned_words',
		       filter_settings ->> 'keyword_action'
		FROM overlay_configs
		WHERE overlay_id = $1
	`

// FindOverlayConfig returns the overlay's chat-path config. An overlay without a config
// row gets the defaults the overlay page uses: no 7TV override, pronouns on, no blocked
// keywords and today's hide-the-message action.
func (r *Repository) FindOverlayConfig(ctx context.Context, overlayID string) (OverlayConfig, error) {
	var cfg OverlayConfig
	var displayShowPronouns, visualShowPronouns, rawBannedWords []byte
	var rawKeywordAction *string
	err := r.db.QueryRow(ctx, findOverlayConfigSQL, overlayID).Scan(
		&cfg.SevenTVEmoteSetID,
		&displayShowPronouns,
		&visualShowPronouns,
		&rawBannedWords,
		&rawKeywordAction,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return OverlayConfig{ShowPronouns: true, KeywordAction: KeywordActionHide}, nil
	}
	if err != nil {
		return OverlayConfig{}, fmt.Errorf("failed to query overlay config: %w", err)
	}
	cfg.ShowPronouns = showPronouns(displayShowPronouns, visualShowPronouns)
	cfg.BannedWords = bannedWords(rawBannedWords)
	cfg.KeywordAction = keywordAction(rawKeywordAction)
	return cfg, nil
}

// bannedWords reads filter_settings.banned_words (nil = key absent) as the overlay's
// blocked-keyword patterns. filter_settings is free-form JSONB written by the overlay
// editor, so anything that is not a list of strings means no keywords: a half-read list
// would censor text the streamer never asked to censor.
func bannedWords(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	var words []string
	if err := json.Unmarshal(raw, &words); err != nil || len(words) == 0 {
		return nil
	}
	return words
}

// keywordAction resolves filter_settings.keyword_action (nil = key absent). Only the
// exact string "mask" turns masking on; every other value, including a missing key,
// is the hide-the-whole-message behaviour overlays had before the setting existed.
func keywordAction(raw *string) string {
	if raw != nil && *raw == KeywordActionMask {
		return KeywordActionMask
	}
	return KeywordActionHide
}

// showPronouns resolves the pronoun toggle from its two raw JSON values (nil = key absent)
// exactly as the OBS overlay page does (frontend/src/app/overlay/[id]/page.tsx): a
// visual_settings.showPronouns value wins and is on unless it is "none"; otherwise a
// boolean display_settings.show_pronouns; otherwise on (the default for new overlays).
func showPronouns(displayShowPronouns, visualShowPronouns []byte) bool {
	if visualShowPronouns != nil {
		return string(visualShowPronouns) != `"none"`
	}
	return string(displayShowPronouns) != "false"
}

// Router routes messages to the appropriate overlays
type Router struct {
	repo   *Repository
	logger *zap.Logger
}

// NewRouter creates a new overlay router
func NewRouter(repo *Repository, logger *zap.Logger) *Router {
	return &Router{
		repo:   repo,
		logger: logger,
	}
}

// TwitchChannelForOverlay returns the Twitch channel name for a sibling Twitch source
// on the same overlay. Used for cross-platform 7TV emote enrichment.
func (r *Router) TwitchChannelForOverlay(ctx context.Context, overlayID string) (string, error) {
	return r.repo.FindTwitchChannelForOverlay(ctx, overlayID)
}

// OverlayConfig returns the overlay's 7TV emote-set override, pronoun toggle and
// blocked-keyword settings.
func (r *Router) OverlayConfig(ctx context.Context, overlayID string) (OverlayConfig, error) {
	return r.repo.FindOverlayConfig(ctx, overlayID)
}

// Route finds all overlays that should receive this message
func (r *Router) Route(ctx context.Context, platform, channelID string) ([]models.OverlayTarget, error) {
	overlays, err := r.repo.FindOverlaysForMessage(ctx, platform, channelID)
	if err != nil {
		return nil, err
	}

	r.logger.Debug("Routed message to overlays",
		zap.String("platform", platform),
		zap.String("channel", channelID),
		zap.Int("overlay_count", len(overlays)),
	)

	return overlays, nil
}
