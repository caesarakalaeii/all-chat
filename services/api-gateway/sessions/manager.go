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

package sessions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

const (
	// SessionKeyPrefix is the Redis key prefix for active sessions
	SessionKeyPrefix = "session:active:"

	// SessionTTL is how long to keep session data in Redis
	SessionTTL = 24 * time.Hour

	// holdersKeyPrefix keys a sorted set of the gateway pods that currently hold
	// a WebSocket for the overlay (member = pod ID, score = last heartbeat unix
	// time). The session is shared across pods, so only the last pod to let go
	// may end it.
	holdersKeyPrefix = "session:holders:"

	// holderStaleAfter drops a holder whose pod stopped heartbeating (crashed
	// without RemoveHolder). Matches the default overlay:connected TTL, which
	// the same heartbeat refreshes every 2 minutes.
	holderStaleAfter = 10 * time.Minute
)

// parseSessionTime safely parses RFC3339 time with validation
func parseSessionTime(timeStr string, fieldName string) (time.Time, error) {
	if timeStr == "" {
		return time.Time{}, fmt.Errorf("%s is empty", fieldName)
	}

	parsed, err := time.Parse(time.RFC3339, timeStr)
	if err != nil {
		return time.Time{}, fmt.Errorf("failed to parse %s: %w", fieldName, err)
	}

	if parsed.IsZero() {
		return time.Time{}, fmt.Errorf("%s is zero value", fieldName)
	}

	return parsed, nil
}

// withinGrace reports whether an ENDING session's ending_at (as read from the
// hash, hence the empty interface) is recent enough for a reconnect to resume
// it. An unreadable ending_at counts as within grace: the alternative is
// ending a session that may still be live, and a stretched session is the
// lesser error of the two.
func withinGrace(endingAt any, gracePeriod time.Duration) bool {
	s, ok := endingAt.(string)
	if !ok {
		return true
	}
	t, err := time.Parse(time.RFC3339, s)
	return err != nil || time.Since(t) < gracePeriod
}

// validateStartedAt checks if time is valid for duration calculation
func validateStartedAt(t time.Time) error {
	if t.IsZero() {
		return fmt.Errorf("started_at is zero value")
	}

	// Sanity check: reject times before 2020 or in future
	minTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	maxTime := time.Now().UTC().Add(1 * time.Hour)

	if t.Before(minTime) {
		return fmt.Errorf("started_at before 2020: %s", t.Format(time.RFC3339))
	}

	if t.After(maxTime) {
		return fmt.Errorf("started_at in future: %s", t.Format(time.RFC3339))
	}

	return nil
}

// SessionInfo represents the active session information
type SessionInfo struct {
	SessionID   string    `json:"session_id"`
	StartedAt   time.Time `json:"started_at"`
	State       string    `json:"state"` // ACTIVE, ENDING, COMPLETED
	EventCount  int       `json:"event_count"`
	LastEventAt time.Time `json:"last_event_at,omitempty"`
}

// SessionManager manages stream session lifecycle
type SessionManager struct {
	redis  *redis.Client
	db     *pgxpool.Pool
	logger *zap.Logger
	podID  string
	// gracePeriod is how long a session survives with no connection on any pod
	// before it ends; a reconnect inside it resumes the same stream session.
	gracePeriod time.Duration
}

// NewSessionManager creates a new session manager. db may be nil — DB writes
// are then skipped (this module has no testcontainers harness, so the tests
// construct the manager without a pool); Redis is the source of truth either way.
func NewSessionManager(redis *redis.Client, db *pgxpool.Pool, logger *zap.Logger, gracePeriod time.Duration) *SessionManager {
	return &SessionManager{
		redis:       redis,
		db:          db,
		logger:      logger,
		podID:       podIdentity(),
		gracePeriod: gracePeriod,
	}
}

// podIdentity names this gateway replica in the holders set. Kubernetes sets
// HOSTNAME to the pod name; the PID fallback only matters outside a pod.
func podIdentity() string {
	if h := os.Getenv("HOSTNAME"); h != "" {
		return h
	}
	return "pid-" + strconv.Itoa(os.Getpid())
}

