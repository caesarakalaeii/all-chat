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

package handlers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/caesar/all-chat/services/auth-service/models"
	"github.com/caesar/all-chat/services/auth-service/oauth"
	"github.com/caesar/all-chat/services/auth-service/repository"
	"github.com/caesar/all-chat/shared/auth"
	"github.com/caesar/all-chat/shared/metrics"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"golang.org/x/oauth2"
)

// ErrDuplicateAccount is returned when a new registration is blocked because an
// existing account already has a matching platform source configured, or already
// uses the username. Code is the ?error= value the frontend callback page picks
// its explanation by.
type ErrDuplicateAccount struct {
	Code             string
	ExistingUsername string
	Platform         string
	Message          string
}

func (e *ErrDuplicateAccount) Error() string { return e.Message }

// PlatformAuthHandlerV2 handles authentication for any OAuth platform with enhanced state management
type PlatformAuthHandlerV2 struct {
	providers map[oauth.Platform]oauth.OAuthProvider
	userRepo  *repository.UserRepository
	// shortCircuitStore is the Twitch add-source short-circuit's view of userRepo.
	// That path decides the channel_id the EventSub listener matches chat against,
	// so it is covered by a handler-level test; the narrow interface lets that test
	// run without a live pool, on machines where the testcontainer tests skip.
	// Always userRepo in production, set by NewPlatformAuthHandlerV2.
	shortCircuitStore twitchShortCircuitStore
	redis             *redis.Client
	userKeyChain      *auth.KeyChain
	jwtExpiry         time.Duration
	logger            *zap.Logger
	frontendURL       string
	overlayManagerURL string
	metrics           *metrics.BusinessMetrics
	// botRepo persists chat-bot OAuth rows for the bot-connect flow (ADR-0081);
	// nil ⇒ bot-connect endpoints answer with a plain error.
	botRepo *repository.ChatBotAccountStore
}

// NewPlatformAuthHandlerV2 creates a new platform auth handler v2
func NewPlatformAuthHandlerV2(
	providers map[oauth.Platform]oauth.OAuthProvider,
	userRepo *repository.UserRepository,
	redisClient *redis.Client,
	userKeyChain *auth.KeyChain,
	jwtExpiryHours int,
	frontendURL string,
	overlayManagerURL string,
	logger *zap.Logger,
) *PlatformAuthHandlerV2 {
	return &PlatformAuthHandlerV2{
		providers:         providers,
		userRepo:          userRepo,
		shortCircuitStore: userRepo,
		redis:             redisClient,
		userKeyChain:      userKeyChain,
		jwtExpiry:         time.Duration(jwtExpiryHours) * time.Hour,
		frontendURL:       frontendURL,
		overlayManagerURL: overlayManagerURL,
		logger:            logger,
	}
}

// WithMetrics attaches a BusinessMetrics instance for recording user registration events.
func (h *PlatformAuthHandlerV2) WithMetrics(m *metrics.BusinessMetrics) *PlatformAuthHandlerV2 {
	h.metrics = m
	return h
}

