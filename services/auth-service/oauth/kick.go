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
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/caesar/all-chat/services/auth-service/models"
	"golang.org/x/oauth2"
)

// KickOAuth handles Kick OAuth 2.1 flow with PKCE
type KickOAuth struct {
	clientID     string
	clientSecret string
	redirectURL  string
	client       *http.Client
	// tokenURL is Kick's token endpoint, overridable as a test seam (a test can point the
	// exchange at a stub server). Defaults to kickTokenURL; there is a test pinning that.
	tokenURL string
	// channelsURL is Kick's channels endpoint, same test-seam pattern as tokenURL.
	// Defaults to kickChannelsURL.
	channelsURL string
}

// Kick OAuth endpoints
const (
	kickAuthURL     = "https://id.kick.com/oauth/authorize"
	kickTokenURL    = "https://id.kick.com/oauth/token"
	kickUserURL     = "https://api.kick.com/public/v1/users"
	kickChannelsURL = "https://api.kick.com/public/v1/channels"
)

// NewKickOAuth creates a new Kick OAuth handler
func NewKickOAuth(clientID, clientSecret, redirectURL string) *KickOAuth {
	return &KickOAuth{
		clientID:     clientID,
		clientSecret: clientSecret,
		redirectURL:  redirectURL,
		client:       &http.Client{Timeout: 10 * time.Second},
		tokenURL:     kickTokenURL,
		channelsURL:  kickChannelsURL,
	}
}

// WithHTTPClient returns a copy using the given HTTP client for every Kick
// call (token exchange, user info, channel resolution, refresh). Test seam for
// stubbing production endpoints without touching endpoint constants; the
// tokenURL/channelsURL seams carry over.
func (k *KickOAuth) WithHTTPClient(client *http.Client) *KickOAuth {
	copy := *k
	copy.client = client
	return &copy
}

// WithRedirectURL returns a copy that redirects to redirectURL instead. Used to
// point one deployment's OAuth flow at a second frontend origin (beta.allch.at)
// whose callback URI is registered separately with the provider. The tokenURL
// test seam carries over.
func (k *KickOAuth) WithRedirectURL(redirectURL string) *KickOAuth {
	copy := *k
	copy.redirectURL = redirectURL
	return &copy
}

// GetAuthURL generates the OAuth authorization URL with PKCE
// Kick requires OAuth 2.1 with PKCE (Proof Key for Code Exchange)
// Scopes: chat:read, chat:write, channel:read, user:read, etc.
func (k *KickOAuth) GetAuthURL(state string) string {
	// Generate PKCE code verifier (43-128 character random string)
	codeVerifier := generateCodeVerifier()

	// Generate code challenge (SHA256 hash of verifier, base64url encoded)
	codeChallenge := generateCodeChallenge(codeVerifier)

	params := url.Values{}
	params.Set("client_id", k.clientID)
	params.Set("response_type", "code")
	params.Set("redirect_uri", k.redirectURL)
	params.Set("state", state)
	// Streamer flow only needs `user:read` for identity. `chat:read` is unused —
	// kick-listener consumes chat over WebSocket without an OAuth gate.
	// `channel:read` is requested only by the channel_info re-consent (ADR-0095). See ADR 0012.
	params.Set("scope", "user:read")
	params.Set("code_challenge", codeChallenge)
	params.Set("code_challenge_method", "S256")

	// Store code verifier in state for later use during token exchange
	// In production, you should store this in a session or cache
	// For now, we'll append it to the state (separated by a delimiter)
	// The auth handler will need to extract and use it

	return kickAuthURL + "?" + params.Encode()
}

// KickSendScope authorizes the Kick public "Send Chat Message" API
// (POST /public/v1/chat). Requested ONLY through the opt-in advanced-controls
// re-consent (alongside moderation:ban), never bundled into login/add-source.
const KickSendScope = "chat:write"

// kickModerationScopeByAction maps a moderation action to the Kick OAuth scopes it
// requires. Kick splits moderation across two scopes: ban/timeout/unban behind
// moderation:ban, and single-message delete behind moderation:chat_message:manage
// (DELETE /public/v1/chat/{message_id}). Requested ONLY through the opt-in moderation
// re-consent flow, never bundled into login/add-source (ADR-0017).
//
// Because they are separate grants, a streamer who consented before delete existed holds
// only moderation:ban — enabling delete asks them to re-consent for the second scope, and
// until they do their token legitimately cannot delete.
//
// The pseudo-action "channel_info" (editing the stream's title/category, ADR-0095) is
// owner-credential and requests channel:read + channel:write.
var kickModerationScopeByAction = map[string][]string{
	"delete":       {"moderation:chat_message:manage"},
	"timeout":      {"moderation:ban"},
	"ban":          {"moderation:ban"},
	"unban":        {"moderation:ban"},
	"channel_info": {"channel:read", "channel:write"},
}