// AddHolder records that this pod holds a connection for the overlay. Called
// when the pod's pool for the overlay is created and on every heartbeat.
func (sm *SessionManager) AddHolder(ctx context.Context, overlayIDs ...string) {
	if len(overlayIDs) == 0 {
		return
	}
	now := float64(time.Now().Unix())
	pipe := sm.redis.Pipeline()
	for _, overlayID := range overlayIDs {
		key := holdersKeyPrefix + overlayID
		pipe.ZAdd(ctx, key, redis.Z{Score: now, Member: sm.podID})
		pipe.Expire(ctx, key, holderStaleAfter)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		sm.logger.Warn("Failed to record session holders",
			zap.Int("count", len(overlayIDs)),
			zap.Error(err),
		)
	}
}

// RemoveHolder records that this pod no longer holds a connection for the overlay.
func (sm *SessionManager) RemoveHolder(ctx context.Context, overlayID string) {
	if err := sm.redis.ZRem(ctx, holdersKeyPrefix+overlayID, sm.podID).Err(); err != nil {
		sm.logger.Warn("Failed to remove session holder",
			zap.String("overlay_id", overlayID),
			zap.Error(err),
		)
	}
}

// isHeld reports whether any pod still holds a connection for the overlay,
// pruning holders whose pod stopped heartbeating.
func (sm *SessionManager) isHeld(ctx context.Context, overlayID string) (bool, error) {
	key := holdersKeyPrefix + overlayID
	cutoff := strconv.FormatInt(time.Now().Add(-holderStaleAfter).Unix(), 10)
	if err := sm.redis.ZRemRangeByScore(ctx, key, "-inf", "("+cutoff).Err(); err != nil {
		return false, err
	}
	n, err := sm.redis.ZCard(ctx, key).Result()
	return n > 0, err
}

