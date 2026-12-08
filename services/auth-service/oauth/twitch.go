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

package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caesar/all-chat/services/auth-service/models"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/twitch"
)

// TwitchChatScopes are requested only in the add-source flow, where a streamer
// authorizes their OWN channel for EventSub channel.chat.message reading. Because
// the broadcaster is also the chatter, one consent grants everything the webhook
// subscription needs: user:read:chat + user:bot (chatter side) and channel:bot
// (broadcaster side). See services/twitch-eventsub-listener for the consumer.
var TwitchChatScopes = []string{"user:read:chat", "user:bot", "channel:bot"}

// TwitchSendScope authorizes the Helix "Send Chat Message" API
// (POST /helix/chat/messages) for a user token where the broadcaster is also the
// sender. Requested ONLY through the opt-in advanced-controls re-consent (alongside
// the moderation scopes), never bundled into login/add-source (least privilege).
const TwitchSendScope = "user:write:chat"

// TwitchOAuth handles Twitch OAuth 2.0 flow
type TwitchOAuth struct {
	config *oauth2.Config
	client *http.Client
}

// NewTwitchOAuth creates a new Twitch OAuth handler
func NewTwitchOAuth(clientID, clientSecret, redirectURL string) *TwitchOAuth {
	config := &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURL,
		Scopes: []string{
			"channel:read:redemptions",   // Required for EventSub channel points
			"channel:read:subscriptions", // Required for EventSub subscription events
			"bits:read",                  // Required for EventSub cheer/bits events
			"moderator:read:followers",   // Required for EventSub follow events
		},
		Endpoint: twitch.Endpoint,
	}

	return &TwitchOAuth{
		config: config,
		client: &http.Client{Timeout: 10 * time.Second},
	}
}

// WithHTTPClient returns a copy using the given HTTP client for every Twitch
// call (GetUserInfo, ValidateToken, and — via the RefreshToken context injection
// — the oauth2-library refresh). Test seam for stubbing production endpoints
// without touching endpoint constants.
func (t *TwitchOAuth) WithHTTPClient(client *http.Client) *TwitchOAuth {
	copy := *t
	copy.client = client
	return &copy
}

// WithRedirectURL returns a copy that redirects to redirectURL instead. Used to
// point one deployment's OAuth flow at a second frontend origin (beta.allch.at)
// whose callback URI is registered separately with the provider.
func (t *TwitchOAuth) WithRedirectURL(redirectURL string) *TwitchOAuth {
	config := *t.config
	config.RedirectURL = redirectURL
	return &TwitchOAuth{config: &config, client: t.client}
}

// GetAuthURL generates the OAuth authorization URL
func (t *TwitchOAuth) GetAuthURL(state string) string {
	return t.config.AuthCodeURL(state)
}

// GetAuthURLWithChatScopes builds the consent URL with the base login scopes PLUS
// the chat scopes (TwitchChatScopes). force_verify=true is REQUIRED: without it
// Twitch may silently reissue a token for a prior, narrower grant, so an
// already-connected streamer would never actually be prompted to grant the new
// chat scopes and would stay stuck on the IRC listener.
func (t *TwitchOAuth) GetAuthURLWithChatScopes(state string) string {
	scopes := append(append([]string{}, t.config.Scopes...), TwitchChatScopes...)
	return t.config.AuthCodeURL(state,
		oauth2.SetAuthURLParam("scope", strings.Join(scopes, " ")),
		oauth2.SetAuthURLParam("force_verify", "true"),
	)
}

// twitchModerationScopesByAction maps a moderation action to the Twitch OAuth scopes
// it requires. Most actions need exactly one scope; "engagement" (Twitch-native poll +
// prediction mirroring via EventSub, issue #523) needs read access to both resources.
// "modlog" (reading a channel's moderation and AutoMod events) needs nine. "ads" (the
// channel.ad_break.begin notice in the monitor) needs one read scope.
// These scopes are requested ONLY through the dedicated opt-in re-consent flow and are
// never bundled into login or add-source (ADR-0017, least privilege).
var twitchModerationScopesByAction = map[string][]string{
	"delete":     {"moderator:manage:chat_messages"},
	"timeout":    {"moderator:manage:banned_users"},
	"ban":        {"moderator:manage:banned_users"},
	"unban":      {"moderator:manage:banned_users"},
	"engagement": {"channel:read:polls", "channel:read:predictions"},
	// "clip" lets a chat command clip the streamer's stream (ADR-0079, Helix Create Clip).
	"clip": {"clips:edit"},
	// "bot" grants channel:bot on the STREAMER's channel (ADR-0081): the broadcaster
	// grant that lets a bot chat identity (the All-Chat Bot or the streamer's custom
	// bot) send into this channel via Helix chat/messages. Bot consents themselves
	// carry user:bot + user:write:chat; this is the broadcaster side of that pair.
	"bot": {"channel:bot"},
	// "ads" reads the streamer's own ad breaks (channel.ad_break.begin), so the monitor can
	// say when one starts. Owner-only like "engagement": it is a scope on the requester's
	// own channel.
	"ads": {"channel:read:ads"},
	// "channel_info" is the owner re-consent for editing the stream's title/category/language
	// (ADR-0095). Owner-credential: only the broadcaster can manage their own broadcast.
	"channel_info": {"channel:manage:broadcast"},
	// The eight moderator:read:* scopes are what channel.moderate v2 requires; Twitch
	// accepts the corresponding moderator:manage:* as a superset for some of them, but we
	// request the narrow read form. The order is the order the consent screen shows.
	"modlog": {
		"moderator:read:blocked_terms",
		"moderator:read:chat_settings",
		"moderator:read:unban_requests",
		"moderator:read:banned_users",
		"moderator:read:chat_messages",
		"moderator:read:warnings",
		"moderator:read:moderators",
		"moderator:read:vips",
		// This iteration only READS AutoMod events: there is no Approve/Deny button and no
		// POST /helix/moderation/automod/message call anywhere in this codebase. But Twitch
		// requires moderator:manage:automod to create an automod.message.hold subscription
		// and there is no read-only alternative. That is Twitch's scope design, not ours —
		// dropping this scope silently leaves the AutoMod panel with no events to show.
		"moderator:manage:automod",
	},
}

