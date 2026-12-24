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

package retention

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type failingDB struct{ err error }

func (f failingDB) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, f.err }

func TestExclusions_Scope(t *testing.T) {
	e := NewStatic(map[[2]string]bool{{"twitch", "1"}: true, {"kick", "2"}: false})

	assert.True(t, e.ExcludesHistory("twitch", "1"))
	assert.True(t, e.ExcludesEngagement("twitch", "1"))
	assert.True(t, e.ExcludesHistory("kick", "2"))
	assert.False(t, e.ExcludesEngagement("kick", "2"), "exclude_engagement = FALSE keeps votes and points")
	assert.False(t, e.ExcludesHistory("kick", "1"), "ids are only unique within a platform")

	var none *Exclusions
	assert.False(t, none.ExcludesHistory("twitch", "1"))
	assert.False(t, none.ExcludesEngagement("twitch", "1"))
}

func TestStart_FailsWhenTheListCannotBeRead(t *testing.T) {
	_, err := Start(t.Context(), failingDB{errors.New("db down")}, zap.NewNop())
	require.Error(t, err)
}

func TestStart_MissingTableExcludesNobody(t *testing.T) {
	e, err := Start(t.Context(), failingDB{&pgconn.PgError{Code: undefinedTable}}, zap.NewNop())
	require.NoError(t, err)
	assert.False(t, e.ExcludesHistory("twitch", "1"))
}

func TestLoad_FailedRefreshKeepsTheList(t *testing.T) {
	for _, dbErr := range []error{errors.New("db down"), &pgconn.PgError{Code: undefinedTable}} {
		e := NewStatic(map[[2]string]bool{{"twitch", "1"}: true})
		e.db = failingDB{dbErr}
		require.Error(t, e.load(t.Context()))
		assert.True(t, e.ExcludesHistory("twitch", "1"))
	}
}