// EnsureSession creates a session if none exists for this overlay.
//
// Creation is claimed atomically with HSetNX on session_id, so two concurrent
// calls for the same overlay (e.g. two WebSockets connecting at once) produce
// exactly one session: the loser sees the winner's claim and returns without
// touching Redis or the database. Without the claim both calls raced the
// exists-check and left a second orphaned ACTIVE row in stream_sessions.
func (sm *SessionManager) EnsureSession(ctx context.Context, overlayID string) error {
	key := SessionKeyPrefix + overlayID

	// Check if session already exists
	exists, err := sm.redis.Exists(ctx, key).Result()
	if err != nil {
		return fmt.Errorf("failed to check session existence: %w", err)
	}

	if exists > 0 {
		fields, err := sm.redis.HMGet(ctx, key, "session_id", "state", "ending_at").Result()
		if err != nil {
			return fmt.Errorf("failed to read session: %w", err)
		}
		sessionID, _ := fields[0].(string)
		switch {
		case sessionID == "":
			// A hash with no session_id is debris from a reconnect that raced
			// EndSession's Del (see CancelGracePeriod and the message-processor
			// capture script). Left alone it blocks this overlay forever: the
			// branch below would read it as an active session, nothing ever
			// ends it, and the heartbeat keeps renewing its TTL. Drop it and
			// fall through to the claim path, which repairs stuck production
			// keys on the next connect.
			sm.logger.Warn("Repairing session hash without session_id",
				zap.String("overlay_id", overlayID),
			)
			if err := sm.redis.Del(ctx, key).Err(); err != nil {
				return fmt.Errorf("failed to delete broken session hash: %w", err)
			}
		case fields[1] != "ENDING":
			return nil // Session already active
		case withinGrace(fields[2], sm.gracePeriod):
			resumed, err := sm.cancelGracePeriod(ctx, overlayID)
			if err != nil || resumed {
				return err
			}
			// EndSession deleted the key between the read above and the
			// script, so there is no session left to resume: fall through
			// to creating one.
		default:
			// The grace period elapsed without its timer firing, because the
			// pod that started it died. A reconnect this late must start a new
			// stream session, not stretch the old one across both streams.
			if err := sm.EndSession(ctx, overlayID); err != nil {
				return err
			}
		}
	}

	// Create new session
	sessionID := uuid.New().String()
	startedAt := time.Now().UTC()

	session := SessionInfo{
		SessionID:  sessionID,
		StartedAt:  startedAt,
		State:      "ACTIVE",
		EventCount: 0,
	}

	// Atomically claim creation: only the first caller to arrive at an empty key
	// wins. A concurrent EnsureSession that already claimed the field returns 0
	// here and takes the loser path below.
	claimed, err := sm.redis.HSetNX(ctx, key, "session_id", sessionID).Result()
	if err != nil {
		return fmt.Errorf("failed to claim session: %w", err)
	}
	if !claimed {
		// Lost the race: the winner (or an interloper between the Exists check
		// and the claim) owns the session. Nothing to write.
		return nil
	}

	sessionJSON, err := json.Marshal(session)
	if err != nil {
		// Unreachable for SessionInfo (plain string/time/int fields), but
		// the claim is already held: release it so the key cannot strand.
		sm.redis.Del(context.WithoutCancel(ctx), key)
		return fmt.Errorf("failed to marshal session: %w", err)
	}

	// Store session in Redis as hash. session_id is already set by the claim;
	// these writes only happen on the winner, so they cannot clobber another
	// caller's session.
	pipe := sm.redis.Pipeline()
	pipe.HSet(ctx, key, "started_at", startedAt.Format(time.RFC3339))
	pipe.HSet(ctx, key, "state", "ACTIVE")
	pipe.HSet(ctx, key, "event_count", 0)
	pipe.Expire(ctx, key, SessionTTL)

	if _, err := pipe.Exec(ctx); err != nil {
		// Release the claim: the hash is half-written (session_id without
		// started_at, state or TTL) and every later call would treat the key
		// as an active session forever. Deleting lets the next reconnect
		// claim again.
		// context.WithoutCancel: if Exec failed because ctx was cancelled,
		// the cleanup Del must still run or the half-written key sticks.
		if delErr := sm.redis.Del(context.WithoutCancel(ctx), key).Err(); delErr != nil {
			sm.logger.Error("Failed to release session claim after Redis write failure",
				zap.String("overlay_id", overlayID),
				zap.Error(delErr),
			)
		}
		return fmt.Errorf("failed to create session in Redis: %w", err)
	}
	if sm.db != nil {
		query := `
			INSERT INTO stream_sessions (id, overlay_id, started_at, state)
			VALUES ($1, $2, $3, $4)
		`
		if _, err := sm.db.Exec(ctx, query, sessionID, overlayID, startedAt, "ACTIVE"); err != nil {
			sm.logger.Error("Failed to create session in database",
				zap.String("session_id", sessionID),
				zap.String("overlay_id", overlayID),
				zap.Error(err),
			)
			// Continue even if DB insert fails - Redis is source of truth
		}
	}

	sm.logger.Info("Created new session",
		zap.String("session_id", sessionID),
		zap.String("overlay_id", overlayID),
		zap.String("session_json", string(sessionJSON)),
	)

	return nil
}

// StartGracePeriod transitions session to ENDING state
func (sm *SessionManager) StartGracePeriod(ctx context.Context, overlayID string) error {
	key := SessionKeyPrefix + overlayID

	// Only transition to ENDING if a real session (with session_id) exists.
	// Writing state=ENDING on a non-existent key creates a partial hash that
	// has no session_id, corrupting credit-roll capture for the next connection.
	sessionID, err := sm.redis.HGet(ctx, key, "session_id").Result()
	if err == redis.Nil || sessionID == "" {
		// No active session to end
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to check session existence: %w", err)
	}

	// Another pod still serves the overlay: the stream is not ending.
	if held, err := sm.isHeld(ctx, overlayID); err != nil || held {
		return err
	}

	// Update state to ENDING and refresh TTL
	pipe := sm.redis.Pipeline()
	pipe.HSet(ctx, key, "state", "ENDING")
	pipe.HSet(ctx, key, "ending_at", time.Now().UTC().Format(time.RFC3339))
	pipe.Expire(ctx, key, SessionTTL)

	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("failed to update session state to ENDING: %w", err)
	}

	sm.logger.Info("Session entering grace period",
		zap.String("overlay_id", overlayID),
		zap.Duration("grace_period", sm.gracePeriod),
	)

	return nil
}

