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

package streams

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// scanCountRecorder records the smallest COUNT sent with a SCAN. Startup runs before
// the HTTP server binds, so every round trip counts against the liveness
// window: at 100 keys per call a 309k-key keyspace needed ~3,100 round trips,
// longer than the probe allows from a node 25 ms away from Redis, and the pod
// crash-looped. miniredis ignores COUNT, so the batch size is asserted directly.
type scanCountRecorder struct{ minCount int64 }

func (s *scanCountRecorder) DialHook(next redis.DialHook) redis.DialHook { return next }
func (s *scanCountRecorder) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (s *scanCountRecorder) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "scan" {
			args := cmd.Args()
			if n, ok := args[len(args)-1].(int64); ok && (s.minCount == 0 || n < s.minCount) {
				s.minCount = n
			}
		}
		return next(ctx, cmd)
	}
}

func TestLoadExistingConnections_ScansKeyspaceInLargeBatches(t *testing.T) {
	mr := miniredis.RunT(t)
	if err := mr.Set("emotes:user:1", "x"); err != nil {
		t.Fatal(err)
	}
	want := []string{"overlay-a", "overlay-b", "overlay-c"}
	for _, id := range want {
		if err := mr.Set("overlay:connected:"+id, "1"); err != nil {
			t.Fatal(err)
		}
	}

	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rc.Close() })
	recorder := &scanCountRecorder{}
	rc.AddHook(recorder)

	m := &Manager{
		redisClient:       rc,
		logger:            zap.NewNop(),
		connectedOverlays: make(map[string]time.Time),
	}
	if err := m.loadExistingConnections(context.Background()); err != nil {
		t.Fatalf("loadExistingConnections: %v", err)
	}

	for _, id := range want {
		if _, ok := m.connectedOverlays[id]; !ok {
			t.Errorf("overlay %s not loaded", id)
		}
	}
	if got := recorder.minCount; got < 1000 {
		t.Errorf("SCAN COUNT = %d, want at least 1000 so a large keyspace loads within the liveness window", got)
	}
}
