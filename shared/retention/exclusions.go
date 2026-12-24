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

// Package retention holds the platform accounts whose owner objected to being
// recorded (ADR-0096). Services ask it before they write a record about a chatter.
package retention

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.uber.org/zap"
)

const (
	refreshInterval = 60 * time.Second
	loadTimeout     = 10 * time.Second
	undefinedTable  = "42P01"
)

// Querier is the part of pgxpool.Pool this package uses.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Exclusions is an in-memory copy of the retention_exclusions table. A nil
// *Exclusions excludes nobody.
type Exclusions struct {
	db  Querier
	log *zap.Logger
	// accounts maps an excluded {platform, user id} to its exclude_engagement flag.
	accounts atomic.Pointer[map[[2]string]bool]
}

// Start loads the exclusions and refreshes them every minute until ctx ends. It
// fails when the first load does, because running without the list would record
// people who objected. A later failed refresh keeps the last list.
func Start(ctx context.Context, db Querier, log *zap.Logger) (*Exclusions, error) {
	e := &Exclusions{db: db, log: log}
	if err := e.load(ctx); err != nil {
		return nil, err
	}
	go e.run(ctx)
	return e, nil
}

func (e *Exclusions) run(ctx context.Context) {
	ticker := time.NewTicker(refreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := e.load(ctx); err != nil && ctx.Err() == nil {
				e.log.Error("Refreshing retention exclusions failed, keeping the last list", zap.Error(err))
			}
		}
	}
}

func (e *Exclusions) load(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()

	accounts := map[[2]string]bool{}
	rows, err := e.db.Query(ctx, `SELECT platform, platform_user_id, exclude_engagement FROM retention_exclusions`)
	if err == nil {
		var a [2]string
		var engagement bool
		_, err = pgx.ForEachRow(rows, []any{&a[0], &a[1], &engagement}, func() error {
			accounts[a] = engagement
			return nil
		})
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == undefinedTable && e.accounts.Load() == nil {
		// During a rollout a service can start before migration 132 ran. No table
		// means nobody has been excluded yet; the next refresh finds it.
		e.log.Warn("retention_exclusions does not exist yet, excluding nobody")
	} else if err != nil {
		return fmt.Errorf("load retention exclusions: %w", err)
	}
	e.accounts.Store(&accounts)
	return nil
}

// ExcludesHistory reports whether the account must not appear in the alert log or
// on a leaderboard.
func (e *Exclusions) ExcludesHistory(platform, userID string) bool {
	_, found := e.lookup(platform, userID)
	return found
}

// ExcludesEngagement reports whether chat activity must not create votes,
// predictions or points for the account.
func (e *Exclusions) ExcludesEngagement(platform, userID string) bool {
	engagement, _ := e.lookup(platform, userID)
	return engagement
}

func (e *Exclusions) lookup(platform, userID string) (engagement, found bool) {
	if e == nil {
		return false, false
	}
	engagement, found = (*e.accounts.Load())[[2]string{platform, userID}]
	return engagement, found
}

// NewStatic returns a fixed list for tests. Keys are {platform, user id}, values the
// exclude_engagement flag.
func NewStatic(accounts map[[2]string]bool) *Exclusions {
	e := &Exclusions{log: zap.NewNop()}
	e.accounts.Store(&accounts)
	return e
}
