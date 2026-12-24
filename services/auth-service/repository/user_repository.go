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

package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/caesar/all-chat/services/auth-service/models"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"
)

// StringCipher interface for encryption/decryption
type StringCipher interface {
	Encrypt(plaintext string) (string, error)
	Decrypt(ciphertext string) (string, error)
}

// UserRepository handles user data persistence
type UserRepository struct {
	db     *pgxpool.Pool
	cipher StringCipher
}

// NewUserRepository creates a new user repository
func NewUserRepository(db *pgxpool.Pool, cipher StringCipher) *UserRepository {
	return &UserRepository{db: db, cipher: cipher}
}

// DB returns the underlying connection pool for cross-table queries
// (e.g. DSGVO data export).
func (r *UserRepository) DB() *pgxpool.Pool {
	return r.db
}

// ErrUsernameTaken means another account already holds the username, compared without case.
var ErrUsernameTaken = errors.New("username already belongs to another account")

// usernameUniqueConstraints are the names Postgres reports for a taken username: the
// case-insensitive index from migration 043, and the column constraint it replaced, which
// databases seeded from migrations/init still carry. Every other unique column on users
// (id, twitch_id, google_id, kick_id) must not be read as a username collision.
var usernameUniqueConstraints = map[string]bool{
	"idx_users_username_lower_unique": true,
	"users_username_key":              true,
}

// Create inserts a new user. It returns ErrUsernameTaken when the username is in use.
func (r *UserRepository) Create(ctx context.Context, user *models.User) error {
	user.ID = uuid.New().String()
	user.CreatedAt = time.Now()
	user.UpdatedAt = time.Now()

	accessToken, err := r.encryptToken(user.AccessToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt access token: %w", err)
	}

	refreshToken, err := r.encryptToken(user.RefreshToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt refresh token: %w", err)
	}

	// granted_scopes is NOT NULL DEFAULT '{}'; passing an explicit value bypasses
	// the DEFAULT, so coalesce nil to an empty (non-nil) slice to avoid a NULL.
	grantedScopes := user.GrantedScopes
	if grantedScopes == nil {
		grantedScopes = []string{}
	}

	query := `
INSERT INTO users (
id, twitch_id, google_id, kick_id, auth_provider, username, display_name, profile_image_url,
is_admin, access_token, refresh_token, token_expires_at, created_at, updated_at, granted_scopes
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
`

	_, err = r.db.Exec(ctx, query,
		user.ID, user.TwitchID, user.GoogleID, user.KickID, user.AuthProvider, user.Username, user.DisplayName,
		user.ProfileImageURL, user.IsAdmin, accessToken, refreshToken,
		user.TokenExpiresAt, user.CreatedAt, user.UpdatedAt, grantedScopes,
	)

	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && usernameUniqueConstraints[pgErr.ConstraintName] {
			return ErrUsernameTaken
		}
		return fmt.Errorf("failed to create user: %w", err)
	}

	return nil
}