// reactivateSessionScript flips a session back to ACTIVE, but only if the hash
// still holds a session_id. As a plain pipeline the three writes recreated a
// key that EndSession had just deleted on another pod, leaving {state: ACTIVE}
// with a 24h TTL and no session_id — a hash that blocks every later session for
// the overlay. A script rather than WATCH/MULTI because miniredis runs EVAL the
// same way the server does and it needs no retry loop.
//
// Returns 1 when it reactivated, 0 when the session was gone.
var reactivateSessionScript = redis.NewScript(`
if redis.call("HEXISTS", KEYS[1], "session_id") == 0 then
  return 0
end
redis.call("HSET", KEYS[1], "state", "ACTIVE")
redis.call("HDEL", KEYS[1], "ending_at")
redis.call("EXPIRE", KEYS[1], ARGV[1])
return 1
`)

// CancelGracePeriod transitions session back to ACTIVE (reconnect). A session
// that no longer exists stays gone.
func (sm *SessionManager) CancelGracePeriod(ctx context.Context, overlayID string) error {
	_, err := sm.cancelGracePeriod(ctx, overlayID)
	return err
}

// cancelGracePeriod reports whether it found a session to reactivate, so
// EnsureSession can create a new one when it did not.
func (sm *SessionManager) cancelGracePeriod(ctx context.Context, overlayID string) (bool, error) {
	key := SessionKeyPrefix + overlayID

	reactivated, err := reactivateSessionScript.Run(
		ctx, sm.redis, []string{key}, int(SessionTTL.Seconds()),
	).Bool()
	if err != nil {
		return false, fmt.Errorf("failed to update session state to ACTIVE: %w", err)
	}
	if !reactivated {
		// EndSession won the race and deleted the key. Recreating it here
		// would leave a hash with no session_id that blocks the overlay.
		sm.logger.Info("Session ended before the reconnect could resume it",
			zap.String("overlay_id", overlayID),
		)
		return false, nil
	}

	sm.logger.Info("Session grace period cancelled (reconnected)",
		zap.String("overlay_id", overlayID),
	)

	return true, nil
}

// RefreshTTLs extends the active session Redis TTL for a batch of still-connected
// overlays in a single round trip. The session hash is otherwise only given a TTL
// on create and on grace-period transitions, so a continuously-connected overlay
// (e.g. a 24/7 OBS tab) would lose its hash after SessionTTL even while still
// connected — taking started_at (the "connected since" signal) with it. Called
// from the connection heartbeat. A no-op for keys that do not exist (Expire
// returns false without error).
func (sm *SessionManager) RefreshTTLs(ctx context.Context, overlayIDs []string) {
	if len(overlayIDs) == 0 {
		return
	}
	pipe := sm.redis.Pipeline()
	for _, overlayID := range overlayIDs {
		pipe.Expire(ctx, SessionKeyPrefix+overlayID, SessionTTL)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		sm.logger.Warn("Failed to refresh session TTLs",
			zap.Int("count", len(overlayIDs)),
			zap.Error(err),
		)
	}
}

// EndSessionIfIdle ends the session unless another pod still holds a
// connection for the overlay. Called when this pod's end grace expires.
func (sm *SessionManager) EndSessionIfIdle(ctx context.Context, overlayID string) error {
	held, err := sm.isHeld(ctx, overlayID)
	if err != nil {
		return fmt.Errorf("failed to check session holders: %w", err)
	}
	if held {
		return nil
	}
	return sm.EndSession(ctx, overlayID)
}

