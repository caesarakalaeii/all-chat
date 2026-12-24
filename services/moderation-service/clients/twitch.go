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

// Package clients holds the per-platform moderation API clients. They are pure HTTP
// callers: given a broadcaster access token and target identifiers, they invoke the
// platform's moderation endpoints. Token resolution/decryption and authorization
// happen in the handler/token layers, not here.
package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Sentinel errors let the handler map platform failures to the right HTTP status and
// audit outcome (e.g. surface a re-consent prompt on ErrForbidden).
var (
	// ErrUnauthorized indicates the access token is invalid/expired (HTTP 401) — the
	// caller should refresh the token and retry once.
	ErrUnauthorized = errors.New("twitch: access token unauthorized")
	// ErrForbidden indicates the token lacks the moderation scope, or the moderator is
	// not permitted on the channel (HTTP 403).
	ErrForbidden = errors.New("twitch: forbidden (missing scope or not a moderator)")
	// ErrRateLimited indicates Helix answered 429: too many requests, not a permission
	// problem. Surfaced as its own sentinel so the caller reports a 429 rather than
	// sending the streamer round a re-consent that cannot help.
	ErrRateLimited = errors.New("twitch: rate limited")
	// ErrAutoModNotPending indicates Twitch answered 400/404 on an AutoMod resolve: the
	// held message was already resolved or has expired, so there is nothing to approve
	// or deny. Surfaced so the handler can answer 409 rather than 502.
	ErrAutoModNotPending = errors.New("twitch: held message is not pending")
)

const defaultHelixBaseURL = "https://api.twitch.tv/helix"

// TwitchClient calls Twitch Helix moderation endpoints.
//
// Every call takes broadcasterID and moderatorID separately. They are equal when a streamer
// moderates their own channel, and different when a delegated moderator acts (ADR-0048) — and
// Helix re-checks on every call that moderatorID is the token's own user and that they are a
// moderator of broadcasterID. That check is the authority the whole delegation design rests on,
// so these must never be collapsed back into one parameter.
type TwitchClient struct {
	httpClient *http.Client
	clientID   string
	baseURL    string
}

// NewTwitchClient builds a client for the given Twitch application Client-Id.
func NewTwitchClient(clientID string) *TwitchClient {
	return &TwitchClient{
		httpClient: &http.Client{Timeout: 10 * time.Second},
		clientID:   clientID,
		baseURL:    defaultHelixBaseURL,
	}
}

// DeleteMessage removes a single chat message.
// DELETE /helix/moderation/chat — scope moderator:manage:chat_messages.
func (t *TwitchClient) DeleteMessage(ctx context.Context, token, broadcasterID, moderatorID, nativeMessageID string) error {
	q := url.Values{
		"broadcaster_id": {broadcasterID},
		"moderator_id":   {moderatorID},
		"message_id":     {nativeMessageID},
	}
	return t.do(ctx, http.MethodDelete, "/moderation/chat?"+q.Encode(), token, nil)
}

// TimeoutUser removes a user's messages for durationSeconds.
// POST /helix/moderation/bans with a duration — scope moderator:manage:banned_users.
func (t *TwitchClient) TimeoutUser(ctx context.Context, token, broadcasterID, moderatorID, targetUserID string, durationSeconds int, reason string) error {
	return t.ban(ctx, token, broadcasterID, moderatorID, targetUserID, &durationSeconds, reason)
}

// BanUser permanently bans a user.
// POST /helix/moderation/bans without a duration — scope moderator:manage:banned_users.
func (t *TwitchClient) BanUser(ctx context.Context, token, broadcasterID, moderatorID, targetUserID, reason string) error {
	return t.ban(ctx, token, broadcasterID, moderatorID, targetUserID, nil, reason)
}

// UnbanUser lifts a ban or timeout.
// DELETE /helix/moderation/bans — scope moderator:manage:banned_users.
func (t *TwitchClient) UnbanUser(ctx context.Context, token, broadcasterID, moderatorID, targetUserID string) error {
	q := url.Values{
		"broadcaster_id": {broadcasterID},
		"moderator_id":   {moderatorID},
		"user_id":        {targetUserID},
	}
	return t.do(ctx, http.MethodDelete, "/moderation/bans?"+q.Encode(), token, nil)
}