// GetByTwitchID retrieves a user by Twitch ID
func (r *UserRepository) GetByTwitchID(ctx context.Context, twitchID string) (*models.User, error) {
	query := `
SELECT id, twitch_id, google_id, kick_id, auth_provider, username, display_name, profile_image_url,
           is_admin, is_premium, is_beta_tester, is_ambassador, is_banned, banned_at, banned_reason, banned_by,
           access_token, refresh_token, token_expires_at, created_at, updated_at, onboarding_completed_at, tos_accepted
FROM users
WHERE twitch_id = $1
`

	user, err := r.scanUser(r.db.QueryRow(ctx, query, twitchID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("failed to get user by Twitch ID: %w", err)
	}

	return user, nil
}

// GetByGoogleID retrieves a user by Google ID
func (r *UserRepository) GetByGoogleID(ctx context.Context, googleID string) (*models.User, error) {
	query := `
SELECT id, twitch_id, google_id, kick_id, auth_provider, username, display_name, profile_image_url,
           is_admin, is_premium, is_beta_tester, is_ambassador, is_banned, banned_at, banned_reason, banned_by,
           access_token, refresh_token, token_expires_at, created_at, updated_at, onboarding_completed_at, tos_accepted
FROM users
WHERE google_id = $1
`

	user, err := r.scanUser(r.db.QueryRow(ctx, query, googleID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("failed to get user by Google ID: %w", err)
	}

	return user, nil
}

// GetByID retrieves a user by ID
func (r *UserRepository) GetByID(ctx context.Context, id string) (*models.User, error) {
	// Defensive: a nil pool is a misconfiguration; return a clear (non-not-found)
	// error rather than panicking deep in pgx. Callers that distinguish
	// transient-vs-terminal (e.g. HandleRefresh) then treat it as retryable
	// instead of force-logging-out the user.
	if r.db == nil {
		return nil, fmt.Errorf("user repository: nil database pool")
	}
	query := `
SELECT id, twitch_id, google_id, kick_id, auth_provider, username, display_name, profile_image_url,
           is_admin, is_premium, is_beta_tester, is_ambassador, is_banned, banned_at, banned_reason, banned_by,
           access_token, refresh_token, token_expires_at, created_at, updated_at, onboarding_completed_at, tos_accepted
FROM users
WHERE id = $1
`

	user, err := r.scanUser(r.db.QueryRow(ctx, query, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("failed to get user by ID: %w", err)
	}

	return user, nil
}

// GetByUsername retrieves a user by username (case-insensitive)
func (r *UserRepository) GetByUsername(ctx context.Context, username string) (*models.User, error) {
	query := `
SELECT id, twitch_id, google_id, kick_id, auth_provider, username, display_name, profile_image_url,
           is_admin, is_premium, is_beta_tester, is_ambassador, is_banned, banned_at, banned_reason, banned_by,
           access_token, refresh_token, token_expires_at, created_at, updated_at, onboarding_completed_at, tos_accepted
FROM users
WHERE LOWER(username) = LOWER($1)
`

	user, err := r.scanUser(r.db.QueryRow(ctx, query, username))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("failed to get user by username: %w", err)
	}

	return user, nil
}

// GetByMetaUserID retrieves the account a Facebook or Instagram login created. Those logins
// have no id column: their username is the app-scoped Meta user id, which is the same for
// both because they share one Meta app (ADR-0062). The auth_provider filter is what keeps
// an account of another platform whose username is the same digits from answering.
func (r *UserRepository) GetByMetaUserID(ctx context.Context, metaUserID string) (*models.User, error) {
	query := `
SELECT id, twitch_id, google_id, kick_id, auth_provider, username, display_name, profile_image_url,
           is_admin, is_premium, is_beta_tester, is_ambassador, is_banned, banned_at, banned_reason, banned_by,
           access_token, refresh_token, token_expires_at, created_at, updated_at, onboarding_completed_at, tos_accepted
FROM users
WHERE LOWER(username) = LOWER($1) AND auth_provider IN ('facebook', 'instagram')
`

	user, err := r.scanUser(r.db.QueryRow(ctx, query, metaUserID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("failed to get user by Meta user id: %w", err)
	}

	return user, nil
}

// Update updates an existing user
func (r *UserRepository) Update(ctx context.Context, user *models.User) error {
	user.UpdatedAt = time.Now()
	accessToken, err := r.encryptToken(user.AccessToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt access token: %w", err)
	}
	refreshToken, err := r.encryptToken(user.RefreshToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt refresh token: %w", err)
	}

	query := `
UPDATE users
SET username = $2, display_name = $3, profile_image_url = $4,
	access_token = $5, refresh_token = $6, token_expires_at = $7, updated_at = $8
WHERE id = $1
`

	result, err := r.db.Exec(ctx, query,
		user.ID, user.Username, user.DisplayName, user.ProfileImageURL,
		accessToken, refreshToken, user.TokenExpiresAt, user.UpdatedAt,
	)

	if err != nil {
		return fmt.Errorf("failed to update user: %w", err)
	}

	if result.RowsAffected() == 0 {
		return ErrUserNotFound
	}

	return nil
}

// ErrPlatformIDTaken means another account already owns the platform id, so it was not
// recorded on this one.
var ErrPlatformIDTaken = errors.New("platform id already belongs to another account")

// platformIDColumns maps a platform to its users column. Facebook and Instagram have none.
var platformIDColumns = map[string]string{
	"twitch":  "twitch_id",
	"youtube": "google_id",
	"kick":    "kick_id",
}

// SetPlatformID records a linked platform identity on the user, so a later login with that
// platform finds this account. It only fills an empty column: an id already recorded stays,
// whichever value it holds. Reports whether the column now holds platformID.
func (r *UserRepository) SetPlatformID(ctx context.Context, userID, platform, platformID string) (bool, error) {
	column, ok := platformIDColumns[platform]
	if !ok || platformID == "" {
		return false, nil
	}

	var stored *string
	err := r.db.QueryRow(ctx,
		`UPDATE users SET `+column+` = COALESCE(`+column+`, $2), updated_at = NOW()
		 WHERE id = $1
		 RETURNING `+column,
		userID, platformID,
	).Scan(&stored)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return false, ErrPlatformIDTaken
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrUserNotFound
		}
		return false, fmt.Errorf("failed to set %s: %w", column, err)
	}
	return stored != nil && *stored == platformID, nil
}

// UpdateTokens updates only the OAuth tokens for a user
func (r *UserRepository) UpdateTokens(ctx context.Context, userID, accessToken, refreshToken string, expiresAt time.Time) error {
	encAccessToken, err := r.encryptToken(accessToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt access token: %w", err)
	}
	encRefreshToken, err := r.encryptToken(refreshToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt refresh token: %w", err)
	}
	query := `
UPDATE users
SET access_token = $2, refresh_token = $3, token_expires_at = $4, updated_at = $5
WHERE id = $1
`

	result, err := r.db.Exec(ctx, query, userID, encAccessToken, encRefreshToken, expiresAt, time.Now())
	if err != nil {
		return fmt.Errorf("failed to update tokens: %w", err)
	}

	if result.RowsAffected() == 0 {
		return ErrUserNotFound
	}

	return nil
}

// UpdateGrantedScopes overwrites the OAuth scopes granted at the most recent consent.
//
// Kept separate from Update so that general user updates (which load the user via
// scanUser, where granted_scopes is intentionally not populated) can never clobber
// the stored scope set. Only the OAuth callback paths, which have the fresh token in
// hand, call this. nil is coalesced to an empty slice so the NOT NULL column is honoured.
func (r *UserRepository) UpdateGrantedScopes(ctx context.Context, userID string, scopes []string) error {
	if scopes == nil {
		scopes = []string{}
	}
	result, err := r.db.Exec(ctx,
		`UPDATE users SET granted_scopes = $2, updated_at = NOW() WHERE id = $1`,
		userID, scopes,
	)
	if err != nil {
		return fmt.Errorf("failed to update granted scopes: %w", err)
	}
	if result.RowsAffected() == 0 {
		return ErrUserNotFound
	}
	return nil
}

// GetGrantedScopes returns the OAuth scopes granted at the most recent consent for a user.
// Used to decide whether a Twitch channel is eligible for EventSub chat reading without
// threading the column through the shared scanUser read paths.
func (r *UserRepository) GetGrantedScopes(ctx context.Context, userID string) ([]string, error) {
	var scopes []string
	err := r.db.QueryRow(ctx, `SELECT granted_scopes FROM users WHERE id = $1`, userID).Scan(&scopes)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("failed to get granted scopes: %w", err)
	}
	return scopes, nil
}