// KickModerationScopesForActions returns the deduped, minimal set of Kick scopes the
// given moderation actions require. Unknown actions are ignored, so an empty/garbage
// query yields no scopes (the caller rejects it).
func KickModerationScopesForActions(actions []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, 2)
	for _, a := range actions {
		for _, scope := range kickModerationScopeByAction[a] {
			if !seen[scope] {
				seen[scope] = true
				out = append(out, scope)
			}
		}
	}
	return out
}

// GetAuthURLWithScopesPKCE builds a Kick consent URL (PKCE) requesting the base login
// scope plus `extra` (deduped), and returns the code verifier the caller must store for
// the token exchange. The moderation re-consent passes extra = (existing granted scopes
// ∪ moderation:ban), so the issued token is a SUPERSET of the stored grant and never
// trips the scope-downgrade guard.
func (k *KickOAuth) GetAuthURLWithScopesPKCE(state string, extra []string) (authURL string, codeVerifier string) {
	codeVerifier = generateCodeVerifier()
	codeChallenge := generateCodeChallenge(codeVerifier)

	seen := make(map[string]bool)
	scopes := make([]string, 0, len(extra)+1)
	add := func(list []string) {
		for _, s := range list {
			if s != "" && !seen[s] {
				seen[s] = true
				scopes = append(scopes, s)
			}
		}
	}
	add([]string{"user:read"}) // base identity scope (resolve the streamer's own channel)
	add(extra)

	params := url.Values{}
	params.Set("client_id", k.clientID)
	params.Set("response_type", "code")
	params.Set("redirect_uri", k.redirectURL)
	params.Set("state", state)
	params.Set("scope", strings.Join(scopes, " "))
	params.Set("code_challenge", codeChallenge)
	params.Set("code_challenge_method", "S256")

	return kickAuthURL + "?" + params.Encode(), codeVerifier
}

// GetModConsentAuthURLPKCE builds the consent URL for a delegated moderator granting their own
// Kick moderation scopes (ADR-0048), and returns the PKCE verifier the caller must stash.
//
// Kick's counterpart to TwitchOAuth.GetModConsentAuthURL, with one deliberate difference: it does
// request `user:read`. That is not a login bundle — it is the identity read the callback needs to
// know WHICH Kick account just consented, so the credential can be attributed to it. Twitch's base
// scopes (channel points, subscriptions, bits, followers) are what a volunteer must not be asked
// for; a single identity scope is the minimum this flow can work with at all.
//
// Returns "" when no moderation scopes are requested: a consent screen granting nothing would only
// fail later, at the first moderation call, as a confusing missing-scope error.
func (k *KickOAuth) GetModConsentAuthURLPKCE(state string, scopes []string) (authURL string, codeVerifier string) {
	seen := make(map[string]bool)
	minimal := make([]string, 0, len(scopes)+1)
	for _, s := range scopes {
		if s != "" && !seen[s] {
			seen[s] = true
			minimal = append(minimal, s)
		}
	}
	if len(minimal) == 0 {
		return "", ""
	}
	if !seen["user:read"] {
		minimal = append(minimal, "user:read")
	}

	codeVerifier = generateCodeVerifier()
	params := url.Values{}
	params.Set("client_id", k.clientID)
	params.Set("response_type", "code")
	params.Set("redirect_uri", k.redirectURL)
	params.Set("state", state)
	params.Set("scope", strings.Join(minimal, " "))
	params.Set("code_challenge", generateCodeChallenge(codeVerifier))
	params.Set("code_challenge_method", "S256")

	return kickAuthURL + "?" + params.Encode(), codeVerifier
}

// GetAuthURLWithPKCE generates the OAuth authorization URL and returns both URL and code verifier
// The caller must store the code verifier to use it during token exchange
func (k *KickOAuth) GetAuthURLWithPKCE(state string) (authURL string, codeVerifier string) {
	// Generate PKCE code verifier (43-128 character random string)
	codeVerifier = generateCodeVerifier()

	// Generate code challenge (SHA256 hash of verifier, base64url encoded)
	codeChallenge := generateCodeChallenge(codeVerifier)

	params := url.Values{}
	params.Set("client_id", k.clientID)
	params.Set("response_type", "code")
	params.Set("redirect_uri", k.redirectURL)
	params.Set("state", state)
	// Streamer flow only needs `user:read` for identity. `chat:read` is unused —
	// kick-listener consumes chat over WebSocket without an OAuth gate.
	// `channel:read` is requested only by the channel_info re-consent (ADR-0095). See ADR 0012.
	params.Set("scope", "user:read")
	params.Set("code_challenge", codeChallenge)
	params.Set("code_challenge_method", "S256")

	authURL = kickAuthURL + "?" + params.Encode()
	return authURL, codeVerifier
}