// ModerationScopesForActions returns the deduped, minimal set of Twitch scopes the
// given moderation actions require. Unknown actions are ignored, so an empty/garbage
// query yields no scopes (the caller then rejects the request).
func ModerationScopesForActions(actions []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, 2)
	for _, a := range actions {
		for _, scope := range twitchModerationScopesByAction[a] {
			if !seen[scope] {
				seen[scope] = true
				out = append(out, scope)
			}
		}
	}
	return out
}

// GetAuthURLWithScopes builds a consent URL requesting the base login scopes plus
// `extra` (deduped). force_verify=true is REQUIRED so an already-connected streamer
// is actually re-prompted — without it Twitch may silently reissue the prior, narrower
// grant, so the new moderation scopes would never be requested. The moderation
// re-consent flow passes extra = (existing granted scopes ∪ minimal action scopes), so
// the resulting token is always a SUPERSET of the stored grant and never trips the
// scope-downgrade guard.
func (t *TwitchOAuth) GetAuthURLWithScopes(state string, extra []string) string {
	seen := make(map[string]bool)
	scopes := make([]string, 0, len(t.config.Scopes)+len(extra))
	add := func(list []string) {
		for _, s := range list {
			if s != "" && !seen[s] {
				seen[s] = true
				scopes = append(scopes, s)
			}
		}
	}
	add(t.config.Scopes)
	add(extra)
	return t.config.AuthCodeURL(state,
		oauth2.SetAuthURLParam("scope", strings.Join(scopes, " ")),
		oauth2.SetAuthURLParam("force_verify", "true"),
	)
}

// GetModConsentAuthURL builds the consent URL for a delegated moderator granting their own
// moderation scopes (ADR-0048).
//
// Unlike GetAuthURLWithScopes it does NOT prepend the base login scopes. Those exist for a
// streamer's own channel (channel points, subscriptions, bits, followers) and asking a
// volunteer for them — on their own channel, to do unpaid work on someone else's — is an
// ADR-0012 scope-minimisation regression and reads badly on the consent screen.
//
// force_verify is still required: without it Twitch may silently reissue a prior, narrower
// grant, so the moderation scopes would never actually be requested.
//
// Returns "" when no scopes are requested: a consent screen granting nothing would only fail
// later, at the first moderation call, as a confusing missing-scope error.
func (t *TwitchOAuth) GetModConsentAuthURL(state string, scopes []string) string {
	seen := make(map[string]bool)
	minimal := make([]string, 0, len(scopes))
	for _, s := range scopes {
		if s != "" && !seen[s] {
			seen[s] = true
			minimal = append(minimal, s)
		}
	}
	if len(minimal) == 0 {
		return ""
	}
	return t.config.AuthCodeURL(state,
		oauth2.SetAuthURLParam("scope", strings.Join(minimal, " ")),
		oauth2.SetAuthURLParam("force_verify", "true"),
	)
}

// ExtractGrantedScopes pulls the granted scope list out of a Twitch token exchange
// or refresh response. Twitch returns "scope" as a JSON array, which oauth2 surfaces
// via Extra("scope") as []interface{}. Returns nil when absent. The string case is
// defensive (some providers return a space-delimited scope string).
func ExtractGrantedScopes(token *oauth2.Token) []string {
	if token == nil {
		return nil
	}
	switch v := token.Extra("scope").(type) {
	case []interface{}:
		out := make([]string, 0, len(v))
		for _, s := range v {
			if str, ok := s.(string); ok && str != "" {
				out = append(out, str)
			}
		}
		return out
	case []string:
		return v
	case string:
		if v == "" {
			return nil
		}
		return strings.Fields(v)
	default:
		return nil
	}
}