// GetByKickID retrieves a user by Kick ID
func (r *UserRepository) GetByKickID(ctx context.Context, kickID string) (*models.User, error) {
	query := `
SELECT id, twitch_id, google_id, kick_id, auth_provider, username, display_name, profile_image_url,
           is_admin, is_premium, is_beta_tester, is_ambassador, is_banned, banned_at, banned_reason, banned_by,
           access_token, refresh_token, token_expires_at, created_at, updated_at, onboarding_completed_at, tos_accepted
FROM users
WHERE kick_id = $1
`

	user, err := r.scanUser(r.db.QueryRow(ctx, query, kickID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("failed to get user by Kick ID: %w", err)
	}

	return user, nil
}

// StoreYouTubeToken stores a YouTube OAuth token in youtube_oauth_tokens keyed by
// channel ID. grantedScopes records the scopes granted at this consent so the
// moderation service (ADR-0017) can tell whether the channel has the opt-in
// youtube.force-ssl grant. On conflict, granted_scopes is MERGED (union) rather than
// replaced: a plain add-source (login scopes only) must never silently drop a
// previously granted force-ssl moderation scope. The access/refresh tokens are always
// replaced with the freshest values.
func (r *UserRepository) StoreYouTubeToken(ctx context.Context, userID, channelID string, token *oauth2.Token, grantedScopes []string) error {
	if channelID == "" {
		return fmt.Errorf("channel_id is required for storing YouTube tokens")
	}

	// Validate token is not already expired (with 5 minute buffer for clock skew)
	if !token.Expiry.IsZero() && token.Expiry.Before(time.Now().Add(-5*time.Minute)) {
		return fmt.Errorf("refusing to store expired YouTube token (expiry: %s, expired %.0f days ago)",
			token.Expiry.Format(time.RFC3339),
			time.Since(token.Expiry).Hours()/24,
		)
	}

	query := `
		INSERT INTO youtube_oauth_tokens (
			user_id, channel_id, access_token, refresh_token, token_type, expiry, encryption_version, granted_scopes, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (user_id, channel_id)
		DO UPDATE SET
			access_token = EXCLUDED.access_token,
			refresh_token = EXCLUDED.refresh_token,
			token_type = EXCLUDED.token_type,
			expiry = EXCLUDED.expiry,
			encryption_version = EXCLUDED.encryption_version,
			granted_scopes = ARRAY(SELECT DISTINCT unnest(youtube_oauth_tokens.granted_scopes || EXCLUDED.granted_scopes)),
			updated_at = EXCLUDED.updated_at
	`

	now := time.Now()
	tokenType := token.TokenType
	if tokenType == "" {
		tokenType = "Bearer"
	}
	if grantedScopes == nil {
		grantedScopes = []string{}
	}

	accessToken, err := r.encryptToken(token.AccessToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt access token: %w", err)
	}
	refreshToken, err := r.encryptToken(token.RefreshToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt refresh token: %w", err)
	}

	_, err = r.db.Exec(ctx, query,
		userID, channelID, accessToken, refreshToken, tokenType,
		token.Expiry, 1, grantedScopes, now, now,
	)

	if err != nil {
		return fmt.Errorf("failed to store YouTube token: %w", err)
	}

	return nil
}

// StoreTwitchToken persists Twitch credentials obtained via the add-source
// link flow into twitch_oauth_tokens, keyed by Twitch login (ADR-0016). This
// is how a non-Twitch-login account (YouTube/Kick signup) gets its channel's
// EventSub chat grant into a place the partition predicate can see.
func (r *UserRepository) StoreTwitchToken(ctx context.Context, userID, twitchUserID, twitchLogin string, token *oauth2.Token, grantedScopes []string) error {
	if twitchLogin == "" {
		return fmt.Errorf("twitch_login is required for storing linked Twitch tokens")
	}

	if !token.Expiry.IsZero() && token.Expiry.Before(time.Now().Add(-5*time.Minute)) {
		return fmt.Errorf("refusing to store expired Twitch token (expiry: %s)", token.Expiry.Format(time.RFC3339))
	}

	accessToken, err := r.encryptToken(token.AccessToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt access token: %w", err)
	}
	refreshToken, err := r.encryptToken(token.RefreshToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt refresh token: %w", err)
	}

	if grantedScopes == nil {
		grantedScopes = []string{}
	}

	query := `
		INSERT INTO twitch_oauth_tokens (
			user_id, twitch_user_id, twitch_login, access_token, refresh_token,
			token_expires_at, granted_scopes, encryption_version, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, 1, NOW(), NOW())
		ON CONFLICT (user_id, twitch_login)
		DO UPDATE SET
			twitch_user_id = EXCLUDED.twitch_user_id,
			access_token = EXCLUDED.access_token,
			refresh_token = EXCLUDED.refresh_token,
			token_expires_at = EXCLUDED.token_expires_at,
			granted_scopes = EXCLUDED.granted_scopes,
			encryption_version = EXCLUDED.encryption_version,
			updated_at = NOW()
	`

	if _, err := r.db.Exec(ctx, query,
		userID, twitchUserID, twitchLogin, accessToken, refreshToken,
		token.Expiry, grantedScopes,
	); err != nil {
		return fmt.Errorf("failed to store linked Twitch token: %w", err)
	}

	return nil
}

// StoreKickToken persists Kick credentials obtained via the opt-in moderation
// re-consent flow into kick_oauth_tokens, keyed by the channel slug (ADR-0017). This is
// how a non-Kick-login account (Twitch/YouTube signup) that linked Kick gets a
// moderation credential into a place the moderation service can resolve: the row carries
// the NUMERIC broadcaster id (kick_user_id) the Kick moderation API keys on, and the
// granted_scopes (moderation:ban). On conflict, granted_scopes is MERGED (union) so a
// later listener-token write or narrower consent never drops the moderation grant; the
// access/refresh tokens and kick_user_id are replaced with the freshest values.
func (r *UserRepository) StoreKickToken(ctx context.Context, userID, channelSlug, kickUserID string, token *oauth2.Token, grantedScopes []string) error {
	if channelSlug == "" {
		return fmt.Errorf("channel_slug is required for storing linked Kick tokens")
	}

	if !token.Expiry.IsZero() && token.Expiry.Before(time.Now().Add(-5*time.Minute)) {
		return fmt.Errorf("refusing to store expired Kick token (expiry: %s)", token.Expiry.Format(time.RFC3339))
	}

	accessToken, err := r.encryptToken(token.AccessToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt access token: %w", err)
	}
	refreshToken, err := r.encryptToken(token.RefreshToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt refresh token: %w", err)
	}
	if grantedScopes == nil {
		grantedScopes = []string{}
	}

	// Kick slugs are case-insensitive, and older rows were keyed by the account's display
	// name ("Hedisaurus") when the slug lookup failed. Merge into such a row (keeping its
	// channel id) rather than starting a second one for the same channel: the moderation
	// service resolves case-insensitively with LIMIT 1, so two rows would make it pick the
	// old or the new grant at random.
	tag, err := r.db.Exec(ctx, `
		UPDATE kick_oauth_tokens SET
			kick_user_id = $3,
			access_token = $4,
			refresh_token = $5,
			token_type = 'Bearer',
			expiry = $6,
			granted_scopes = ARRAY(SELECT DISTINCT unnest(granted_scopes || $7::text[])),
			encryption_version = 1,
			updated_at = NOW()
		WHERE id = (
			SELECT id FROM kick_oauth_tokens
			WHERE user_id = $1 AND LOWER(channel_id) = LOWER($2)
			ORDER BY (channel_id = $2) DESC, updated_at DESC
			LIMIT 1
		)`,
		userID, channelSlug, kickUserID, accessToken, refreshToken, token.Expiry, grantedScopes,
	)
	if err != nil {
		return fmt.Errorf("failed to store linked Kick token: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}

	query := `
		INSERT INTO kick_oauth_tokens (
			user_id, channel_id, kick_user_id, access_token, refresh_token,
			token_type, expiry, granted_scopes, encryption_version, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, 'Bearer', $6, $7, 1, NOW(), NOW())
		ON CONFLICT (user_id, channel_id)
		DO UPDATE SET
			kick_user_id = EXCLUDED.kick_user_id,
			access_token = EXCLUDED.access_token,
			refresh_token = EXCLUDED.refresh_token,
			token_type = EXCLUDED.token_type,
			expiry = EXCLUDED.expiry,
			granted_scopes = ARRAY(SELECT DISTINCT unnest(kick_oauth_tokens.granted_scopes || EXCLUDED.granted_scopes)),
			encryption_version = EXCLUDED.encryption_version,
			updated_at = NOW()
	`

	if _, err := r.db.Exec(ctx, query,
		userID, channelSlug, kickUserID, accessToken, refreshToken, token.Expiry, grantedScopes,
	); err != nil {
		return fmt.Errorf("failed to store linked Kick token: %w", err)
	}

	return nil
}

// LinkedKickCredential is a non-Kick-login account's own Kick credential from
// kick_oauth_tokens, decrypted. KickUserID is the numeric broadcaster id the Kick chat API
// keys on.
type LinkedKickCredential struct {
	ID           int64
	KickUserID   string
	AccessToken  string
	RefreshToken string
	Expiry       time.Time
}

// GetLinkedKickSendCredential returns the user's own linked Kick credential that carries the
// chat:write grant (stored by the advanced-controls consent, StoreKickToken), newest first.
// Returns nil, nil when the user holds none. A Twitch- or YouTube-login streamer has a
// different platform's token on the users row, so this row is the only Kick credential that
// can send to their Kick chat.
func (r *UserRepository) GetLinkedKickSendCredential(ctx context.Context, userID string) (*LinkedKickCredential, error) {
	var (
		cred                  LinkedKickCredential
		encAccess, encRefresh string
	)
	err := r.db.QueryRow(ctx, `
		SELECT id, kick_user_id, access_token, refresh_token, expiry
		FROM kick_oauth_tokens
		WHERE user_id = $1
		  AND kick_user_id IS NOT NULL
		  AND 'chat:write' = ANY(granted_scopes)
		ORDER BY updated_at DESC
		LIMIT 1`, userID).Scan(&cred.ID, &cred.KickUserID, &encAccess, &encRefresh, &cred.Expiry)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read linked Kick credential: %w", err)
	}
	if cred.AccessToken, err = r.decryptToken(encAccess); err != nil {
		return nil, fmt.Errorf("failed to decrypt linked Kick access token: %w", err)
	}
	if cred.RefreshToken, err = r.decryptToken(encRefresh); err != nil {
		return nil, fmt.Errorf("failed to decrypt linked Kick refresh token: %w", err)
	}
	return &cred, nil
}

// UpdateLinkedKickTokens writes a refreshed token pair back to a kick_oauth_tokens row.
// granted_scopes and kick_user_id are owned by the consent flow and left untouched.
func (r *UserRepository) UpdateLinkedKickTokens(ctx context.Context, id int64, accessToken, refreshToken string, expiry time.Time) error {
	encAccess, err := r.encryptToken(accessToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt access token: %w", err)
	}
	encRefresh, err := r.encryptToken(refreshToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt refresh token: %w", err)
	}
	if _, err := r.db.Exec(ctx, `
		UPDATE kick_oauth_tokens
		SET access_token = $1, refresh_token = $2, expiry = $3, encryption_version = 1, updated_at = NOW()
		WHERE id = $4`, encAccess, encRefresh, expiry.UTC(), id); err != nil {
		return fmt.Errorf("failed to update linked Kick tokens: %w", err)
	}
	return nil
}

// StoreFacebookPageToken stores the streamer's Page credential in
// facebook_oauth_tokens (migration 094), keyed (user_id, page_id). The page
// token obtained from a long-lived user token does not expire (ADR-0060), so
// there is no refresh-token column and no expiry to track: expiry is stored
// NULL and the row is replaced wholesale on every re-consent. granted_scopes
// is MERGED on conflict so a re-consent that grants fewer permissions never
// silently drops an earlier moderation grant — same invariant as
// StoreYouTubeToken.
func (r *UserRepository) StoreFacebookPageToken(ctx context.Context, userID, pageID, pageName, pageToken string, grantedScopes []string) error {
	if pageID == "" {
		return fmt.Errorf("page_id is required for storing Facebook tokens")
	}
	if pageToken == "" {
		return fmt.Errorf("page token is required for storing Facebook tokens")
	}

	encToken, err := r.encryptToken(pageToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt page token: %w", err)
	}
	if grantedScopes == nil {
		grantedScopes = []string{}
	}

	query := `
		INSERT INTO facebook_oauth_tokens (
			user_id, page_id, page_name, access_token, granted_scopes,
			encryption_version, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, 1, NOW(), NOW())
		ON CONFLICT (user_id, page_id)
		DO UPDATE SET
			page_name = EXCLUDED.page_name,
			access_token = EXCLUDED.access_token,
			granted_scopes = ARRAY(SELECT DISTINCT unnest(facebook_oauth_tokens.granted_scopes || EXCLUDED.granted_scopes)),
			encryption_version = EXCLUDED.encryption_version,
			updated_at = NOW()
	`

	if _, err := r.db.Exec(ctx, query, userID, pageID, pageName, encToken, grantedScopes); err != nil {
		return fmt.Errorf("failed to store Facebook page token: %w", err)
	}
	return nil
}

// StoreInstagramToken stores the streamer's Instagram credential in
// instagram_oauth_tokens (migration 096), keyed (user_id, ig_user_id). The
// stored token is the Page access token of the Page linked to the streamer's
// IG professional account. Like the Facebook page token (ADR-0060) it is
// obtained from a long-lived user token and does not expire, so expiresAt is
// stored NULL and the row is replaced wholesale on every re-consent.
// granted_scopes is MERGED on conflict so a re-consent that grants fewer
// permissions never silently drops an earlier grant — same invariant as
// StoreFacebookPageToken. expiresAt is non-nil only when the caller holds a
// genuinely expiring credential (e.g. a 60-day long-lived USER token), in
// which case token-refresh-service must treat the row as refreshable.
func (r *UserRepository) StoreInstagramToken(ctx context.Context, userID, igUserID, igUsername, accessToken string, expiresAt *time.Time, grantedScopes []string) error {
	if igUserID == "" {
		return fmt.Errorf("ig_user_id is required for storing Instagram tokens")
	}
	if accessToken == "" {
		return fmt.Errorf("access token is required for storing Instagram tokens")
	}

	encToken, err := r.encryptToken(accessToken)
	if err != nil {
		return fmt.Errorf("failed to encrypt instagram access token: %w", err)
	}
	if grantedScopes == nil {
		grantedScopes = []string{}
	}

	query := `
		INSERT INTO instagram_oauth_tokens (
			user_id, ig_user_id, ig_username, access_token, expires_at, granted_scopes,
			encryption_version, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, 1, NOW(), NOW())
		ON CONFLICT (user_id, ig_user_id)
		DO UPDATE SET
			ig_username = EXCLUDED.ig_username,
			access_token = EXCLUDED.access_token,
			expires_at = EXCLUDED.expires_at,
			granted_scopes = ARRAY(SELECT DISTINCT unnest(instagram_oauth_tokens.granted_scopes || EXCLUDED.granted_scopes)),
			encryption_version = EXCLUDED.encryption_version,
			updated_at = NOW()
	`

	if _, err := r.db.Exec(ctx, query, userID, igUserID, igUsername, encToken, expiresAt, grantedScopes); err != nil {
		return fmt.Errorf("failed to store Instagram token: %w", err)
	}
	return nil
}

// GetPlatformGrantedScopes returns the OAuth scopes the user currently holds FOR a
// specific platform, reading the authoritative source for that platform: the users row
// when the platform is the user's login provider, otherwise the per-link token table
// (twitch_oauth_tokens / kick_oauth_tokens / youtube_oauth_tokens). The opt-in
// moderation re-consent flow unions these with the requested moderation scopes so the
// consent URL asks for a SUPERSET — without injecting an UNRELATED platform's scopes
// (reading users.granted_scopes for a linked account would put, e.g., a YouTube login's
// scopes into a Twitch consent URL, which the provider rejects). Returns an empty slice
// (never an error) when the user holds no credential for the platform yet.
func (r *UserRepository) GetPlatformGrantedScopes(ctx context.Context, userID, platform string) ([]string, error) {
	var authProvider string
	if err := r.db.QueryRow(ctx, `SELECT auth_provider FROM users WHERE id = $1`, userID).Scan(&authProvider); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("failed to look up auth provider: %w", err)
	}
	if authProvider == platform {
		return r.GetGrantedScopes(ctx, userID)
	}

	// Linked account: the platform's grant lives in its per-link table. The table name
	// comes from a fixed allow-list (never user input), so the interpolation is safe.
	var table string
	switch platform {
	case "twitch":
		table = "twitch_oauth_tokens"
	case "kick":
		table = "kick_oauth_tokens"
	case "youtube":
		table = "youtube_oauth_tokens"
	default:
		return []string{}, nil
	}

	rows, err := r.db.Query(ctx, fmt.Sprintf(`SELECT granted_scopes FROM %s WHERE user_id = $1`, table), userID)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s granted scopes: %w", table, err)
	}
	defer rows.Close()

	seen := map[string]bool{}
	out := []string{}
	for rows.Next() {
		var scopes []string
		if err := rows.Scan(&scopes); err != nil {
			return nil, fmt.Errorf("failed to scan %s granted scopes: %w", table, err)
		}
		for _, s := range scopes {
			if s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate %s granted scopes: %w", table, err)
	}
	return out, nil
}

// SetOnboardingCompleted marks the first-run setup guide as finished/dismissed
// (completed=true → NOW()) or re-arms it (completed=false → NULL, used by the
// "restart onboarding" action in Settings). Returns the new column value.
func (r *UserRepository) SetOnboardingCompleted(ctx context.Context, userID string, completed bool) (*time.Time, error) {
	var completedAt *time.Time
	err := r.db.QueryRow(ctx, `
		UPDATE users
		SET onboarding_completed_at = CASE WHEN $2 THEN NOW() ELSE NULL END,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING onboarding_completed_at
	`, userID, completed).Scan(&completedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("failed to set onboarding completion: %w", err)
	}
	return completedAt, nil
}

// AcceptTos records that the user accepted the current Terms of Service and
// Privacy Policy. There is no way back to false through the API: the prompt is
// re-armed only by resetting the column in the database when the terms change.
func (r *UserRepository) AcceptTos(ctx context.Context, userID string) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE users
		SET tos_accepted = TRUE,
		    tos_accepted_at = NOW(),
		    updated_at = NOW()
		WHERE id = $1
	`, userID)
	if err != nil {
		return fmt.Errorf("failed to record terms acceptance: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrUserNotFound
	}
	return nil
}

func (r *UserRepository) scanUser(row pgx.Row) (*models.User, error) {
	user := &models.User{}
	var encryptedAccessToken, encryptedRefreshToken string
	// profile_image_url is a nullable TEXT column; scan into a pointer so a
	// NULL (e.g. accounts created without an avatar) does not fail the scan.
	var profileImageURL *string

	err := row.Scan(
		&user.ID, &user.TwitchID, &user.GoogleID, &user.KickID, &user.AuthProvider, &user.Username, &user.DisplayName,
		&profileImageURL, &user.IsAdmin, &user.IsPremium, &user.IsBetaTester, &user.IsAmbassador, &user.IsBanned, &user.BannedAt, &user.BannedReason, &user.BannedBy,
		&encryptedAccessToken, &encryptedRefreshToken,
		&user.TokenExpiresAt, &user.CreatedAt, &user.UpdatedAt, &user.OnboardingCompletedAt, &user.TosAccepted,
	)
	if err != nil {
		return nil, err
	}
	if profileImageURL != nil {
		user.ProfileImageURL = *profileImageURL
	}

	user.AccessToken, err = r.decryptToken(encryptedAccessToken)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt access token: %w", err)
	}

	user.RefreshToken, err = r.decryptToken(encryptedRefreshToken)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt refresh token: %w", err)
	}

	return user, nil
}

func (r *UserRepository) encryptToken(token string) (string, error) {
	if r.cipher == nil || token == "" {
		return token, nil
	}
	return r.cipher.Encrypt(token)
}

func (r *UserRepository) decryptToken(token string) (string, error) {
	if r.cipher == nil || token == "" {
		return token, nil
	}
	return r.cipher.Decrypt(token)
}

// adminUserSelect is one admin-listing row per user. It is metadata only: it
// deliberately does NOT select or decrypt the OAuth access/refresh tokens. The
// admin user list never uses them, and coupling the listing to token
// decryption meant a single account with a corrupt or legacy-plaintext token
// broke the entire endpoint with a 500. is_banned folds in bans that exist only
// as a banned platform id, and the overlay-setup counts back the "never set up
// an overlay" filter.
const adminUserSelect = `
SELECT u.id, u.twitch_id, u.google_id, u.kick_id, u.auth_provider, u.username, u.display_name, u.profile_image_url,
       u.is_admin, u.is_premium, u.is_beta_tester, u.is_ambassador, u.premium_admin_override_expires_at,
       amb.tagline AS ambassador_tagline, COALESCE(amb.sort_order, 0) AS ambassador_sort_order,
       (u.is_banned OR bpi.platform_id IS NOT NULL) AS is_banned,
       COALESCE(u.banned_at, bpi.banned_at) AS banned_at,
       COALESCE(u.banned_reason, bpi.reason) AS banned_reason,
       COALESCE(u.banned_by, bpi.banned_by) AS banned_by,
       u.created_at, u.updated_at,
       (SELECT COUNT(*) FROM overlays o WHERE o.user_id = u.id) AS overlays_count,
       (SELECT COUNT(*) FROM overlay_chat_sources s
          WHERE s.overlay_id IN (SELECT o.id FROM overlays o WHERE o.user_id = u.id)) AS sources_count
FROM users u
LEFT JOIN ambassador_showcase amb ON amb.user_id = u.id
LEFT JOIN LATERAL (
  SELECT bpi.platform_id, bpi.banned_at, bpi.reason, bpi.banned_by
  FROM banned_platform_ids bpi
  WHERE bpi.is_active = true AND (
    (bpi.platform = 'twitch' AND bpi.platform_id = u.twitch_id) OR
    (bpi.platform = 'youtube' AND bpi.platform_id = u.google_id) OR
    (bpi.platform = 'kick' AND bpi.platform_id = u.kick_id)
  )
  LIMIT 1
) bpi ON true
`

// userStatusFilters are the admin Users page tabs other than "all", each as a
// condition over an adminUserSelect row aliased x. CountUsers counts every tab
// from this one list, so a tab's count and its listing cannot disagree.
var userStatusFilters = []struct{ name, cond string }{
	{"active", "NOT x.is_banned"},
	{"banned", "x.is_banned"},
	{"premium", "x.is_premium"},
	{"beta", "x.is_beta_tester"},
	{"unconfigured", "x.sources_count = 0"},
}

// UserListFilter narrows the admin user listing. Query is a case-insensitive
// literal substring match on username, display name, id and the platform ids;
// Status is one of the userStatusFilters names ("" or unknown means all).
type UserListFilter struct {
	Query  string
	Status string
}

// likeContains turns s into an ILIKE pattern that matches it as a literal
// substring: usernames are full of underscores, which LIKE would otherwise read
// as a single-character wildcard.
func likeContains(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s) + "%"
}

// userSearch returns the free-text search as a condition over $1 plus its
// argument, or nothing when there is no search.
func userSearch(query string) ([]string, []any) {
	if query == "" {
		return nil, nil
	}
	return []string{`(x.username ILIKE $1 OR x.display_name ILIKE $1 OR x.id::text ILIKE $1
		OR x.twitch_id ILIKE $1 OR x.google_id ILIKE $1 OR x.kick_id ILIKE $1)`}, []any{likeContains(query)}
}

// sqlWhere ANDs conds into a WHERE clause, or returns "" when there are none.
func sqlWhere(conds []string) string {
	if len(conds) == 0 {
		return ""
	}
	return "WHERE " + strings.Join(conds, " AND ")
}

// ListUsers returns one page of users matching filter, newest first (admin only).
func (r *UserRepository) ListUsers(ctx context.Context, filter UserListFilter, limit, offset int) ([]*models.User, error) {
	conds, args := userSearch(filter.Query)
	for _, f := range userStatusFilters {
		if f.name == filter.Status {
			conds = append(conds, f.cond)
		}
	}
	// id breaks created_at ties so consecutive pages neither repeat nor skip rows.
	query := fmt.Sprintf(`SELECT * FROM (%s) x %s ORDER BY x.created_at DESC, x.id LIMIT $%d OFFSET $%d`,
		adminUserSelect, sqlWhere(conds), len(args)+1, len(args)+2)
	args = append(args, limit, offset)

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to list users: %w", err)
	}
	defer rows.Close()

	var users []*models.User
	for rows.Next() {
		var user models.User
		// profile_image_url is a nullable TEXT column; scan into a pointer so a
		// NULL (e.g. accounts created without an avatar) does not fail the scan.
		var profileImageURL *string

		err := rows.Scan(
			&user.ID, &user.TwitchID, &user.GoogleID, &user.KickID, &user.AuthProvider,
			&user.Username, &user.DisplayName, &profileImageURL,
			&user.IsAdmin, &user.IsPremium, &user.IsBetaTester, &user.IsAmbassador, &user.PremiumExpiresAt,
			&user.AmbassadorTagline, &user.AmbassadorSortOrder,
			&user.IsBanned, &user.BannedAt, &user.BannedReason, &user.BannedBy,
			&user.CreatedAt, &user.UpdatedAt,
			&user.OverlaysCount, &user.SourcesCount,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan user: %w", err)
		}
		if profileImageURL != nil {
			user.ProfileImageURL = *profileImageURL
		}
		users = append(users, &user)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating users: %w", err)
	}

	return users, nil
}

// CountUsers returns how many users match the free-text search in total
// ("all") and in each userStatusFilters tab, in a single pass (admin only).
func (r *UserRepository) CountUsers(ctx context.Context, query string) (map[string]int, error) {
	conds, args := userSearch(query)
	cols := "COUNT(*)"
	for _, f := range userStatusFilters {
		cols += ", COUNT(*) FILTER (WHERE " + f.cond + ")"
	}
	vals := make([]int, len(userStatusFilters)+1)
	dest := make([]any, len(vals))
	for i := range vals {
		dest[i] = &vals[i]
	}
	sql := fmt.Sprintf(`SELECT %s FROM (%s) x %s`, cols, adminUserSelect, sqlWhere(conds))
	if err := r.db.QueryRow(ctx, sql, args...).Scan(dest...); err != nil {
		return nil, fmt.Errorf("failed to count users: %w", err)
	}
	counts := map[string]int{"all": vals[0]}
	for i, f := range userStatusFilters {
		counts[f.name] = vals[i+1]
	}
	return counts, nil
}

// GetUserByID retrieves a user by their ID (admin only)
func (r *UserRepository) GetUserByID(ctx context.Context, userID string) (*models.User, error) {
	query := `
SELECT u.id, u.twitch_id, u.google_id, u.kick_id, u.auth_provider, u.username, u.display_name, u.profile_image_url,
       u.is_admin, u.is_premium, u.is_beta_tester, u.is_ambassador,
       (u.is_banned OR bpi.platform_id IS NOT NULL) AS is_banned,
       COALESCE(u.banned_at, bpi.banned_at) AS banned_at,
       COALESCE(u.banned_reason, bpi.reason) AS banned_reason,
       COALESCE(u.banned_by, bpi.banned_by) AS banned_by,
       u.access_token, u.refresh_token, u.token_expires_at, u.created_at, u.updated_at, u.onboarding_completed_at, u.tos_accepted
FROM users u
LEFT JOIN LATERAL (
  SELECT bpi.platform_id, bpi.banned_at, bpi.reason, bpi.banned_by
  FROM banned_platform_ids bpi
  WHERE bpi.is_active = true AND (
    (bpi.platform = 'twitch' AND bpi.platform_id = u.twitch_id) OR
    (bpi.platform = 'youtube' AND bpi.platform_id = u.google_id) OR
    (bpi.platform = 'kick' AND bpi.platform_id = u.kick_id)
  )
  LIMIT 1
) bpi ON true
WHERE u.id = $1
`

	user, err := r.scanUser(r.db.QueryRow(ctx, query, userID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("failed to get user by ID: %w", err)
	}

	return user, nil
}

// BanUser bans a user account and deactivates their overlays/sources
func (r *UserRepository) BanUser(ctx context.Context, userID, adminID, reason string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	// Update user ban status
	_, err = tx.Exec(ctx, `
		UPDATE users
		SET is_banned = true,
			banned_at = NOW(),
			banned_reason = $1,
			banned_by = $2
		WHERE id = $3
	`, reason, adminID, userID)
	if err != nil {
		return fmt.Errorf("failed to ban user: %w", err)
	}

	// Deactivate all overlays for this user
	_, err = tx.Exec(ctx, `
		UPDATE overlays
		SET is_active = false
		WHERE user_id = $1
	`, userID)
	if err != nil {
		return fmt.Errorf("failed to deactivate overlays: %w", err)
	}

	// Deactivate all sources for this user's overlays
	_, err = tx.Exec(ctx, `
		UPDATE overlay_chat_sources
		SET is_active = false
		WHERE overlay_id IN (SELECT id FROM overlays WHERE user_id = $1)
	`, userID)
	if err != nil {
		return fmt.Errorf("failed to deactivate sources: %w", err)
	}

	return tx.Commit(ctx)
}

// UnbanUser removes ban from user account (overlays remain inactive - manual reactivation)
func (r *UserRepository) UnbanUser(ctx context.Context, userID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		UPDATE users
		SET is_banned = false,
			banned_at = NULL,
			banned_reason = NULL,
			banned_by = NULL
		WHERE id = $1
	`, userID)
	if err != nil {
		return fmt.Errorf("failed to unban user: %w", err)
	}

	// Also deactivate any active platform-level bans for this user's platform IDs
	_, err = tx.Exec(ctx, `
		UPDATE banned_platform_ids bpi
		SET is_active = false, unbanned_at = NOW()
		FROM users u
		WHERE u.id = $1
		  AND bpi.is_active = true
		  AND (
		    (bpi.platform = 'twitch'   AND bpi.platform_id = u.twitch_id) OR
		    (bpi.platform = 'youtube'  AND bpi.platform_id = u.google_id) OR
		    (bpi.platform = 'kick'     AND bpi.platform_id = u.kick_id)
		  )
	`, userID)
	if err != nil {
		return fmt.Errorf("failed to deactivate platform bans: %w", err)
	}

	return tx.Commit(ctx)
}

