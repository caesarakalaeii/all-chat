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

package channels

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/caesar/all-chat/shared/listener"
	"github.com/caesar/all-chat/shared/sourcemanager"
	"go.uber.org/zap"
)

// stubWSClient stands in for a real Pusher connection. When subscribeErr is set
// every Subscribe call fails, modelling a pod that holds leases it cannot serve.
type stubWSClient struct {
	subscribeErr error
}

func (s *stubWSClient) Subscribe(int) error { return s.subscribeErr }

func (s *stubWSClient) SubscribeWithAuth(chatroomID int, _ string) error {
	return s.Subscribe(chatroomID)
}

func (s *stubWSClient) Unsubscribe(int) error { return nil }

func (s *stubWSClient) IsConnected() bool   { return true }
func (s *stubWSClient) GetSocketID() string { return "" }

// stubLeadershipClient grants leadership only for the stream IDs in granted,
// modelling a peer pod that already holds the leases for everything else.
type stubLeadershipClient struct {
	granted map[string]bool
}

func (s *stubLeadershipClient) ClaimLeadership(_ context.Context, _, streamID, _ string) (bool, error) {
	return s.granted[streamID], nil
}

func (s *stubLeadershipClient) RenewLeadership(_ context.Context, _, streamID, _ string) (bool, error) {
	return s.granted[streamID], nil
}

func (s *stubLeadershipClient) ReleaseLeadership(_ context.Context, _, _, _ string) error {
	return nil
}

func (s *stubLeadershipClient) RegisterPeer(_ context.Context, _, _ string) (int, error) {
	return 2, nil
}

// TestSyncChannels_ExpectedCountExcludesChannelsLedByPeers reproduces
// AllChatPodMostlyNotReady: with two replicas the leadership coordinator hands each
// pod roughly half the demanded channels, but the readiness probe compares the
// subscription count against every demanded channel. The pod can then never report
// ready. The expected count must cover only the channels this pod leads.
func TestSyncChannels_ExpectedCountExcludesChannelsLedByPeers(t *testing.T) {
	rows := newFakeRows([][]any{
		{"source-1", "overlay-1", "ours", "111", true},
		{"source-2", "overlay-2", "theirs", "222", true},
	})
	repo := &Repository{db: &mockQueryExecutor{rows: rows}, logger: zap.NewNop()}

	leader := sourcemanager.NewLeadershipCoordinator(
		"kick",
		&stubLeadershipClient{granted: map[string]bool{"ours": true}},
		time.Hour,
		zap.NewNop(),
	)
	defer leader.Stop()

	manager := NewManager(repo, &stubWSClient{}, nil, nil, leader, nil, nil, "test-pod", nil, zap.NewNop())
	manager.demandedSourceIDs = map[string]listener.DemandedSource{
		"source-1": {},
		"source-2": {},
	}

	if err := manager.syncChannels(); err != nil {
		t.Fatalf("syncChannels returned error: %v", err)
	}

	if got := manager.GetSubscriptionCount(); got != 1 {
		t.Fatalf("expected 1 subscription (only the channel this pod leads), got %d", got)
	}

	if got := manager.GetFilteredAssignmentCount(); got != 1 {
		t.Fatalf("expected readiness target of 1 (peer leads the other channel), got %d", got)
	}
}

// TestSyncChannels_ExpectedCountExcludesFailedSubscriptions guards the other half of
// the readiness contract: when the subscribe call fails the lease is handed back, so
// the channel must leave the readiness target too.
func TestSyncChannels_ExpectedCountExcludesFailedSubscriptions(t *testing.T) {
	rows := newFakeRows([][]any{
		{"source-1", "overlay-1", "ours", "111", true},
	})
	repo := &Repository{db: &mockQueryExecutor{rows: rows}, logger: zap.NewNop()}

	leader := sourcemanager.NewLeadershipCoordinator(
		"kick",
		&stubLeadershipClient{granted: map[string]bool{"ours": true}},
		time.Hour,
		zap.NewNop(),
	)
	defer leader.Stop()

	wsClient := &stubWSClient{subscribeErr: errors.New("pusher refused the subscription")}
	manager := NewManager(repo, wsClient, nil, nil, leader, nil, nil, "test-pod", nil, zap.NewNop())
	manager.demandedSourceIDs = map[string]listener.DemandedSource{"source-1": {}}

	if err := manager.syncChannels(); err != nil {
		t.Fatalf("syncChannels returned error: %v", err)
	}

	if got := manager.GetSubscriptionCount(); got != 0 {
		t.Fatalf("expected 0 subscriptions after the subscribe call failed, got %d", got)
	}

	if got := manager.GetFilteredAssignmentCount(); got != 0 {
		t.Fatalf("expected readiness target of 0 after the lease was released, got %d", got)
	}
}