// ResolveAutoModMessage approves or denies a message AutoMod is holding.
// POST /helix/moderation/automod/message — scope moderator:manage:automod. Twitch
// answers 204; 400/404 means the message was already resolved or has expired.
// The body is flat and carries no broadcaster_id: the held message id pins the
// channel, and user_id is the moderator (= token owner) resolving it.
func (t *TwitchClient) ResolveAutoModMessage(ctx context.Context, token, moderatorID, msgID, action string) error {
	body, err := json.Marshal(map[string]any{"user_id": moderatorID, "msg_id": msgID, "action": action})
	if err != nil {
		return fmt.Errorf("twitch: marshal automod body: %w", err)
	}
	err = t.do(ctx, http.MethodPost, "/moderation/automod/message", token, body)
	if err == nil {
		return nil
	}
	// The generic do() maps 400/404 to a descriptive error; those two statuses are the
	// one thing this endpoint gives a better name. The 401/403/429 sentinels pass
	// through untouched.
	var se *statusError
	if errors.As(err, &se) && (se.code == http.StatusBadRequest || se.code == http.StatusNotFound) {
		return ErrAutoModNotPending
	}
	return err
}

// UpdateChannel edits the channel's stream info (title, game/category, language).
// PATCH /helix/channels — scope channel:manage:broadcast. Requires the BROADCASTER's own
// token (ADR-0095): Helix has no moderator_id path for channel edits. Nil fields are
// omitted so a partial update cannot blank a value the caller left alone.
func (t *TwitchClient) UpdateChannel(ctx context.Context, token, broadcasterID string, title, categoryID, language *string) error {
	data := map[string]any{"broadcaster_id": broadcasterID}
	if title != nil {
		data["title"] = *title
	}
	if categoryID != nil {
		data["game_id"] = *categoryID
	}
	if language != nil {
		data["broadcaster_language"] = *language
	}
	body, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("twitch: marshal channel update: %w", err)
	}
	_, err = t.doJSON(ctx, http.MethodPatch, "/channels", token, body)
	return err
}

// GetChannel reads the channel's current title/category/language.
// GET /helix/channels?broadcaster_id= — a channel:read scope satisfies the GET; the write
// scope the rest of channel-info holds covers it.
func (t *TwitchClient) GetChannel(ctx context.Context, token, broadcasterID string) (json.RawMessage, error) {
	q := url.Values{"broadcaster_id": {broadcasterID}}
	return t.doJSON(ctx, http.MethodGet, "/channels?"+q.Encode(), token, nil)
}

// SearchCategories resolves a typed name to game ids.
// GET /helix/search/categories?query= — an app token suffices, but the call rides the same
// broadcaster credential the rest of channel-info uses.
func (t *TwitchClient) SearchCategories(ctx context.Context, token, query string) (json.RawMessage, error) {
	q := url.Values{"query": {query}}
	return t.doJSON(ctx, http.MethodGet, "/search/categories?"+q.Encode(), token, nil)
}

// ban posts to /moderation/bans; a non-nil duration makes it a timeout.
func (t *TwitchClient) ban(ctx context.Context, token, broadcasterID, moderatorID, targetUserID string, durationSeconds *int, reason string) error {
	q := url.Values{
		"broadcaster_id": {broadcasterID},
		"moderator_id":   {moderatorID},
	}
	data := map[string]any{"user_id": targetUserID}
	if durationSeconds != nil {
		data["duration"] = *durationSeconds
	}
	if reason != "" {
		data["reason"] = reason
	}
	body, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		return fmt.Errorf("twitch: marshal ban body: %w", err)
	}
	return t.do(ctx, http.MethodPost, "/moderation/bans?"+q.Encode(), token, body)
}

// do issues a Helix request and maps the response status to an error. 2xx is success;
// 401/403/429 map to the sentinels; other codes return a descriptive error with the body.
func (t *TwitchClient) do(ctx context.Context, method, path, token string, body []byte) error {
	_, err := t.doJSON(ctx, method, path, token, body)
	return err
}

// doJSON issues a Helix request, maps the response status to an error, and returns the
// decoded 2xx body (nil for an empty body). The channel-info endpoints need response
// bodies — the moderation writes never did — so the status mapping lives here, shared
// with `do`.
func (t *TwitchClient) doJSON(ctx context.Context, method, path, token string, body []byte) (json.RawMessage, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, t.baseURL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("twitch: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Client-Id", t.clientID)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := t.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("twitch: request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var payload json.RawMessage
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil && err != io.EOF {
			return nil, fmt.Errorf("twitch: decode response: %w", err)
		}
		return payload, nil
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return nil, ErrUnauthorized
	case http.StatusForbidden:
		return nil, ErrForbidden
	case http.StatusTooManyRequests:
		return nil, ErrRateLimited
	default:
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, &statusError{code: resp.StatusCode, msg: string(snippet)}
	}
}

// statusError is a non-sentinel Helix failure: the status Twitch answered with, plus a
// body snippet. The AutoMod resolve is the first caller that needs to branch on the
// status itself (400/404 both mean "not pending"), so the descriptive error carries it.
type statusError struct {
	code int
	msg  string
}

func (e *statusError) Error() string {
	return "twitch: helix returned " + strconv.Itoa(e.code) + ": " + e.msg
}