// GetBannedUsers returns list of banned users with pagination
func (r *UserRepository) GetBannedUsers(ctx context.Context, limit, offset int) ([]*models.User, error) {
	query := `
		SELECT id, username, display_name, is_banned, banned_at, banned_reason, banned_by
		FROM users
		WHERE is_banned = true
		ORDER BY banned_at DESC
		LIMIT $1 OFFSET $2
	`
	rows, err := r.db.Query(ctx, query, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("failed to query banned users: %w", err)
	}
	defer rows.Close()

	var users []*models.User
	for rows.Next() {
		var u models.User
		err := rows.Scan(&u.ID, &u.Username, &u.DisplayName, &u.IsBanned, &u.BannedAt, &u.BannedReason, &u.BannedBy)
		if err != nil {
			return nil, fmt.Errorf("failed to scan banned user: %w", err)
		}
		users = append(users, &u)
	}
	return users, nil
}

// BanPlatformID adds platform ID to ban list
func (r *UserRepository) BanPlatformID(ctx context.Context, platform, platformID, adminID, reason string) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO banned_platform_ids (platform, platform_id, banned_by, reason)
		VALUES ($1, $2, $3, $4)
	`, platform, platformID, adminID, reason)
	if err != nil {
		return fmt.Errorf("failed to ban platform ID: %w", err)
	}
	return nil
}

// FindExistingUserBySource checks if any existing user has an overlay chat source
// with the given platform and channel_id. Returns the owning user's username if
// found, empty string otherwise. This is used during registration to detect
// duplicate accounts (same streamer registering via different platforms).
// Shared overlay sources (platform='shared_overlay') are excluded.
func (r *UserRepository) FindExistingUserBySource(ctx context.Context, platform, channelID string) (string, error) {
	query := `
		SELECT u.username
		FROM overlay_chat_sources ocs
		JOIN overlays o ON ocs.overlay_id = o.id
		JOIN users u ON o.user_id = u.id
		WHERE ocs.platform = $1
		  AND LOWER(ocs.channel_id) = LOWER($2)
		  AND ocs.platform != 'shared_overlay'
		LIMIT 1
	`

	var username string
	err := r.db.QueryRow(ctx, query, platform, channelID).Scan(&username)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("failed to check for existing user by source: %w", err)
	}

	return username, nil
}

// CountByAuthProvider returns the number of users per auth_provider.
// The result is a map from provider name (e.g. "twitch", "youtube", "kick") to count.
func (r *UserRepository) CountByAuthProvider(ctx context.Context) (map[string]int64, error) {
	rows, err := r.db.Query(ctx, `SELECT auth_provider, COUNT(*) FROM users GROUP BY auth_provider`)
	if err != nil {
		return nil, fmt.Errorf("failed to count users by auth_provider: %w", err)
	}
	defer rows.Close()

	counts := make(map[string]int64)
	for rows.Next() {
		var provider string
		var count int64
		if err := rows.Scan(&provider, &count); err != nil {
			return nil, fmt.Errorf("failed to scan user count row: %w", err)
		}
		counts[provider] = count
	}
	return counts, rows.Err()
}

// GetLendingStat returns the stored value for a landing_stats key, 0 when the
// row is absent. Implements the usage.allTimeStore port.
func (r *UserRepository) GetLendingStat(ctx context.Context, key string) (int64, error) {
	var value int64
	if err := r.db.QueryRow(ctx,
		`SELECT value FROM landing_stats WHERE key = $1`, key,
	).Scan(&value); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("failed to read landing stat %q: %w", key, err)
	}
	return value, nil
}

// SetLandingStat overwrites a landing_stats row. Implements the
// usage.allTimeStore port.
func (r *UserRepository) SetLandingStat(ctx context.Context, key string, value int64) error {
	if _, err := r.db.Exec(ctx, `
		INSERT INTO landing_stats (key, value, updated_at)
		VALUES ($1, $2, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()
	`, key, value); err != nil {
		return fmt.Errorf("failed to write landing stat %q: %w", key, err)
	}
	return nil
}

// IsPlatformIDBanned checks if a platform ID is banned
func (r *UserRepository) IsPlatformIDBanned(ctx context.Context, platform, platformID string) (bool, error) {
	var exists bool
	err := r.db.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM banned_platform_ids
			WHERE platform = $1 AND platform_id = $2 AND is_active = true
		)
	`, platform, platformID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("failed to check platform ban: %w", err)
	}
	return exists, nil
}
