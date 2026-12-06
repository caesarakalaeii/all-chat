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
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

const (
	twitchClipsURL   = "https://api.twitch.tv/helix/clips"
	twitchUsersURL   = "https://api.twitch.tv/helix/users"
	twitchStreamsURL = "https://api.twitch.tv/helix/streams"
)

// ClipData represents a single clip from Twitch API
type ClipData struct {
	ID            string  `json:"id"`
	URL           string  `json:"url"`
	EmbedURL      string  `json:"embed_url"`
	BroadcasterID string  `json:"broadcaster_id"`
	Title         string  `json:"title"`
	ViewCount     int     `json:"view_count"`
	CreatedAt     string  `json:"created_at"` // RFC3339
	ThumbnailURL  string  `json:"thumbnail_url"`
	Duration      float64 `json:"duration"`
}

// ClipsResponse represents the Twitch clips API response
type ClipsResponse struct {
	Data []ClipData `json:"data"`
}

// TwitchClipsClient handles fetching clips from Twitch Helix API
type TwitchClipsClient struct {
	clientID     string
	clientSecret string
	httpClient   *http.Client
	logger       *zap.Logger

	// Token management
	tokenMu     sync.Mutex
	accessToken string
	tokenExpiry time.Time
}

// NewTwitchClipsClient creates a new Twitch clips client
func NewTwitchClipsClient(clientID, clientSecret string, logger *zap.Logger) *TwitchClipsClient {
	return &TwitchClipsClient{
		clientID:     clientID,
		clientSecret: clientSecret,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		logger: logger.With(zap.String("component", "twitch-clips-client")),
	}
}

// GetClips fetches clips for a broadcaster within a time range
func (c *TwitchClipsClient) GetClips(ctx context.Context, broadcasterID string, startedAt, endedAt time.Time, maxCount int) ([]ClipData, error) {
	params := url.Values{}
	params.Add("broadcaster_id", broadcasterID)
	if !startedAt.IsZero() {
		params.Add("started_at", startedAt.Format(time.RFC3339))
	}
	if !endedAt.IsZero() {
		params.Add("ended_at", endedAt.Format(time.RFC3339))
	}
	if maxCount > 0 {
		params.Add("first", fmt.Sprintf("%d", min(maxCount, 100)))
	}

	var clipResp ClipsResponse
	if err := c.helixGet(ctx, twitchClipsURL+"?"+params.Encode(), &clipResp); err != nil {
		return nil, err
	}
	return clipResp.Data, nil
}

// GetUserID resolves a Twitch username to its broadcaster ID
func (c *TwitchClipsClient) GetUserID(ctx context.Context, username string) (string, error) {
	var usersResp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := c.helixGet(ctx, twitchUsersURL+"?"+url.Values{"login": {username}}.Encode(), &usersResp); err != nil {
		return "", err
	}
	if len(usersResp.Data) == 0 {
		return "", fmt.Errorf("user not found: %s", username)
	}
	return usersResp.Data[0].ID, nil
}

// GetStreamStartedAt returns when the channel's current live stream started,
// or the zero time when the channel is offline.
func (c *TwitchClipsClient) GetStreamStartedAt(ctx context.Context, login string) (time.Time, error) {
	var streamsResp struct {
		Data []struct {
			StartedAt time.Time `json:"started_at"`
		} `json:"data"`
	}
	if err := c.helixGet(ctx, twitchStreamsURL+"?"+url.Values{"user_login": {login}}.Encode(), &streamsResp); err != nil {
		return time.Time{}, err
	}
	if len(streamsResp.Data) == 0 {
		return time.Time{}, nil
	}
	return streamsResp.Data[0].StartedAt, nil
}

// helixGet GETs a Helix endpoint with the app token and decodes the JSON body
// into out. Twitch can invalidate an app token long before its expiry; a 401
// drops the cached token and retries once with a fresh one, so a dead token
// costs one extra request instead of failing every call until the pod restarts.
func (c *TwitchClipsClient) helixGet(ctx context.Context, endpoint string, out any) error {
	for attempt := 0; ; attempt++ {
		token, err := c.getAccessToken(ctx)
		if err != nil {
			return fmt.Errorf("failed to get access token: %w", err)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return fmt.Errorf("failed to create request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Client-Id", c.clientID)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return fmt.Errorf("failed to call twitch API: %w", err)
		}

		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			resp.Body.Close()
			c.logger.Warn("Twitch API returned 401, refreshing app token and retrying",
				zap.String("path", req.URL.Path))
			c.invalidateToken(token)
			continue
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("twitch API %s returned status %d", req.URL.Path, resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("failed to decode response: %w", err)
		}
		return nil
	}
}

// invalidateToken drops the cached app token if it is still the one that just
// failed, so a token another goroutine already refreshed is kept.
func (c *TwitchClipsClient) invalidateToken(failed string) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.accessToken == failed {
		c.accessToken = ""
		c.tokenExpiry = time.Time{}
	}
}

// getAccessToken gets or refreshes app access token using client credentials flow
func (c *TwitchClipsClient) getAccessToken(ctx context.Context) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()

	// Return cached token if still valid
	if c.accessToken != "" && time.Until(c.tokenExpiry) > 30*time.Second {
		return c.accessToken, nil
	}

	// OAuth client credentials flow
	form := url.Values{}
	form.Set("client_id", c.clientID)
	form.Set("client_secret", c.clientSecret)
	form.Set("grant_type", "client_credentials")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://id.twitch.tv/oauth2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("failed to create token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to request token: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token endpoint returned status %d", resp.StatusCode)
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&tokenResp); err != nil {
		return "", fmt.Errorf("failed to decode token response: %w", err)
	}

	if tokenResp.AccessToken == "" {
		return "", fmt.Errorf("received empty access token")
	}

	c.accessToken = tokenResp.AccessToken
	c.tokenExpiry = time.Now().Add(time.Duration(tokenResp.ExpiresIn) * time.Second)

	return c.accessToken, nil
}