// GetAuthURLWithChannelScopePKCE generates the add-source consent URL carrying
// channel:read on top of the base user:read identity scope. The add-source flow
// must resolve the streamer's actual channel slug (GET /public/v1/channels with
// no parameters returns the authenticated user's channel) because the
// /public/v1/users `name` field is the account DISPLAY name, not the channel
// slug — the two differ for any user whose display name is not their slug, and
// storing the display name made the kick-listener 404 forever on the channel
// lookup (prod incident: overlay 36847b00, "Kick nothing"). See ADR-0012 for
// why channel:read was originally dropped ("no caller") — this is that caller now.
func (k *KickOAuth) GetAuthURLWithChannelScopePKCE(state string) (authURL string, codeVerifier string) {
	return k.GetAuthURLWithScopesPKCE(state, []string{"channel:read"})
}

// ExchangeCode exchanges authorization code for tokens using PKCE
func (k *KickOAuth) ExchangeCode(ctx context.Context, code string) (*oauth2.Token, error) {
	// Note: This method signature doesn't support code_verifier parameter
	// Use ExchangeCodeWithPKCE instead for Kick OAuth
	return nil, fmt.Errorf("use ExchangeCodeWithPKCE for Kick OAuth - PKCE code_verifier required")
}

// ExchangeCodeWithPKCE exchanges authorization code for tokens using PKCE code verifier
func (k *KickOAuth) ExchangeCodeWithPKCE(ctx context.Context, code string, codeVerifier string) (*oauth2.Token, error) {
	data := url.Values{}
	data.Set("client_id", k.clientID)
	data.Set("client_secret", k.clientSecret)
	data.Set("code", code)
	data.Set("grant_type", "authorization_code")
	data.Set("redirect_uri", k.redirectURL)
	data.Set("code_verifier", codeVerifier)

	req, err := http.NewRequestWithContext(ctx, "POST", k.tokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := k.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to exchange code: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("kick token endpoint returned status %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
		TokenType    string `json:"token_type"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode token response: %w", err)
	}

	// Convert to oauth2.Token
	token := &oauth2.Token{
		AccessToken:  result.AccessToken,
		RefreshToken: result.RefreshToken,
		TokenType:    result.TokenType,
		Expiry:       time.Now().Add(time.Duration(result.ExpiresIn) * time.Second),
	}

	// Carry the granted scope through where ExtractGrantedScopes looks for it.
	//
	// This response field was parsed and then dropped, which made every Kick grant land with an
	// EMPTY granted_scopes: the moderation re-consent appeared to succeed while the capability
	// endpoint kept reporting missing_scope and the dispatcher's pre-check refused every Kick
	// action. Nothing downstream could recover it, because a refresh grant deliberately never
	// widens scopes. The `oauth2.Token` construction is hand-rolled here (Kick's OAuth 2.1 + PKCE
	// flow does not go through oauth2.Config.Exchange, which would have populated Extra itself),
	// so the field has to be attached explicitly.
	if result.Scope != "" {
		token = token.WithExtra(map[string]interface{}{"scope": result.Scope})
	}

	return token, nil
}

// GetPlatform returns the platform identifier
func (k *KickOAuth) GetPlatform() Platform {
	return PlatformKick
}

// GetUserInfoKick fetches user information from Kick API (returns platform-specific type)
func (k *KickOAuth) GetUserInfoKick(ctx context.Context, accessToken string) (*models.KickUserInfo, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", kickUserURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "AllChat/1.0")
	req.Header.Set("Content-Type", "application/json")

	resp, err := k.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch user info: %w", err)
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, fmt.Errorf("failed to read response body: %w", readErr)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("kick API returned status %d: %s", resp.StatusCode, string(body))
	}

	// Kick API returns response wrapped in {"data": [...], "message": "OK"}
	var response struct {
		Data    []models.KickUserInfo `json:"data"`
		Message string                `json:"message"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		// Log the actual response body for debugging
		return nil, fmt.Errorf("failed to decode response (status %d, body preview: %.200s...): %w", resp.StatusCode, string(body), err)
	}
	if len(response.Data) == 0 {
		return nil, fmt.Errorf("kick API returned empty user array")
	}

	return &response.Data[0], nil
}

// KickChannelInfo is the subset of Kick's GetChannel response the add-source flow
// needs: the channel slug (what overlay_chat_sources.channel_id must hold).
type KickChannelInfo struct {
	Slug string `json:"slug"`
}

// GetChannelInfo resolves the authenticated user's own channel via
// GET /public/v1/channels with no parameters (Kick returns the current user's
// channel). Requires the channel:read scope, which the add-source flow requests
// (GetAuthURLWithChannelScopePKCE). The users endpoint's `name` is the display
// name, not the slug — this call is how the flow stores the identifier the
// kick-listener can actually look up.
func (k *KickOAuth) GetChannelInfo(ctx context.Context, accessToken string) (*KickChannelInfo, error) {
	return k.fetchChannel(ctx, k.channelsEndpoint(), accessToken)
}

// GetChannelInfoByBroadcasterID resolves a channel by its numeric broadcaster id with an
// app access token (client_credentials), which Kick accepts on GET /public/v1/channels
// without any user scope. It is the fallback for when the user's token cannot read the
// channel: Kick hands back only the scopes it agrees to, and in production a consent that
// asked for channel:read came back with user:read alone, so GetChannelInfo 401'd and the
// display name was stored where the slug belongs.
func (k *KickOAuth) GetChannelInfoByBroadcasterID(ctx context.Context, broadcasterID string) (*KickChannelInfo, error) {
	appToken, err := k.appAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	return k.fetchChannel(ctx, k.channelsEndpoint()+"?broadcaster_user_id="+url.QueryEscape(broadcasterID), appToken)
}

func (k *KickOAuth) channelsEndpoint() string {
	if k.channelsURL == "" {
		return kickChannelsURL
	}
	return k.channelsURL
}

// appAccessToken obtains a Kick app access token via the client_credentials grant.
// ponytail: one grant per call, cache it if a hot path ever needs it (today: OAuth callbacks only).
func (k *KickOAuth) appAccessToken(ctx context.Context) (string, error) {
	data := url.Values{}
	data.Set("client_id", k.clientID)
	data.Set("client_secret", k.clientSecret)
	data.Set("grant_type", "client_credentials")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, k.tokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return "", fmt.Errorf("failed to create app token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := k.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to request app token: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("kick app token endpoint returned status %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("failed to decode app token response: %w", err)
	}
	if result.AccessToken == "" {
		return "", fmt.Errorf("kick app token endpoint returned an empty access token")
	}
	return result.AccessToken, nil
}

// fetchChannel GETs a channels endpoint URL with the given bearer token and returns the
// first channel in the response.
func (k *KickOAuth) fetchChannel(ctx context.Context, channelsURL, accessToken string) (*KickChannelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", channelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create channel request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := k.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch channel info: %w", err)
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, fmt.Errorf("failed to read channel response: %w", readErr)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("kick channels API returned status %d: %s", resp.StatusCode, string(body))
	}

	var response struct {
		Data []KickChannelInfo `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("failed to decode channel response: %w", err)
	}
	if len(response.Data) == 0 {
		return nil, fmt.Errorf("kick channels API returned no channel")
	}

	return &response.Data[0], nil
}

// GetUserInfo fetches user information (generic interface implementation)
func (k *KickOAuth) GetUserInfo(ctx context.Context, accessToken string) (PlatformUserInfo, error) {
	kickInfo, err := k.GetUserInfoKick(ctx, accessToken)
	if err != nil {
		return nil, err
	}

	return &KickUserInfoWrapper{
		ID:          fmt.Sprintf("%d", kickInfo.UserID),
		Username:    kickInfo.Name,
		DisplayName: kickInfo.Name,
		ProfilePic:  kickInfo.ProfilePicture,
	}, nil
}

// RefreshToken refreshes an OAuth token
func (k *KickOAuth) RefreshToken(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
	data := url.Values{}
	data.Set("client_id", k.clientID)
	data.Set("client_secret", k.clientSecret)
	data.Set("grant_type", "refresh_token")
	data.Set("refresh_token", refreshToken)

	req, err := http.NewRequestWithContext(ctx, "POST", kickTokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := k.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to refresh token: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("kick refresh endpoint returned status %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		TokenType    string `json:"token_type"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode refresh response: %w", err)
	}

	// Convert to oauth2.Token
	token := &oauth2.Token{
		AccessToken:  result.AccessToken,
		RefreshToken: result.RefreshToken,
		TokenType:    result.TokenType,
		Expiry:       time.Now().Add(time.Duration(result.ExpiresIn) * time.Second),
	}

	return token, nil
}

// generateCodeVerifier generates a cryptographically random code verifier
// Must be 43-128 characters long, using [A-Z], [a-z], [0-9], "-", ".", "_", "~"
func generateCodeVerifier() string {
	b := make([]byte, 32) // 32 bytes = 43 base64url characters
	if _, err := rand.Read(b); err != nil {
		panic(err) // Should never happen
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// generateCodeChallenge generates a code challenge from the verifier
// Uses SHA256 hash and base64url encoding (S256 method)
func generateCodeChallenge(verifier string) string {
	h := sha256.New()
	h.Write([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}