// EndSession transitions to COMPLETED and archives to database
func (sm *SessionManager) EndSession(ctx context.Context, overlayID string) error {
	key := SessionKeyPrefix + overlayID

	// Get session info before deleting
	sessionID, err := sm.redis.HGet(ctx, key, "session_id").Result()
	if err != nil {
		if err == redis.Nil {
			// Session already ended or doesn't exist
			return nil
		}
		return fmt.Errorf("failed to get session_id: %w", err)
	}

	startedAtStr, err := sm.redis.HGet(ctx, key, "started_at").Result()
	if err != nil {
		return fmt.Errorf("failed to get started_at: %w", err)
	}

	eventCountStr, err := sm.redis.HGet(ctx, key, "event_count").Result()
	if err != nil && err != redis.Nil {
		return fmt.Errorf("failed to get event_count: %w", err)
	}

	var eventCount int
	if eventCountStr != "" {
		fmt.Sscanf(eventCountStr, "%d", &eventCount)
	}

	startedAt, err := parseSessionTime(startedAtStr, "started_at")
	if err != nil {
		sm.logger.Error("Failed to parse started_at, using fallback",
			zap.String("session_id", sessionID),
			zap.Error(err),
		)
		// Fallback: use minimal duration for DB record
		startedAt = time.Now().UTC().Add(-1 * time.Minute)
	}
	endedAt := time.Now().UTC()
	duration := endedAt.Sub(startedAt)

	// Update session in database
	if sm.db != nil {
		query := `
			UPDATE stream_sessions
			SET state = $1, ended_at = $2, total_events = $3, updated_at = NOW()
			WHERE id = $4
		`
		if _, err := sm.db.Exec(ctx, query, "COMPLETED", endedAt, eventCount, sessionID); err != nil {
			sm.logger.Error("Failed to update session in database",
				zap.String("session_id", sessionID),
				zap.Error(err),
			)
			// Continue even if DB update fails
		}
	}

	// Delete session from Redis
	if err := sm.redis.Del(ctx, key).Err(); err != nil {
		return fmt.Errorf("failed to delete session from Redis: %w", err)
	}

	sm.logger.Info("Session ended",
		zap.String("session_id", sessionID),
		zap.String("overlay_id", overlayID),
		zap.Duration("duration", duration),
		zap.Int("event_count", eventCount),
	)

	return nil
}

// GetActiveSession retrieves current session for overlay
func (sm *SessionManager) GetActiveSession(ctx context.Context, overlayID string) (*SessionInfo, error) {
	key := SessionKeyPrefix + overlayID

	// Get all session fields
	result, err := sm.redis.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, fmt.Errorf("failed to get session: %w", err)
	}

	if len(result) == 0 {
		return nil, fmt.Errorf("no active session found")
	}

	session := &SessionInfo{
		SessionID: result["session_id"],
		State:     result["state"],
	}

	// started_at is required
	startedAtStr, ok := result["started_at"]
	if !ok {
		return nil, fmt.Errorf("started_at missing from session")
	}

	startedAt, err := parseSessionTime(startedAtStr, "started_at")
	if err != nil {
		sm.logger.Error("Invalid started_at in session",
			zap.String("overlay_id", overlayID),
			zap.Error(err),
		)
		return nil, fmt.Errorf("invalid started_at: %w", err)
	}

	if err := validateStartedAt(startedAt); err != nil {
		return nil, fmt.Errorf("started_at validation failed: %w", err)
	}

	session.StartedAt = startedAt

	if eventCountStr, ok := result["event_count"]; ok {
		fmt.Sscanf(eventCountStr, "%d", &session.EventCount)
	}

	if lastEventAtStr, ok := result["last_event_at"]; ok && lastEventAtStr != "" {
		lastEventAt, _ := time.Parse(time.RFC3339, lastEventAtStr)
		session.LastEventAt = lastEventAt
	}

	return session, nil
}
