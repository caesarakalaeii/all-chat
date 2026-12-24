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

//go:build integration

package repository_test

import (
	"context"
	"testing"

	"github.com/caesar/all-chat/services/engagement-service/repository"
	"github.com/caesar/all-chat/shared/retention"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestRetentionExclusion_NoViewerFromChat reads the real retention_exclusions table
// (ADR-0096): chat activity of an excluded account creates no viewer, while an account
// excluded from the alert log and leaderboards only still gets one.
func TestRetentionExclusion_NoViewerFromChat(t *testing.T) {
	pool := newTestDB(t)
	ctx := context.Background()
	excluded, historyOnly := "rx-"+uuid.NewString(), "rx-"+uuid.NewString()
	t.Cleanup(func() {
		pool.Exec(ctx, `DELETE FROM viewers WHERE id IN (SELECT viewer_id FROM viewer_platform_identities
			WHERE platform_user_id = ANY($1))`, []string{excluded, historyOnly})
		pool.Exec(ctx, `DELETE FROM retention_exclusions WHERE platform_user_id = ANY($1)`, []string{excluded, historyOnly})
	})
	_, err := pool.Exec(ctx, `INSERT INTO retention_exclusions (platform, platform_user_id, exclude_engagement)
		VALUES ('twitch', $1, TRUE), ('twitch', $2, FALSE)`, excluded, historyOnly)
	require.NoError(t, err)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	exclusions, err := retention.Start(runCtx, pool, zap.NewNop())
	require.NoError(t, err)
	repo := repository.New(pool)
	repo.SetExclusions(exclusions)

	_, err = repo.GetOrCreateViewerByPlatform(ctx, "twitch", excluded)
	require.ErrorIs(t, err, repository.ErrRetentionExcluded)
	var n int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM viewer_platform_identities WHERE platform_user_id = $1`, excluded).Scan(&n))
	assert.Zero(t, n)

	_, err = repo.GetOrCreateViewerByPlatform(ctx, "twitch", historyOnly)
	require.NoError(t, err)
	assert.True(t, exclusions.ExcludesHistory("twitch", historyOnly))
}