// HandleLogin initiates the OAuth flow for user login
func (h *PlatformAuthHandlerV2) HandleLogin(platform oauth.Platform) gin.HandlerFunc {
	return func(c *gin.Context) {
		provider, exists := h.providers[platform]
		if !exists {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Platform %s not supported", platform)})
			return
		}

		// Generate random CSRF token
		csrfToken, err := generateRandomString(32)
		if err != nil {
			h.logger.Error("Failed to generate CSRF token", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		// Create login state. The allowlisted origin the flow started from decides
		// which registered callback URI the provider sees and which frontend the
		// user returns to (beta.allch.at vs allch.at).
		origin := requestFrontendOrigin(c)
		provider = providerForOrigin(provider, platform, origin)
		oauthState := oauth.NewLoginState(csrfToken)
		oauthState.Origin = origin
		if err := oauthState.Validate(); err != nil {
			h.logger.Error("Invalid OAuth state", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		stateStr, err := oauthState.Encode()
		if err != nil {
			h.logger.Error("Failed to encode state", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		// Login keeps the minimal scope set (withChatScopes=false).
		authURL, err := h.generateAuthURL(c.Request.Context(), provider, platform, stateStr, csrfToken, false)
		if err != nil {
			h.logger.Error("Failed to generate auth URL", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		// Store state data in Redis with platform prefix
		stateKey := fmt.Sprintf("oauth_state:%s:%s", platform, csrfToken)
		err = h.redis.Set(c.Request.Context(), stateKey, stateStr, 30*time.Minute).Err()
		if err != nil {
			h.logger.Error("Failed to store state", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		c.JSON(http.StatusOK, gin.H{"auth_url": authURL})
	}
}

// HandleAddSource initiates the OAuth flow to add a source to an overlay
func (h *PlatformAuthHandlerV2) HandleAddSource(platform oauth.Platform) gin.HandlerFunc {
	return func(c *gin.Context) {
		provider, exists := h.providers[platform]
		if !exists {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Platform %s not supported", platform)})
			return
		}

		overlayID := c.Param("overlay_id")
		if overlayID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "overlay_id is required"})
			return
		}

		// Get user ID from JWT context (set by middleware)
		userID, exists := c.Get("user_id")
		if !exists {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized - please log in first"})
			return
		}

		userIDStr, ok := userID.(string)
		if !ok || userIDStr == "" {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid user context"})
			return
		}

		// Short-circuit Twitch add-source when the user already authenticated via Twitch
		// AND already granted the EventSub chat scopes. When the chat scope is missing we
		// intentionally fall through to the full OAuth flow below (withChatScopes=true) so
		// the streamer is prompted to grant it — that is what moves their channel from the
		// IRC listener to the EventSub listener.
		if platform == oauth.PlatformTwitch {
			user, err := h.shortCircuitStore.GetByID(c.Request.Context(), userIDStr)
			if err != nil {
				if errors.Is(err, repository.ErrUserNotFound) {
					c.JSON(http.StatusUnauthorized, gin.H{"error": "User not found"})
					return
				}
				h.logger.Error("Failed to fetch user for Twitch add-source", zap.Error(err))
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
				return
			}

			// granted_scopes is not populated by GetByID (scanUser), so read it directly.
			// On error, treat as "no chat scope" and fall through to the OAuth flow.
			grantedScopes, scopeErr := h.shortCircuitStore.GetGrantedScopes(c.Request.Context(), userIDStr)
			if scopeErr != nil {
				h.logger.Warn("Failed to read granted scopes for Twitch add-source short-circuit",
					zap.String("user_id", userIDStr), zap.Error(scopeErr))
			}
			hasChatScope := containsScope(grantedScopes, "user:read:chat")

			shortCircuitOK := user.TwitchID != nil && *user.TwitchID != "" && user.AuthProvider == string(oauth.PlatformTwitch) && hasChatScope
			var validation oauth.TokenValidation
			if shortCircuitOK {
				twitchProvider, ok := provider.(*oauth.TwitchOAuth)
				if !ok {
					h.logger.Error("Failed to get Twitch provider")
					c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
					return
				}

				// Check if token is expired and refresh if needed. This MUST happen
				// before the live-scope validation below: /oauth2/validate answers 401
				// for an *expired* token too, not only a revoked one, so validating a
				// stale token first would treat a refreshable grant as revoked. Refresh
				// grants never widen scopes, so the fresh token carries the same grant.
				if time.Now().After(user.TokenExpiresAt) {
					h.logger.Info("Token expired, refreshing before adding source",
						zap.String("user_id", user.ID),
						zap.Time("expired_at", user.TokenExpiresAt),
					)

					newToken, err := twitchProvider.RefreshToken(c.Request.Context(), user.RefreshToken)
					if err != nil {
						h.logger.Error("Failed to refresh expired token",
							zap.String("user_id", user.ID),
							zap.Error(err),
						)
						// Token refresh failed - force OAuth flow instead of short-circuit
						c.JSON(http.StatusUnauthorized, gin.H{
							"error":         "OAuth token expired and refresh failed",
							"requires_auth": true,
						})
						return
					}

					// Update user with new token
					user.AccessToken = newToken.AccessToken
					user.RefreshToken = newToken.RefreshToken
					user.TokenExpiresAt = newToken.Expiry

					if err := h.shortCircuitStore.UpdateTokens(c.Request.Context(), user.ID, newToken.AccessToken, newToken.RefreshToken, newToken.Expiry); err != nil {
						h.logger.Error("Failed to save refreshed token",
							zap.String("user_id", user.ID),
							zap.Error(err),
						)
						// Continue anyway - we have the token in memory
					}

					h.logger.Info("Successfully refreshed expired token",
						zap.String("user_id", user.ID),
						zap.Time("new_expiry", newToken.Expiry),
					)
				}

				// The stored granted_scopes is a record of the last consent, not a live
				// fact: Twitch revokes grants (user disconnects the app, Twitch-side
				// revocation) without telling us, and users.granted_scopes keeps listing
				// scopes the token no longer carries. That made this short-circuit reuse
				// a dead token forever — the streamer's "re-add the source" never showed a
				// consent screen and could never recover their chat (prod incident:
				// overlay 36847b00, chat silent for days). Ask Twitch what the token can
				// actually do; only short-circuit on a validated live grant.
				var valid bool
				var validateErr error
				validation, valid, validateErr = twitchProvider.ValidateToken(c.Request.Context(), user.AccessToken)
				if validateErr != nil {
					// Transient failure to verify — do not silently reuse stale
					// credentials; fall through to the consent flow, which either
					// re-establishes the grant or fails loudly.
					h.logger.Warn("Cannot verify Twitch token before add-source short-circuit; falling through to OAuth flow",
						zap.String("user_id", user.ID),
						zap.Error(validateErr),
					)
					shortCircuitOK = false
				} else if !valid || !containsScope(validation.Scopes, "user:read:chat") {
					h.logger.Info("Twitch token no longer carries the chat scopes; falling through to OAuth flow",
						zap.String("user_id", user.ID),
						zap.Bool("token_valid", valid),
					)
					// The stored scope record is stale — clear it so every other
					// scope-gated decision (partition predicate, eventsub gating, this
					// short-circuit) stops believing the dead grant until re-consent.
					if clearErr := h.shortCircuitStore.UpdateGrantedScopes(c.Request.Context(), user.ID, validation.Scopes); clearErr != nil {
						h.logger.Warn("Failed to clear stale granted scopes",
							zap.String("user_id", user.ID),
							zap.Error(clearErr),
						)
					}
					shortCircuitOK = false
				}
			}

			if shortCircuitOK {
				authHeader := strings.TrimSpace(c.GetHeader("Authorization"))
				jwtToken := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer"))
				if jwtToken == "" {
					c.JSON(http.StatusUnauthorized, gin.H{"error": "Missing authorization token"})
					return
				}

				platformUser := twitchShortcutSourceUser(user, validation)

				// The validation above is the only moment this flow learns the streamer's
				// current login, so a rename is saved here too: every later flow that reads
				// users.username (this short-circuit's own fallback, support lookups) would
				// otherwise keep serving the dead login. A failure to save is not worth
				// refusing the source over — the source carries the right login regardless.
				if renamed := platformUser.Login; renamed != "" && renamed != user.Username {
					previousUsername := user.Username
					user.Username = renamed
					if err := updateRenamedUser(c.Request.Context(), h.shortCircuitStore, user, previousUsername, h.logger); err != nil {
						h.logger.Warn("Failed to save renamed Twitch login",
							zap.String("user_id", user.ID),
							zap.String("old_username", previousUsername),
							zap.String("new_username", renamed),
							zap.Error(err),
						)
					}
				}

				if err := h.addSourceToOverlay(c.Request.Context(), user.ID, overlayID, platform, platformUser, nil, jwtToken); err != nil {
					h.logger.Error("Failed to add Twitch source via existing session",
						zap.String("user_id", user.ID),
						zap.String("overlay_id", overlayID),
						zap.Error(err),
					)
					c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to add source"})
					return
				}

				h.logger.Info("Added Twitch source without OAuth reflow",
					zap.String("user_id", user.ID),
					zap.String("overlay_id", overlayID),
				)

				c.JSON(http.StatusOK, gin.H{
					"source_added":                string(platform),
					"reused_existing_credentials": true,
				})
				return
			}
		}

		// Generate random CSRF token
		csrfToken, err := generateRandomString(32)
		if err != nil {
			h.logger.Error("Failed to generate CSRF token", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		// Create add-source state with current user_id for account linking.
		// Origin handling: see HandleLogin.
		origin := requestFrontendOrigin(c)
		provider = providerForOrigin(provider, platform, origin)
		oauthState := oauth.NewAddSourceState(csrfToken, overlayID, userIDStr)
		oauthState.Origin = origin
		if err := oauthState.Validate(); err != nil {
			h.logger.Error("Invalid OAuth state", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		stateStr, err := oauthState.Encode()
		if err != nil {
			h.logger.Error("Failed to encode state", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		// Add-source requests the EventSub chat scopes (withChatScopes=true) so a
		// streamer authorizing their own channel can be read via EventSub.
		authURL, err := h.generateAuthURL(c.Request.Context(), provider, platform, stateStr, csrfToken, true)
		if err != nil {
			h.logger.Error("Failed to generate auth URL", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		// Store state data in Redis with platform prefix
		stateKey := fmt.Sprintf("oauth_state:%s:%s", platform, csrfToken)
		err = h.redis.Set(c.Request.Context(), stateKey, stateStr, 30*time.Minute).Err()
		if err != nil {
			h.logger.Error("Failed to store state", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		h.logger.Info("Generated add-source OAuth URL",
			zap.String("platform", string(platform)),
			zap.String("overlay_id", overlayID),
		)

		c.JSON(http.StatusOK, gin.H{"auth_url": authURL})
	}
}

// HandleEnableModeration initiates the opt-in moderation re-consent flow (ADR-0017).
// Unlike login/add-source it requests the platform moderation scopes for exactly the
// actions the streamer is enabling (?actions=delete,ban) — minimized to those actions —
// on TOP of the scopes already granted, so the issued token is a SUPERSET of the stored
// grant and never trips the downgrade guard. It reuses the add-source state + callback,
// so overlay linking and token/scope persistence (incl. the linked-token path for
// YouTube/Kick-login accounts) need no changes. Supports Twitch and Kick; Kick uses
// PKCE, so its consent URL also stashes a code verifier for the shared callback.
func (h *PlatformAuthHandlerV2) HandleEnableModeration(platform oauth.Platform) gin.HandlerFunc {
	return func(c *gin.Context) {
		provider, exists := h.providers[platform]
		if !exists {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Platform %s not supported", platform)})
			return
		}
		overlayID := c.Param("overlay_id")
		if overlayID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "overlay_id is required"})
			return
		}

		userID, exists := c.Get("user_id")
		if !exists {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized - please log in first"})
			return
		}
		userIDStr, ok := userID.(string)
		if !ok || userIDStr == "" {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid user context"})
			return
		}

		// Minimal scopes for exactly the actions being enabled, mapped per platform.
		// Twitch splits delete vs ban/timeout/unban; Kick likewise splits delete
		// (moderation:chat_message:manage) from ban/timeout/unban (moderation:ban).
		// Unsupported platforms are rejected.
		actions := splitActions(c.Query("actions"))
		var modScopes []string
		var sendScope string
		switch provider.(type) {
		case *oauth.TwitchOAuth:
			modScopes = oauth.ModerationScopesForActions(actions)
			sendScope = oauth.TwitchSendScope
		case *oauth.KickOAuth:
			modScopes = oauth.KickModerationScopesForActions(actions)
			sendScope = oauth.KickSendScope
		case *oauth.YouTubeOAuth:
			modScopes = oauth.YouTubeModerationScopesForActions(actions)
			// YouTube's force-ssl grant (requested for the ban action) already
			// authorizes live-chat send, so there is no separate send scope.
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("moderation is not supported for %s", platform)})
			return
		}
		if len(modScopes) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "no valid moderation actions; expected ?actions=delete,timeout,ban,unban,engagement,modlog,clip,bot,ads,channel_info"})
			return
		}
		// This opt-in is the unified "advanced controls" consent: a single re-consent
		// grants moderation AND chat sending (the monitor view's send bar). Always fold
		// in the platform's send scope so the issued token covers both at once.
		if sendScope != "" {
			modScopes = append(modScopes, sendScope)
		}

		// Union with the scopes already granted FOR THIS PLATFORM so the new token is a
		// SUPERSET; the downgrade guard then preserves (never clobbers) the chat /
		// prior-mod grants. Reading platform-scoped (not the cross-platform users row) is
		// essential for LINKED accounts: a YouTube-login streamer enabling Twitch
		// moderation must not get their YouTube scopes injected into the Twitch consent
		// URL (the provider would reject the unknown scopes).
		existingScopes, scopeErr := h.userRepo.GetPlatformGrantedScopes(c.Request.Context(), userIDStr, string(platform))
		if scopeErr != nil {
			h.logger.Warn("Failed to read platform granted scopes for moderation re-consent; requesting action scopes only",
				zap.String("user_id", userIDStr), zap.String("platform", string(platform)), zap.Error(scopeErr))
		}
		extra := unionScopes(existingScopes, modScopes)

		csrfToken, err := generateRandomString(32)
		if err != nil {
			h.logger.Error("Failed to generate CSRF token", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		origin := requestFrontendOrigin(c)
		provider = providerForOrigin(provider, platform, origin)
		oauthState := oauth.NewModerationState(csrfToken, overlayID, userIDStr)
		oauthState.Origin = origin
		// The chat commands editor asks for clips:edit here and wants the user back on it,
		// not on the overlay monitor (ADR-0079). Validate keeps this to one known path.
		if c.Query("return") == "commands" {
			oauthState.ReturnPath = oauth.ChatCommandsReturnPath
		}
		if err := oauthState.Validate(); err != nil {
			h.logger.Error("Invalid OAuth state", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}
		stateStr, err := oauthState.Encode()
		if err != nil {
			h.logger.Error("Failed to encode state", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		// Build the consent URL per platform. Kick uses PKCE, so its verifier is stored
		// in Redis under the same key the add-source callback reads — the re-consent
		// reuses the add-source state + callback for token/scope persistence.
		var authURL string
		switch p := provider.(type) {
		case *oauth.TwitchOAuth:
			authURL = p.GetAuthURLWithScopes(stateStr, extra)
		case *oauth.YouTubeOAuth:
			authURL = p.GetAuthURLWithScopes(stateStr, extra)
		case *oauth.KickOAuth:
			var codeVerifier string
			authURL, codeVerifier = p.GetAuthURLWithScopesPKCE(stateStr, extra)
			verifierKey := fmt.Sprintf("oauth_verifier:%s:%s", platform, csrfToken)
			if err := h.redis.Set(c.Request.Context(), verifierKey, codeVerifier, 30*time.Minute).Err(); err != nil {
				h.logger.Error("Failed to store PKCE verifier", zap.Error(err))
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
				return
			}
		}

		stateKey := fmt.Sprintf("oauth_state:%s:%s", platform, csrfToken)
		if err := h.redis.Set(c.Request.Context(), stateKey, stateStr, 30*time.Minute).Err(); err != nil {
			h.logger.Error("Failed to store state", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
			return
		}

		h.logger.Info("Generated moderation re-consent OAuth URL",
			zap.String("platform", string(platform)),
			zap.String("overlay_id", overlayID),
			zap.Strings("mod_scopes", modScopes),
		)
		c.JSON(http.StatusOK, gin.H{"auth_url": authURL})
	}
}

// splitActions parses a comma-separated ?actions= value into trimmed, non-empty items.
func splitActions(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// unionScopes returns the deduped union of two scope lists, preserving order (a, then b).
func unionScopes(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			if s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// generateAuthURL generates the OAuth authorization URL with PKCE support for Kick.
//
// withChatScopes is set by the Twitch add-source flow to additionally request the
// EventSub chat scopes (TwitchChatScopes); the login flow passes false so logins
// keep the minimal scope set.
func (h *PlatformAuthHandlerV2) generateAuthURL(
	ctx context.Context,
	provider oauth.OAuthProvider,
	platform oauth.Platform,
	stateStr string,
	csrfToken string,
	withChatScopes bool,
) (string, error) {
	var authURL string

	// Handle PKCE for Kick, Twitch, and YouTube (audit L4)
	switch platform {
	case oauth.PlatformKick:
		kickProvider, ok := provider.(*oauth.KickOAuth)
		if !ok {
			return "", fmt.Errorf("kick provider type assertion failed")
		}

		// Generate auth URL with PKCE. The add-source flow additionally requests
		// channel:read so the callback can resolve the streamer's real channel
		// slug; login keeps the minimal user:read set (see GetAuthURLWithChannelScopePKCE).
		var codeVerifier string
		if withChatScopes {
			authURL, codeVerifier = kickProvider.GetAuthURLWithChannelScopePKCE(stateStr)
		} else {
			authURL, codeVerifier = kickProvider.GetAuthURLWithPKCE(stateStr)
		}

		// Store code verifier in Redis for later use during token exchange
		verifierKey := fmt.Sprintf("oauth_verifier:%s:%s", platform, csrfToken)
		err := h.redis.Set(ctx, verifierKey, codeVerifier, 30*time.Minute).Err()
		if err != nil {
			return "", fmt.Errorf("failed to store code verifier: %w", err)
		}

	case oauth.PlatformTwitch:
		twitchProvider, ok := provider.(*oauth.TwitchOAuth)
		if !ok {
			return "", fmt.Errorf("twitch provider type assertion failed")
		}
		if withChatScopes {
			authURL = twitchProvider.GetAuthURLWithChatScopes(stateStr)
		} else {
			// Use PKCE for Twitch login (audit L4)
			var codeVerifier string
			authURL, codeVerifier = twitchProvider.GetAuthURLWithPKCE(stateStr)
			verifierKey := fmt.Sprintf("oauth_verifier:%s:%s", platform, csrfToken)
			if err := h.redis.Set(ctx, verifierKey, codeVerifier, 30*time.Minute).Err(); err != nil {
				return "", fmt.Errorf("failed to store PKCE verifier: %w", err)
			}
		}

	case oauth.PlatformYouTube:
		ytProvider, ok := provider.(*oauth.YouTubeOAuth)
		if !ok {
			return "", fmt.Errorf("youtube provider type assertion failed")
		}
		// Use PKCE for YouTube (audit L4)
		var codeVerifier string
		authURL, codeVerifier = ytProvider.GetAuthURLWithPKCE(stateStr)
		verifierKey := fmt.Sprintf("oauth_verifier:%s:%s", platform, csrfToken)
		if err := h.redis.Set(ctx, verifierKey, codeVerifier, 30*time.Minute).Err(); err != nil {
			return "", fmt.Errorf("failed to store PKCE verifier: %w", err)
		}

	default:
		authURL = provider.GetAuthURL(stateStr)
	}

	return authURL, nil
}

// containsScope reports whether scopes contains want.
func containsScope(scopes []string, want string) bool {
	for _, s := range scopes {
		if s == want {
			return true
		}
	}
	return false
}

// grantedYouTubeChannelAccess reports whether the granted scopes include the
// youtube.readonly scope required to resolve a streamer's channel
// (channels?mine=true) when adding a YouTube source. Google's granular consent
// screen lets a user approve the profile scope while declining youtube.readonly;
// when that happens the add-source flow cannot resolve a channel and must prompt
// the user to re-approve rather than failing with an opaque 500.
func grantedYouTubeChannelAccess(grantedScopes []string) bool {
	return containsScope(grantedScopes, oauth.YouTubeReadonlyScope)
}

// HandleCallback handles the OAuth callback for any platform
func (h *PlatformAuthHandlerV2) HandleCallback(platform oauth.Platform) gin.HandlerFunc {
	return func(c *gin.Context) {
		provider, exists := h.providers[platform]
		if !exists {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Platform %s not supported", platform)})
			return
		}

		code := c.Query("code")
		state := c.Query("state")

		if code == "" || state == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Missing code or state"})
			return
		}

		// Decode state to get action and context
		oauthState, err := oauth.DecodeOAuthState(state)
		if err != nil {
			h.logger.Warn("Failed to decode state",
				zap.String("platform", string(platform)),
				zap.Error(err),
			)
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid state format"})
			return
		}

		if err := oauthState.Validate(); err != nil {
			h.logger.Warn("Invalid state",
				zap.String("platform", string(platform)),
				zap.Error(err),
			)
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid state"})
			return
		}

		// Verify state in Redis (atomic Get+Del to prevent TOCTOU, audit L5)
		stateKey := fmt.Sprintf("oauth_state:%s:%s", platform, oauthState.CSRFToken)
		storedState, err := h.redis.GetDel(c.Request.Context(), stateKey).Result()
		if err != nil {
			// Check for idempotency tombstone — handles double-callbacks from iOS Safari
			// or Google issuing multiple auth codes for the same consent session.
			// The tombstone stores the original redirect URL for 60 seconds after state consumption.
			usedKey := fmt.Sprintf("oauth_state:%s:used:%s", platform, oauthState.CSRFToken)
			if usedRedirectURL, tombErr := h.redis.Get(c.Request.Context(), usedKey).Result(); tombErr == nil {
				h.logger.Info("Idempotent OAuth callback replay — replaying original redirect",
					zap.String("platform", string(platform)),
					zap.String("csrf_token_hash", hashTokenForLog(oauthState.CSRFToken)),
				)
				c.Redirect(http.StatusFound, usedRedirectURL)
				return
			}
			h.logger.Warn("Invalid or expired state",
				zap.String("platform", string(platform)),
				zap.String("csrf_token_hash", hashTokenForLog(oauthState.CSRFToken)),
			)
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid or expired state"})
			return
		}

		// Verify the stored state matches
		if storedState != state {
			h.logger.Warn("State mismatch",
				zap.String("platform", string(platform)),
			)
			c.JSON(http.StatusBadRequest, gin.H{"error": "State mismatch"})
			return
		}

		// State was already deleted atomically by GetDel (audit L5).

		// The origin is trusted: the query state byte-matched the server-stored
		// copy, and stateOrigin re-checks the allowlist before use.
		origin := stateOrigin(oauthState)
		provider = providerForOrigin(provider, platform, origin)

		// Exchange code for token (handle PKCE for Kick)
		token, err := h.exchangeCodeForToken(c.Request.Context(), provider, platform, code, oauthState.CSRFToken)
		if err != nil {
			h.logger.Error("Failed to exchange code",
				zap.String("platform", string(platform)),
				zap.Error(err),
			)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to exchange code"})
			return
		}

		// Get user info
		platformUser, err := provider.GetUserInfo(c.Request.Context(), token.AccessToken)
		if err != nil {
			h.logger.Error("Failed to get user info",
				zap.String("platform", string(platform)),
				zap.Error(err),
			)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to get user info"})
			return
		}

		// Check if platform ID is banned (prevent multi-account abuse)
		platformBanned, err := h.userRepo.IsPlatformIDBanned(c.Request.Context(), string(platform), platformUser.GetID())
		if err != nil {
			h.logger.Error("Failed to check platform ban",
				zap.String("platform", string(platform)),
				zap.Error(err),
			)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Authentication failed"})
			return
		}
		if platformBanned {
			h.logger.Warn("Banned platform ID attempted login",
				zap.String("platform", string(platform)),
				zap.String("platform_id", platformUser.GetID()),
			)
			h.redirectWithTombstone(c, platform, oauthState.CSRFToken, fmt.Sprintf("%s/auth/banned", origin))
			return
		}

		var youtubeChannel *oauth.YouTubeChannelInfo
		var sourceDetails *OverlaySourceDetails
		var facebookPage *oauth.FacebookPage
		var instagramAccount *oauth.InstagramAccount

		if platform == oauth.PlatformYouTube {
			youtubeProvider, ok := provider.(*oauth.YouTubeOAuth)
			if !ok {
				h.logger.Error("YouTube provider assertion failed")
				c.JSON(http.StatusInternalServerError, gin.H{"error": "YouTube provider misconfigured"})
				return
			}

			// Only fetch channel info when adding a source, not during login
			// This saves YouTube API quota and allows login without a channel
			if oauthState.IsAddSource() {
				// Google's granular consent lets a user approve the profile scope while
				// declining youtube.readonly. Without it GetPrimaryChannel 403s and the
				// source can't be created — redirect with an actionable error instead of
				// an opaque 500 so the streamer knows to re-approve the YouTube
				// permission. (prod outage: streamers stuck on a broken callback page)
				if !grantedYouTubeChannelAccess(oauth.ExtractGrantedScopes(token)) {
					h.logger.Warn("YouTube add-source missing youtube.readonly; user declined channel access on consent screen",
						zap.String("platform_user_id", platformUser.GetID()),
						zap.String("overlay_id", oauthState.OverlayID))
					h.redirectWithTombstone(c, platform, oauthState.CSRFToken,
						h.youtubeAddSourceErrorURL(oauthState, "youtube_permission_required"))
					return
				}

				channelInfo, channelErr := youtubeProvider.GetPrimaryChannel(c.Request.Context(), token.AccessToken)
				if channelErr != nil {
					h.logger.Error("Failed to resolve YouTube channel for add-source",
						zap.Error(channelErr),
						zap.String("platform_user_id", platformUser.GetID()))
					// Scope was granted but the channel still couldn't be resolved (no
					// channel on the Google account, or a transient API error). Redirect
					// with an actionable error rather than returning a raw 500.
					h.redirectWithTombstone(c, platform, oauthState.CSRFToken,
						h.youtubeAddSourceErrorURL(oauthState, "youtube_no_channel"))
					return
				}
				youtubeChannel = channelInfo
				sourceDetails = &OverlaySourceDetails{
					ChannelID:     channelInfo.ChannelID,
					ChannelName:   channelInfo.Title,
					ChannelHandle: channelInfo.Handle,
				}
			} else {
				// For login flow, skip channel resolution to save quota
				h.logger.Info("Skipping YouTube channel resolution during login (will fetch when adding source)",
					zap.String("platform_user_id", platformUser.GetID()))
			}
		}

		if platform == oauth.PlatformFacebook {
			facebookProvider, ok := provider.(*oauth.FacebookOAuth)
			if !ok {
				h.logger.Error("Facebook provider assertion failed")
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Facebook provider misconfigured"})
				return
			}

			// The Page (id, name, non-expiring page token) is resolved at both
			// login and add-source: it IS the source identity, and storing the
			// token at callback time is what keeps the later add-source path
			// from acting on a half-initialized credential.
			page, pageErr := facebookProvider.GetPrimaryPage(c.Request.Context(), token.AccessToken)
			if pageErr != nil {
				h.logger.Warn("Failed to resolve Facebook page (non-fatal, skipping token store)",
					zap.String("platform_user_id", platformUser.GetID()),
					zap.Error(pageErr))
				facebookPage = nil
			} else {
				facebookPage = page
				if oauthState.IsAddSource() {
					sourceDetails = &OverlaySourceDetails{
						ChannelID:   page.ID,
						ChannelName: page.Name,
					}
				}
			}
		}

		if platform == oauth.PlatformInstagram {
			instagramProvider, ok := provider.(*oauth.InstagramOAuth)
			if !ok {
				h.logger.Error("Instagram provider assertion failed")
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Instagram provider misconfigured"})
				return
			}

			// The IG professional account (id, username) and the Page token
			// are resolved at both login and add-source, mirroring Facebook:
			// the IG user id IS the source identity, and storing the token at
			// callback time keeps the later add-source path from acting on a
			// half-initialized credential.
			account, accountErr := instagramProvider.GetStreamersInstagramAccount(c.Request.Context(), token.AccessToken)
			if accountErr != nil {
				h.logger.Warn("Failed to resolve Instagram account (non-fatal, skipping token store)",
					zap.String("platform_user_id", platformUser.GetID()),
					zap.Error(accountErr))
				instagramAccount = nil
			} else {
				instagramAccount = account
				if oauthState.IsAddSource() {
					sourceDetails = &OverlaySourceDetails{
						ChannelID:   account.IGUserID,
						ChannelName: account.IGUsername,
					}
				}
			}
		}

		// Kick add-source: resolve the streamer's actual channel slug (GET /public/v1/channels).
		// The /public/v1/users `name` field is the account DISPLAY name, which the kick-listener
		// cannot look up — it queries channels BY SLUG (GET /api/v2/channels/{channel_id}) —
		// so storing the display name made every sync 404 and auto-deactivate the
		// source (prod incident: overlay 36847b00). Only the add-source consent carries
		// channel:read (GetAuthURLWithChannelScopePKCE), so login never reaches this call.
		if platform == oauth.PlatformKick && oauthState.IsAddSource() {
			kickProvider, ok := provider.(*oauth.KickOAuth)
			if !ok {
				h.logger.Error("Kick provider assertion failed")
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Kick provider misconfigured"})
				return
			}
			sourceDetails = h.resolveKickSourceDetails(c.Request.Context(), kickProvider, token.AccessToken, platformUser.GetID())
		}

		// Delegated-moderator consent (ADR-0048) is handled here and returns, BEFORE any of
		// the login / account-link / add-source machinery below.
		//
		// It must not run any of it: the moderator is already signed in (so no account is
		// created or linked), their login credential and granted_scopes must stay untouched
		// (so the scope-downgrade guard is never involved), and above all it must not reach
		// addSourceToOverlay — which the add-source-shaped moderation state does, and which
		// overlay-manager 404s for a non-owner.
		if oauthState.IsModConsent() {
			h.completeModConsent(c, platform, oauthState, platformUser, token)
			return
		}

		// Chat-bot consent (ADR-0081) is handled here and returns, BEFORE any of the
		// login / account-link / add-source machinery below, for the same reasons
		// mod-consent is: the consenting account is a bot, not a session — no
		// account may be created or linked, the consenter's login grant is never
		// touched, and the row lands in chat_bot_accounts.
		if oauthState.IsBotConnect() {
			h.completeBotConnect(c, platform, oauthState, provider, platformUser, token)
			return
		}

		// Get or create user based on platform and context
		var user *models.User
		var jwtToken string

		if oauthState.IsAddSource() && oauthState.UserID != "" {
			// Account linking: link new platform to existing user
			user, err = h.linkPlatformToUser(c.Request.Context(), oauthState.UserID, platform, platformUser, token)
			if err != nil {
				h.logger.Error("Failed to link platform to user",
					zap.String("platform", string(platform)),
					zap.String("user_id", oauthState.UserID),
					zap.Error(err),
				)
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to link account"})
				return
			}

			// Generate JWT for the existing user
			jwtToken, err = auth.GenerateTokenWithKid(h.userKeyChain.LatestKid(), user.ID, user.Username, string(h.userKeyChain.LatestSecret()), h.jwtExpiry, user.IsAdmin)
			if err != nil {
				h.logger.Error("Failed to generate JWT", zap.Error(err))
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate token"})
				return
			}

			h.logger.Info("Linked platform to existing user",
				zap.String("platform", string(platform)),
				zap.String("user_id", user.ID),
				zap.String("platform_user_id", platformUser.GetID()),
			)
		} else {
			// Regular login: get or create user
			user, err = h.getOrCreateUser(c.Request.Context(), platform, platformUser, token, youtubeChannel)
			if err != nil {
				var dupErr *ErrDuplicateAccount
				if errors.As(err, &dupErr) {
					if dupErr.Code == "username_taken" {
						h.logger.Warn("Login refused: another account already uses the handle as its username",
							zap.String("platform", string(platform)),
							zap.String("handle", dupErr.ExistingUsername),
						)
					} else {
						h.logger.Warn("Duplicate account registration blocked",
							zap.String("platform", string(platform)),
							zap.String("existing_username", dupErr.ExistingUsername),
						)
					}
					redirectURL := origin + "/auth/callback?" + url.Values{
						"error":             {dupErr.Code},
						"existing_username": {dupErr.ExistingUsername},
						"platform":          {dupErr.Platform},
					}.Encode()
					h.redirectWithTombstone(c, platform, oauthState.CSRFToken, redirectURL)
					return
				}
				h.logger.Error("Failed to get or create user",
					zap.String("platform", string(platform)),
					zap.Error(err),
				)
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to process user"})
				return
			}

			// Generate JWT
			jwtToken, err = auth.GenerateTokenWithKid(h.userKeyChain.LatestKid(), user.ID, user.Username, string(h.userKeyChain.LatestSecret()), h.jwtExpiry, user.IsAdmin)
			if err != nil {
				h.logger.Error("Failed to generate JWT", zap.Error(err))
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate token"})
				return
			}
		}

		// Handle different actions
		if oauthState.IsAddSource() {
			// Add source to overlay
			err = h.addSourceToOverlay(c.Request.Context(), user.ID, oauthState.OverlayID, platform, platformUser, sourceDetails, jwtToken)
			if err != nil {
				h.logger.Error("Failed to add source to overlay",
					zap.String("platform", string(platform)),
					zap.String("overlay_id", oauthState.OverlayID),
					zap.Error(err),
				)
				// Redirect with error. Moderation re-consent returns to the overlay
				// monitor it was launched from, not the overlay settings page.
				errRedirect := fmt.Sprintf("%s/overlays/%s?error=failed_to_add_source", origin, oauthState.OverlayID)
				if oauthState.IsModeration() {
					errRedirect = fmt.Sprintf("%s/overlay/%s/view?error=moderation_setup_failed", origin, oauthState.OverlayID)
					if oauthState.ReturnPath != "" {
						errRedirect = origin + oauthState.ReturnPath + "?error=moderation_setup_failed"
					}
				}
				h.redirectWithTombstone(c, platform, oauthState.CSRFToken, errRedirect)
				return
			}

			// Redirect through auth callback to preserve authentication, then to the
			// originating page. Moderation re-consent returns to the overlay monitor
			// (/overlay/{id}/view) where the streamer enabled it; a real source-add
			// returns to overlay settings (ADR-0017).
			redirectTo := fmt.Sprintf("/overlays/%s", oauthState.OverlayID)
			if oauthState.IsModeration() {
				redirectTo = fmt.Sprintf("/overlay/%s/view", oauthState.OverlayID)
				if oauthState.ReturnPath != "" {
					redirectTo = oauthState.ReturnPath
				}
			}
			// Store tokens via short-lived auth code (audit M1 — no token in URL fragment).
			payload := StreamerAuthPayload{
				AccessToken:  jwtToken,
				RefreshToken: token.RefreshToken,
				ExpiresIn:    int64(h.jwtExpiry.Seconds()),
				TokenType:    "Bearer",
				RedirectTo:   redirectTo,
				User: &StreamerAuthUser{
					ID:          user.ID,
					Username:    user.Username,
					DisplayName: user.DisplayName,
					IsAdmin:     user.IsAdmin,
				},
			}
			if oauthState.IsModeration() {
				payload.ModerationEnabled = string(platform)
			} else {
				payload.SourceAdded = string(platform)
			}
			code, err := storeStreamerAuthCode(c.Request.Context(), h.redis, payload)
			if err != nil {
				h.logger.Error("Failed to store streamer auth code", zap.Error(err))
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate redirect"})
				return
			}
			redirectURL := fmt.Sprintf("%s/auth/callback?code=%s", origin, code)

			h.logger.Info("Source added successfully via OAuth",
				zap.String("platform", string(platform)),
				zap.String("user_id", user.ID),
				zap.String("overlay_id", oauthState.OverlayID),
			)

			h.redirectWithTombstone(c, platform, oauthState.CSRFToken, redirectURL)
		} else {
			// Regular login - redirect with short-lived auth code (audit M1).
			code, err := storeStreamerAuthCode(c.Request.Context(), h.redis, StreamerAuthPayload{
				AccessToken:  jwtToken,
				RefreshToken: token.RefreshToken,
				ExpiresIn:    int64(h.jwtExpiry.Seconds()),
				TokenType:    "Bearer",
				User: &StreamerAuthUser{
					ID:          user.ID,
					Username:    user.Username,
					DisplayName: user.DisplayName,
					IsAdmin:     user.IsAdmin,
				},
			})
			if err != nil {
				h.logger.Error("Failed to store streamer auth code", zap.Error(err))
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate redirect"})
				return
			}
			redirectURL := fmt.Sprintf("%s/auth/callback?code=%s", origin, code)

			h.logger.Info("User authenticated successfully",
				zap.String("platform", string(platform)),
				zap.String("user_id", user.ID),
				zap.String("username", user.Username),
			)

			h.redirectWithTombstone(c, platform, oauthState.CSRFToken, redirectURL)
		}

		if platform == oauth.PlatformFacebook && facebookPage != nil {
			// ADR-0060: the page token from a long-lived user token does not
			// expire, so this is the whole credential lifecycle: stored here,
			// replaced on every re-consent, invalidated only by the streamer
			// disconnecting or revoking the app.
			if err := h.userRepo.StoreFacebookPageToken(c.Request.Context(),
				user.ID, facebookPage.ID, facebookPage.Name, facebookPage.AccessToken,
				oauth.ExtractGrantedScopes(token)); err != nil {
				h.logger.Warn("Failed to store Facebook page token",
					zap.String("user_id", user.ID),
					zap.String("page_id", facebookPage.ID),
					zap.Error(err),
				)
			}
		}

		if platform == oauth.PlatformInstagram && instagramAccount != nil {
			// The Page token from a long-lived user token does not expire
			// (same chain as Facebook, ADR-0060): stored here, replaced on
			// every re-consent, invalidated only by the streamer disconnecting
			// or revoking the app. The long-lived USER token behind it has its
			// ~60-day expiry recorded only in the users row via the normal
			// login write; the listener credential itself never expires.
			if err := h.userRepo.StoreInstagramToken(c.Request.Context(),
				user.ID, instagramAccount.IGUserID, instagramAccount.IGUsername,
				instagramAccount.AccessToken, nil,
				oauth.ExtractGrantedScopes(token)); err != nil {
				h.logger.Warn("Failed to store Instagram token",
					zap.String("user_id", user.ID),
					zap.String("ig_user_id", instagramAccount.IGUserID),
					zap.Error(err),
				)
			}
		}

		if platform == oauth.PlatformYouTube && youtubeChannel != nil {
			// granted_scopes carries the opt-in youtube.force-ssl grant (ADR-0017) for
			// the moderation service; merged (not replaced) so a plain add-source never
			// drops a prior moderation grant.
			if err := h.userRepo.StoreYouTubeToken(c.Request.Context(), user.ID, youtubeChannel.ChannelID, token, oauth.ExtractGrantedScopes(token)); err != nil {
				h.logger.Warn("Failed to store YouTube tokens for listener",
					zap.String("user_id", user.ID),
					zap.String("channel_id", youtubeChannel.ChannelID),
					zap.Error(err),
				)
			}
		}

		// Persist linked Kick credentials for non-Kick-login accounts so they can
		// moderate their connected Kick channel (ADR-0017). Mirrors the linked Twitch
		// path: a Kick-login account keeps its grant on the users row (linkPlatformToUser
		// reflow), so storing it here too would have token-refresh racing two copies of
		// the same rotating refresh token. The row carries the numeric broadcaster id
		// (platformUser.GetID()) the Kick moderation API keys on, keyed by the slug.
		if shouldStoreLinkedKickCredentials(user.AuthProvider, platform, oauthState.IsAddSource()) {
			scopes := oauth.ExtractGrantedScopes(token)
			kickChannel := kickCredentialChannel(sourceDetails, platformUser)
			if err := h.userRepo.StoreKickToken(c.Request.Context(),
				user.ID, kickChannel, platformUser.GetID(), token, scopes); err != nil {
				h.logger.Warn("Failed to store linked Kick credentials",
					zap.String("user_id", user.ID),
					zap.String("kick_slug", kickChannel),
					zap.Error(err),
				)
			} else {
				h.logger.Info("Stored linked Kick credentials",
					zap.String("user_id", user.ID),
					zap.String("kick_slug", kickChannel),
					zap.Strings("scopes", scopes),
				)
			}
		}

		// Persist linked Twitch credentials for non-Twitch-login accounts so
		// their channel can flip to the EventSub listener (ADR-0016). The
		// partition predicate and the EventSub listener match this table by
		// twitch_login; token-refresh-service keeps it fresh.
		if shouldStoreLinkedTwitchCredentials(user.AuthProvider, platform, oauthState.IsAddSource()) {
			scopes := oauth.ExtractGrantedScopes(token)
			if err := h.userRepo.StoreTwitchToken(c.Request.Context(),
				user.ID, platformUser.GetID(), platformUser.GetUsername(), token, scopes); err != nil {
				h.logger.Warn("Failed to store linked Twitch credentials",
					zap.String("user_id", user.ID),
					zap.String("twitch_login", platformUser.GetUsername()),
					zap.Error(err),
				)
			} else {
				h.logger.Info("Stored linked Twitch credentials",
					zap.String("user_id", user.ID),
					zap.String("twitch_login", platformUser.GetUsername()),
					zap.Strings("scopes", scopes),
				)
			}
		}
	}
}

// exchangeCodeForToken exchanges the authorization code for an access token
func (h *PlatformAuthHandlerV2) exchangeCodeForToken(
	ctx context.Context,
	provider oauth.OAuthProvider,
	platform oauth.Platform,
	code string,
	csrfToken string,
) (*oauth2.Token, error) {
	// Platforms that use PKCE: Kick, Twitch (login), YouTube (audit L4)
	if platform == oauth.PlatformKick {
		kickProvider, ok := provider.(*oauth.KickOAuth)
		if !ok {
			return nil, fmt.Errorf("kick provider type assertion failed")
		}

		// Retrieve code verifier from Redis (atomic Get+Del, audit L5)
		verifierKey := fmt.Sprintf("oauth_verifier:%s:%s", platform, csrfToken)
		codeVerifier, err := h.redis.GetDel(ctx, verifierKey).Result()
		if err != nil {
			return nil, fmt.Errorf("failed to retrieve PKCE verifier: %w", err)
		}

		return kickProvider.ExchangeCodeWithPKCE(ctx, code, codeVerifier)
	}

	if platform == oauth.PlatformTwitch {
		twitchProvider, ok := provider.(*oauth.TwitchOAuth)
		if !ok {
			return nil, fmt.Errorf("twitch provider type assertion failed")
		}

		// Check for PKCE verifier (present for login flow, absent for chat-scopes flow)
		verifierKey := fmt.Sprintf("oauth_verifier:%s:%s", platform, csrfToken)
		codeVerifier, err := h.redis.GetDel(ctx, verifierKey).Result()
		if err == nil && codeVerifier != "" {
			return twitchProvider.ExchangeCodeWithVerifier(ctx, code, codeVerifier)
		}
		// No PKCE verifier stored — legitimate for the chat-scopes add-source flow,
		// but for a PKCE login it means the verifier expired before the callback
		// (audit #9/#22). Log so a verifier-miss is diagnosable instead of surfacing
		// only as an opaque "Failed to exchange code" 500.
		h.logger.Debug("No PKCE verifier found; using non-PKCE exchange",
			zap.String("platform", string(platform)))
		return twitchProvider.ExchangeCode(ctx, code)
	}

	if platform == oauth.PlatformYouTube {
		ytProvider, ok := provider.(*oauth.YouTubeOAuth)
		if !ok {
			return nil, fmt.Errorf("youtube provider type assertion failed")
		}

		// Retrieve PKCE verifier from Redis (atomic Get+Del, audit L5)
		verifierKey := fmt.Sprintf("oauth_verifier:%s:%s", platform, csrfToken)
		codeVerifier, err := h.redis.GetDel(ctx, verifierKey).Result()
		if err == nil && codeVerifier != "" {
			return ytProvider.ExchangeCodeWithVerifier(ctx, code, codeVerifier)
		}
		// No PKCE verifier stored — legitimate for the YouTube moderation re-consent
		// flow (GetAuthURLWithScopes stores none), but for a PKCE login it means the
		// verifier expired before the callback (audit #9/#22). Log for diagnosability.
		h.logger.Debug("No PKCE verifier found; using non-PKCE exchange",
			zap.String("platform", string(platform)))
		return ytProvider.ExchangeCode(ctx, code)
	}

	return provider.ExchangeCode(ctx, code)
}

// getOrCreateUser gets an existing user or creates a new one.
// youtubeChannel is optional (nil for non-YouTube platforms or when channel
// resolution was skipped during login). When present, its ChannelID is used
// for duplicate account detection against existing overlay sources.
func (h *PlatformAuthHandlerV2) getOrCreateUser(
	ctx context.Context,
	platform oauth.Platform,
	platformUser oauth.PlatformUserInfo,
	token *oauth2.Token,
	youtubeChannel *oauth.YouTubeChannelInfo,
) (*models.User, error) {
	var user *models.User
	var err error

	// Try to get existing user based on platform
	if platform == oauth.PlatformFacebook || platform == oauth.PlatformInstagram {
		user, err = h.userRepo.GetByMetaUserID(ctx, platformUser.GetID())
	} else {
		switch platform {
		case oauth.PlatformTwitch:
			user, err = h.userRepo.GetByTwitchID(ctx, platformUser.GetID())
		case oauth.PlatformYouTube:
			user, err = h.userRepo.GetByGoogleID(ctx, platformUser.GetID())
		case oauth.PlatformKick:
			user, err = h.userRepo.GetByKickID(ctx, platformUser.GetID())
		default:
			return nil, fmt.Errorf("unsupported platform: %s", platform)
		}
	}
	if err != nil {
		// Only "no such account" may lead to an insert. After any other failure the
		// account may well exist, so the login fails instead of creating a second one.
		if !errors.Is(err, repository.ErrUserNotFound) {
			return nil, fmt.Errorf("failed to look up user: %w", err)
		}

		// For YouTube login flow, channel info was skipped to save quota.
		// Now that we know this is a NEW user, fetch it for duplicate detection.
		if platform == oauth.PlatformYouTube && youtubeChannel == nil {
			if ytProvider, ok := h.providers[oauth.PlatformYouTube].(*oauth.YouTubeOAuth); ok {
				channelInfo, channelErr := ytProvider.GetPrimaryChannel(ctx, token.AccessToken)
				if channelErr != nil {
					h.logger.Info("Could not resolve YouTube channel for new user duplicate check",
						zap.Error(channelErr),
						zap.String("platform_user_id", platformUser.GetID()))
				} else {
					youtubeChannel = channelInfo
				}
			}
		}

		// User doesn't exist — before creating, check if a duplicate account
		// exists by looking for an overlay source with the same channel_id.
		// This catches the case where a streamer already registered via a
		// different platform and has the current platform configured as a source.
		if sourceChannelID := h.getSourceChannelID(platform, platformUser, youtubeChannel); sourceChannelID != "" {
			existingUsername, lookupErr := h.userRepo.FindExistingUserBySource(ctx, string(platform), sourceChannelID)
			if lookupErr != nil {
				h.logger.Warn("Failed to check for duplicate account by source",
					zap.Error(lookupErr),
					zap.String("platform", string(platform)),
					zap.String("channel_id", sourceChannelID))
				// Continue with creation — don't block on a lookup failure
			} else if existingUsername != "" {
				h.logger.Warn("Blocked duplicate account creation — existing account has source configured",
					zap.String("platform", string(platform)),
					zap.String("channel_id", sourceChannelID),
					zap.String("existing_username", existingUsername))
				return nil, &ErrDuplicateAccount{
					Code:             "duplicate_account",
					ExistingUsername: existingUsername,
					Platform:         string(platform),
					Message: fmt.Sprintf(
						"a channel matching your %s account is already configured on the account '%s'. "+
							"Please log in with that account and link %s from your account settings",
						platform, existingUsername, platform),
				}
			}
		}

		// Create new user
		platformID := platformUser.GetID()
		user = &models.User{
			AuthProvider:    string(platform),
			Username:        platformUser.GetUsername(),
			DisplayName:     platformUser.GetDisplayName(),
			ProfileImageURL: platformUser.GetProfileImageURL(),
			AccessToken:     token.AccessToken,
			RefreshToken:    token.RefreshToken,
			TokenExpiresAt:  token.Expiry,
			GrantedScopes:   oauth.ExtractGrantedScopes(token),
		}

		// Set the appropriate platform ID. Facebook and Instagram logins set
		// none: there is no column for them (see the lookup above); the token
		// carried on the users row is the long-lived USER token for the next
		// re-consent.
		switch platform {
		case oauth.PlatformTwitch:
			user.TwitchID = &platformID
		case oauth.PlatformYouTube:
			user.GoogleID = &platformID
		case oauth.PlatformKick:
			user.KickID = &platformID
		}

		if err := h.userRepo.Create(ctx, user); err != nil {
			// The same handle on two platforms can belong to two people, so a taken
			// username proves nothing about who is logging in. The refusal names only
			// what the visitor brought: nothing is read from, linked to or written
			// onto the account that holds the name, and no session follows.
			if errors.Is(err, repository.ErrUsernameTaken) {
				return nil, &ErrDuplicateAccount{
					Code:             "username_taken",
					ExistingUsername: user.Username,
					Platform:         string(platform),
					Message: fmt.Sprintf("the username '%s' of this %s login is already used by another account",
						user.Username, platform),
				}
			}
			return nil, fmt.Errorf("failed to create user: %w", err)
		}

		if h.metrics != nil {
			h.metrics.RecordUserRegistration(string(platform))
		}

		h.logger.Info("Created new user",
			zap.String("platform", string(platform)),
			zap.String("user_id", user.ID),
			zap.String("username", user.Username),
		)
	} else {
		// Check if existing user is banned
		if user.IsBanned {
			return nil, fmt.Errorf("user account is banned")
		}

		if err := refreshExistingUserOnLogin(ctx, h.userRepo, user, platform, platformUser, token, h.logger); err != nil {
			return nil, err
		}
	}

	return user, nil
}

// getSourceChannelID returns the channel identifier that would be stored in
// overlay_chat_sources for this platform. For Twitch and Kick this is the
// platform username; for YouTube it's the channel ID (UCxxx) from the
// YouTubeChannelInfo if available.
func (h *PlatformAuthHandlerV2) getSourceChannelID(platform oauth.Platform, user oauth.PlatformUserInfo, ytChannel *oauth.YouTubeChannelInfo) string {
	switch platform {
	case oauth.PlatformTwitch:
		return user.GetUsername() // Twitch login (lowercase)
	case oauth.PlatformKick:
		return user.GetUsername() // Kick username
	case oauth.PlatformYouTube:
		if ytChannel != nil {
			return ytChannel.ChannelID // UCxxx format
		}
		return ""
	default:
		return ""
	}
}

// linkMayReplacePrimaryCredentials decides whether a platform-link callback may
// overwrite the user's primary OAuth credentials (users.access_token /
// refresh_token / token_expires_at) and the granted_scopes record.
//
// The primary credentials always belong to the user's auth_provider. Linking a
// DIFFERENT platform (e.g. a Twitch-login streamer connecting YouTube or Kick
// as an additional source) must never touch them: those platforms persist their
// tokens in their own tables (youtube_oauth_tokens / kick_oauth_tokens), and
// overwriting granted_scopes here erased the user:read:chat grant — silently
// demoting the streamer's channel from the EventSub listener back to IRC.
//
// For a same-platform reflow (the Twitch add-source consent that upgrades a
// login-scoped token to one carrying the chat scopes) the replacement is the
// whole point. The downgrade guard mirrors the login path: a token WITHOUT
// user:read:chat must not replace a stored grant that has it.
func linkMayReplacePrimaryCredentials(authProvider string, platform oauth.Platform, existingScopes, newScopes []string) bool {
	if string(platform) != authProvider {
		return false
	}
	if wouldDowngradeScopes(existingScopes, newScopes) {
		return false
	}
	return true
}

// preservableScopes are grants obtained ONLY through an explicit opt-in consent flow:
// the EventSub chat scope (add-source) and the moderation scopes (moderation
// re-consent, ADR-0017). A narrower token from a plain login or an unrelated platform
// link must never drop them — doing so silently demotes the streamer's channel to the
// IRC listener (chat scope) or disables their moderation controls until they
// re-authorize. The opt-in flows always request a SUPERSET, so a genuine upgrade is
// never blocked by this guard.
var preservableScopes = []string{
	"user:read:chat",
	"user:write:chat", // Twitch chat-send grant (advanced-controls opt-in)
	"moderator:manage:chat_messages",
	"moderator:manage:banned_users",
	"channel:read:polls",                                // Twitch engagement grant (poll mirroring, issue #523)
	"channel:read:predictions",                          // Twitch engagement grant (prediction mirroring, issue #523)
	"moderation:ban",                                    // Kick moderation grant (opt-in re-consent, ADR-0017)
	"moderation:chat_message:manage",                    // Kick delete grant — a SECOND, independently granted Kick scope
	"chat:write",                                        // Kick chat-send grant (advanced-controls opt-in)
	"https://www.googleapis.com/auth/youtube.force-ssl", // YouTube moderation grant (ADR-0017)
	"channel:manage:broadcast",                          // Twitch channel-info grant (title/category editing, ADR-0095)
	"channel:read",                                      // Kick channel-info read grant (ADR-0095)
	"channel:write",                                     // Kick channel-info write grant (ADR-0095)
	"moderator:read:blocked_terms",                      // Twitch moderation-log grant (mod + AutoMod event reading)
	"moderator:read:chat_settings",                      // Twitch moderation-log grant
	"moderator:read:unban_requests",                     // Twitch moderation-log grant
	"moderator:read:banned_users",                       // Twitch moderation-log grant
	"moderator:read:chat_messages",                      // Twitch moderation-log grant
	"moderator:read:warnings",                           // Twitch moderation-log grant
	"moderator:read:moderators",                         // Twitch moderation-log grant
	"moderator:read:vips",                               // Twitch moderation-log grant
	"moderator:manage:automod",                          // Twitch moderation-log grant — required by automod.message.hold
	"clips:edit",                                        // Twitch clip grant (chat commands, ADR-0079)
	"channel:read:ads",                                  // Twitch ad-break grant (ad break notices in the monitor)
}

// wouldDowngradeScopes reports whether replacing existing with incoming would drop any
// preservable (opt-in) scope. When true, callers keep the stored token + granted_scopes
// and refresh only non-credential profile fields.
func wouldDowngradeScopes(existing, incoming []string) bool {
	for _, s := range preservableScopes {
		if containsScope(existing, s) && !containsScope(incoming, s) {
			return true
		}
	}
	return false
}

// shouldStoreLinkedTwitchCredentials decides whether a Twitch consent must be
// persisted to twitch_oauth_tokens (ADR-0016). That table exists for accounts
// whose login provider is NOT Twitch (YouTube/Kick signups): their users row
// can never satisfy the IRC↔EventSub partition predicate (it matches
// username + auth_provider='twitch'), so the per-link table is the only place
// their channel's chat grant can live. Twitch-login accounts keep their grant
// on the users row (linkPlatformToUser reflow) — storing it twice would have
// token-refresh racing two copies of the same refresh token.
func shouldStoreLinkedTwitchCredentials(authProvider string, platform oauth.Platform, isAddSource bool) bool {
	return platform == oauth.PlatformTwitch && isAddSource && authProvider != "twitch"
}

// shouldStoreLinkedKickCredentials decides whether a Kick consent must be persisted to
// kick_oauth_tokens with its moderation columns (kick_user_id + granted_scopes,
// migration 062). Like the Twitch sibling this is for accounts whose login provider is
// NOT Kick: a Kick-login account keeps its grant on the users row (the
// linkPlatformToUser same-platform reflow), and the moderation service prefers that
// users row — storing a second copy here would have token-refresh racing two copies of
// the same rotating Kick refresh token.
func shouldStoreLinkedKickCredentials(authProvider string, platform oauth.Platform, isAddSource bool) bool {
	return platform == oauth.PlatformKick && isAddSource && authProvider != "kick"
}

// resolveKickSourceDetails resolves the streamer's Kick channel slug for add-source and the
// advanced-controls re-consent. It tries the user's token first (needs channel:read), then
// an app-token lookup by broadcaster id (needs no user scope): Kick hands back only the
// scopes it agrees to, and in production a consent that asked for channel:read came back
// with user:read alone. Returns nil when both fail; the caller then falls back to the
// users-endpoint name, which is correct for every user whose display name IS their slug,
// because failing the whole add over a channel-resolution hiccup would block those users.
func (h *PlatformAuthHandlerV2) resolveKickSourceDetails(ctx context.Context, kick *oauth.KickOAuth, userAccessToken, broadcasterID string) *OverlaySourceDetails {
	info, err := kick.GetChannelInfo(ctx, userAccessToken)
	if err != nil {
		var appErr error
		info, appErr = kick.GetChannelInfoByBroadcasterID(ctx, broadcasterID)
		if appErr != nil {
			h.logger.Warn("Failed to resolve Kick channel slug; storing the users-endpoint name as channel id",
				zap.String("platform_user_id", broadcasterID),
				zap.NamedError("user_token_error", err),
				zap.NamedError("app_token_error", appErr))
			return nil
		}
	}
	return &OverlaySourceDetails{ChannelID: info.Slug, ChannelName: info.Slug}
}

// kickCredentialChannel is the channel id a linked Kick credential is stored under. It must
// match the channel id the source was added under: the moderation service resolves the
// credential by the overlay source's channel_id, so keying it by the users-endpoint display
// name while the source holds the slug left Kick send and moderation locked after a
// successful consent.
func kickCredentialChannel(sourceDetails *OverlaySourceDetails, platformUser oauth.PlatformUserInfo) string {
	if sourceDetails != nil && sourceDetails.ChannelID != "" {
		return sourceDetails.ChannelID
	}
	return platformUser.GetUsername()
}

// resolveTwitchLogin picks the Twitch login to key a chat source on, preferring the
// login Twitch reports for the live token over the one stored on the users row.
//
// Twitch lets a streamer rename, and nothing tells us when they do: users.username keeps
// the login recorded at the last login. The EventSub listener matches sources by
// channel_id against BroadcasterUserLogin, so a source built from a stale username is
// matched against a login that no longer exists and the overlay silently receives no chat
// (2026-11-26: meileetv → justbugslive). Validated logins are lowercased because that is
// the form EventSub delivers and the form the listener compares against; an empty
// validated login means Twitch told us nothing, so the stored value stands.
func resolveTwitchLogin(stored, validated string) string {
	if validated == "" {
		return stored
	}
	return strings.ToLower(validated)
}

// twitchShortcutSourceUser builds the platform identity the add-source short-circuit hands
// to overlay-manager, from the stored user row and the live token validation the
// short-circuit already performs for its scope check — the validation is reused here
// rather than fetched again.
func twitchShortcutSourceUser(user *models.User, validation oauth.TokenValidation) *oauth.TwitchUserInfoWrapper {
	return &oauth.TwitchUserInfoWrapper{
		ID:              *user.TwitchID,
		Login:           resolveTwitchLogin(user.Username, validation.Login),
		DisplayName:     user.DisplayName,
		ProfileImageURL: user.ProfileImageURL,
	}
}

// refreshLoginProfile copies the profile the login provider just reported onto the stored
// user row, and reports whether the Twitch login changed.
//
// Only ever called for the account's own login provider: a login through a linked platform
// authenticates the account but must not overwrite its profile. The guard lives in the
// caller (refreshExistingUserOnLogin's samePlatform check), not here.
//
// The login is refreshed alongside display name and avatar for Twitch because a streamer
// who renames keeps the same twitch_id, so a later login lands on this same row; see
// resolveTwitchLogin for what a stale users.username costs.
func refreshLoginProfile(user *models.User, platform oauth.Platform, platformUser oauth.PlatformUserInfo) (renamed bool) {
	user.DisplayName = platformUser.GetDisplayName()
	user.ProfileImageURL = platformUser.GetProfileImageURL()
	if platform != oauth.PlatformTwitch {
		return false
	}

	previous := user.Username
	user.Username = resolveTwitchLogin(previous, platformUser.GetUsername())
	return user.Username != previous
}

// loginUserStore is what refreshing an existing user's row on login asks of the user
// repository. Narrow so the branch can be tested without a live pool; see
// PlatformAuthHandlerV2.shortCircuitStore for the same reasoning.
type loginUserStore interface {
	userUpdater
	GetGrantedScopes(ctx context.Context, userID string) ([]string, error)
	UpdateGrantedScopes(ctx context.Context, userID string, scopes []string) error
}

// refreshExistingUserOnLogin updates an existing account's row for a login that just
// succeeded, and persists a Twitch rename when the login provider reports one.
//
// The users row carries the login provider's profile and credentials. A login through a
// linked platform (a Kick account signing in with its linked Twitch) authenticates the
// account but must not overwrite either: a Twitch token on a Kick account's row breaks
// every Kick call that reads it.
//
// For the login provider itself, decide whether this login would downgrade the stored
// OAuth scopes. A plain Twitch login only requests the login scopes (withChatScopes=false);
// if the streamer previously granted the EventSub chat scopes via add-source, replacing
// their token here would knock their channel off EventSub on every login. So when the
// stored credentials already carry user:read:chat and this token does not, keep the
// existing token + granted_scopes and refresh only the profile fields.
func refreshExistingUserOnLogin(
	ctx context.Context,
	store loginUserStore,
	user *models.User,
	platform oauth.Platform,
	platformUser oauth.PlatformUserInfo,
	token *oauth2.Token,
	logger *zap.Logger,
) error {
	samePlatform := string(platform) == user.AuthProvider
	previousUsername := user.Username
	renamed := false
	if samePlatform {
		renamed = refreshLoginProfile(user, platform, platformUser)
	}

	newScopes := oauth.ExtractGrantedScopes(token)
	existingScopes, _ := store.GetGrantedScopes(ctx, user.ID)
	preserveScopes := !linkMayReplacePrimaryCredentials(user.AuthProvider, platform, existingScopes, newScopes)

	if !preserveScopes {
		user.AccessToken = token.AccessToken
		user.RefreshToken = token.RefreshToken
		user.TokenExpiresAt = token.Expiry
	}

	if renamed {
		if err := updateRenamedUser(ctx, store, user, previousUsername, logger); err != nil {
			return fmt.Errorf("failed to update user: %w", err)
		}
	} else if err := store.Update(ctx, user); err != nil {
		return fmt.Errorf("failed to update user: %w", err)
	}

	// Keep granted_scopes in sync with the freshly issued token (unless we deliberately
	// preserved a broader stored grant above). Kept separate from Update so unrelated
	// user updates can never clobber the scope set.
	if !preserveScopes {
		if err := store.UpdateGrantedScopes(ctx, user.ID, newScopes); err != nil {
			logger.Warn("Failed to update granted scopes on login",
				zap.String("user_id", user.ID), zap.Error(err))
		}
	}
	return nil
}

// userUpdater is the slice of repository.UserRepository that persisting a rename needs, so
// the collision fallback is testable without a database.
type userUpdater interface {
	Update(ctx context.Context, user *models.User) error
}

// twitchShortCircuitStore is everything the Twitch add-source short-circuit asks of the
// user repository. See PlatformAuthHandlerV2.shortCircuitStore for why it is an interface.
type twitchShortCircuitStore interface {
	userUpdater
	GetByID(ctx context.Context, id string) (*models.User, error)
	GetGrantedScopes(ctx context.Context, userID string) ([]string, error)
	UpdateTokens(ctx context.Context, userID, accessToken, refreshToken string, expiresAt time.Time) error
	UpdateGrantedScopes(ctx context.Context, userID string, scopes []string) error
}

// updateRenamedUser persists user, whose Username has just been changed from previous, and
// falls back to previous if the new login is already taken.
//
// Twitch releases a login as soon as its owner renames away from it, so another account on
// this service may already hold it; users.username is uniquely indexed
// (migrations/043_unique_lower_username.sql), so writing it would fail the whole Update and
// with it the token and profile columns in the same statement. A stale username is
// survivable — the source channel_id is taken from the validated login either way — so on a
// unique violation we keep the old name and save the rest of the row. Any other failure is
// a real write failure and is returned.
func updateRenamedUser(ctx context.Context, store userUpdater, user *models.User, previous string, logger *zap.Logger) error {
	err := store.Update(ctx, user)
	if err == nil {
		logger.Info("twitch_login_renamed",
			zap.String("user_id", user.ID),
			zap.String("old_username", previous),
			zap.String("new_username", user.Username),
		)
		return nil
	}

	// Keyed on SQLSTATE alone: migration 043 replaced the users_username_key constraint
	// with the index idx_users_username_lower_unique, so the constraint name is not stable.
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return err
	}

	logger.Warn("Twitch login already belongs to another account; keeping the stored username",
		zap.String("user_id", user.ID),
		zap.String("old_username", previous),
		zap.String("new_username", user.Username),
	)
	user.Username = previous
	return store.Update(ctx, user)
}

// linkPlatformToUser links a new platform to an existing user account
func (h *PlatformAuthHandlerV2) linkPlatformToUser(
	ctx context.Context,
	userID string,
	platform oauth.Platform,
	platformUser oauth.PlatformUserInfo,
	token *oauth2.Token,
) (*models.User, error) {
	// Get the existing user
	user, err := h.userRepo.GetByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	// Check if user is banned
	if user.IsBanned {
		return nil, fmt.Errorf("user account is banned")
	}

	// Record the linked identity so a later login with this platform lands on this account
	// instead of trying to create a second one (which failed on the username index and
	// surfaced as "Failed to process user"). Update never writes the id columns, so this
	// has to happen here and not only in memory. A failure keeps the link itself working:
	// the source and credentials below do not depend on it.
	platformID := platformUser.GetID()
	recorded, err := h.userRepo.SetPlatformID(ctx, user.ID, string(platform), platformID)
	switch {
	case errors.Is(err, repository.ErrPlatformIDTaken):
		h.logger.Warn("Linked platform identity already belongs to another account; not recorded",
			zap.String("user_id", user.ID), zap.String("platform", string(platform)))
	case err != nil:
		h.logger.Warn("Failed to record linked platform identity",
			zap.String("user_id", user.ID), zap.String("platform", string(platform)), zap.Error(err))
	case recorded:
		switch platform {
		case oauth.PlatformTwitch:
			user.TwitchID = &platformID
		case oauth.PlatformYouTube:
			user.GoogleID = &platformID
		case oauth.PlatformKick:
			user.KickID = &platformID
		}
	}

	newScopes := oauth.ExtractGrantedScopes(token)
	existingScopes, err := h.userRepo.GetGrantedScopes(ctx, user.ID)
	if err != nil {
		// Without the stored scopes we cannot prove the replacement is safe;
		// keep the existing credentials rather than risk wiping a chat grant.
		h.logger.Warn("Failed to read granted scopes during platform link; preserving credentials",
			zap.String("user_id", user.ID), zap.Error(err))
		return user, nil
	}

	if !linkMayReplacePrimaryCredentials(user.AuthProvider, platform, existingScopes, newScopes) {
		h.logger.Info("Platform link kept primary credentials and granted scopes",
			zap.String("user_id", user.ID),
			zap.String("auth_provider", user.AuthProvider),
			zap.String("linked_platform", string(platform)))
		return user, nil
	}

	// Same-platform reflow: replace the primary token (it carries at least the
	// scopes of the old one, see linkMayReplacePrimaryCredentials).
	user.AccessToken = token.AccessToken
	user.RefreshToken = token.RefreshToken
	user.TokenExpiresAt = token.Expiry

	// Update user in database
	if err := h.userRepo.Update(ctx, user); err != nil {
		return nil, fmt.Errorf("failed to update user: %w", err)
	}

	// Persist the granted scopes. For the Twitch add-source reflow the token
	// carries the chat scopes (user:read:chat, user:bot, channel:bot) — recording
	// them here is what flips the channel from the IRC listener to the EventSub
	// listener on the next sync. Kept separate from Update (see UpdateGrantedScopes).
	if err := h.userRepo.UpdateGrantedScopes(ctx, user.ID, newScopes); err != nil {
		h.logger.Warn("Failed to persist granted scopes after platform link",
			zap.String("user_id", user.ID), zap.Error(err))
	}

	return user, nil
}

// addSourceToOverlay calls the overlay-manager internal API to add a source
type OverlaySourceDetails struct {
	ChannelID     string
	ChannelName   string
	ChannelHandle string
}

func (h *PlatformAuthHandlerV2) addSourceToOverlay(
	ctx context.Context,
	userID string,
	overlayID string,
	platform oauth.Platform,
	platformUser oauth.PlatformUserInfo,
	details *OverlaySourceDetails,
	jwtToken string,
) error {
	// Prepare request body
	// IMPORTANT: For Twitch, use username (login) not display_name for channel_id
	// Twitch usernames are lowercase alphanumeric only (e.g., "shahin200x")
	// Display names can have Unicode, mixed case (e.g., "شوشو")
	channelID := platformUser.GetUsername() // For Twitch this is the "login" field
	channelName := platformUser.GetDisplayName()
	channelHandle := ""

	if details != nil {
		if details.ChannelID != "" {
			channelID = details.ChannelID
		}
		if details.ChannelName != "" {
			channelName = details.ChannelName
		}
		if details.ChannelHandle != "" {
			channelHandle = details.ChannelHandle
		}
	}

	reqBody := map[string]interface{}{
		"platform":       string(platform),
		"channel_id":     channelID,
		"channel_name":   channelName,
		"channel_handle": channelHandle,
	}

	jsonBody, err := json.Marshal(reqBody)
	if err != nil {
		return fmt.Errorf("failed to marshal request: %w", err)
	}

	// Make internal API call to overlay-manager
	url := fmt.Sprintf("%s/internal/overlays/%s/sources/auto", h.overlayManagerURL, overlayID)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(jsonBody))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+jwtToken)

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to call overlay-manager: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("overlay-manager returned status %d: %s", resp.StatusCode, string(body))
	}

	return nil
}

// youtubeAddSourceErrorURL builds the frontend redirect for a YouTube add-source
// failure, returning the user to the page the flow was launched from: the overlay
// monitor for a moderation re-consent (ADR-0017), otherwise overlay settings.
func (h *PlatformAuthHandlerV2) youtubeAddSourceErrorURL(state *oauth.OAuthState, errCode string) string {
	origin := stateOrigin(state)
	if state.IsModeration() {
		return fmt.Sprintf("%s/overlay/%s/view?error=%s", origin, state.OverlayID, errCode)
	}
	return fmt.Sprintf("%s/overlays/%s?error=%s", origin, state.OverlayID, errCode)
}

// redirectWithTombstone performs an OAuth redirect and stores an idempotency tombstone in Redis.
// The tombstone keeps the redirect URL for 60 seconds so that duplicate callbacks (e.g. from iOS
// Safari prefetch or Google issuing multiple auth codes for the same consent session) are replayed
// with the original redirect instead of returning "Invalid or expired state".
func (h *PlatformAuthHandlerV2) redirectWithTombstone(c *gin.Context, platform oauth.Platform, csrfToken, redirectURL string) {
	usedKey := fmt.Sprintf("oauth_state:%s:used:%s", platform, csrfToken)
	if err := h.redis.Set(c.Request.Context(), usedKey, redirectURL, 60*time.Second).Err(); err != nil {
		h.logger.Warn("Failed to store OAuth callback tombstone",
			zap.String("platform", string(platform)),
			zap.String("csrf_token_hash", hashTokenForLog(csrfToken)),
			zap.Error(err),
		)
	}
	c.Redirect(http.StatusFound, redirectURL)
}

// hashTokenForLog returns a truncated SHA-256 hash of a token for safe logging
// (audit L6). Only the first 16 hex characters are returned to avoid leaking
// the full token in log output.
func hashTokenForLog(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])[:16]
}