// ExchangeCode exchanges authorization code for tokens
func (t *TwitchOAuth) ExchangeCode(ctx context.Context, code string) (*oauth2.Token, error) {
	token, err := t.config.Exchange(ctx, code)
	if err != nil {
		return nil, fmt.Errorf("failed to exchange code: %w", err)
	}
	return token, nil
}

// GetAuthURLWithPKCE generates the OAuth authorization URL with PKCE (audit L4).
// Returns the auth URL and the code verifier that the caller must store for the
// token exchange.
func (t *TwitchOAuth) GetAuthURLWithPKCE(state string) (string, string) {
	verifier := oauth2.GenerateVerifier()
	authURL := t.config.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))
	return authURL, verifier
}

// ExchangeCodeWithVerifier exchanges the authorization code using a PKCE code
// verifier (audit L4).
func (t *TwitchOAuth) ExchangeCodeWithVerifier(ctx context.Context, code, codeVerifier string) (*oauth2.Token, error) {
	token, err := t.config.Exchange(ctx, code, oauth2.VerifierOption(codeVerifier))
	if err != nil {
		return nil, fmt.Errorf("failed to exchange code with PKCE: %w", err)
	}
	return token, nil
}

// GetPlatform returns the platform identifier
func (t *TwitchOAuth) GetPlatform() Platform {
	return PlatformTwitch
}

// GetUserInfo fetches user information from Twitch API (returns platform-specific type)
func (t *TwitchOAuth) GetUserInfoTwitch(ctx context.Context, accessToken string) (*models.TwitchUserInfo, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "https://api.twitch.tv/helix/users", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Client-Id", t.config.ClientID)

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch user info: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("twitch API returned status %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Data []models.TwitchUserInfo `json:"data"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	if len(result.Data) == 0 {
		return nil, fmt.Errorf("no user data returned from Twitch")
	}

	return &result.Data[0], nil
}

// GetUserInfo fetches user information (generic interface implementation)
func (t *TwitchOAuth) GetUserInfo(ctx context.Context, accessToken string) (PlatformUserInfo, error) {
	twitchInfo, err := t.GetUserInfoTwitch(ctx, accessToken)
	if err != nil {
		return nil, err
	}

	return &TwitchUserInfoWrapper{
		ID:              twitchInfo.ID,
		Login:           twitchInfo.Login,
		DisplayName:     twitchInfo.DisplayName,
		ProfileImageURL: twitchInfo.ProfileImageURL,
	}, nil
}

// TokenValidation is the live view of a user access token as Twitch reports it.
// Returned by ValidateToken; a dead or revoked token yields ok=false and no scopes,
// which is the signal callers need to stop trusting the stored granted_scopes.
type TokenValidation struct {
	Login  string   `json:"login"`
	UserID string   `json:"user_id"`
	Scopes []string `json:"scopes"`
}

// ValidateToken asks Twitch's authorization service what a user access token can
// actually do right now (https://id.twitch.tv/oauth2/validate). This is the only
// source of truth for whether the chat scopes are still granted: a user can
// disconnect the app (or Twitch can revoke the grant) at any time, after which the
// users.granted_scopes recorded at consent time is stale — it still lists scopes the
// token no longer carries. 401 means invalid/revoked; any other failure is a
// transient error the caller should treat as "cannot verify".
func (t *TwitchOAuth) ValidateToken(ctx context.Context, accessToken string) (validation TokenValidation, ok bool, err error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "https://id.twitch.tv/oauth2/validate", nil)
	if err != nil {
		return TokenValidation{}, false, fmt.Errorf("failed to create validate request: %w", err)
	}
	req.Header.Set("Authorization", "OAuth "+accessToken)

	resp, err := t.client.Do(req)
	if err != nil {
		return TokenValidation{}, false, fmt.Errorf("failed to validate token: %w", err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusOK:
		if err := json.NewDecoder(resp.Body).Decode(&validation); err != nil {
			return TokenValidation{}, false, fmt.Errorf("failed to decode validate response: %w", err)
		}
		return validation, true, nil
	case resp.StatusCode == http.StatusUnauthorized:
		// The token is invalid or was revoked — expected, not an error.
		return TokenValidation{}, false, nil
	default:
		body, _ := io.ReadAll(resp.Body)
		return TokenValidation{}, false, fmt.Errorf("validate returned status %d: %s", resp.StatusCode, string(body))
	}
}

// RefreshToken refreshes an OAuth token
func (t *TwitchOAuth) RefreshToken(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
	token := &oauth2.Token{
		RefreshToken: refreshToken,
	}

	// The oauth2 library reads its HTTP client from the context (DefaultClient if
	// absent). Force the provider's own client: every other Twitch call in this
	// type already goes through it, so a splitter would mean a single point in the
	// flow where tests (which stub t.client) cannot observe or intercept traffic.
	ctx = context.WithValue(ctx, oauth2.HTTPClient, t.client)
	tokenSource := t.config.TokenSource(ctx, token)
	newToken, err := tokenSource.Token()
	if err != nil {
		return nil, fmt.Errorf("failed to refresh token: %w", err)
	}

	return newToken, nil
}
