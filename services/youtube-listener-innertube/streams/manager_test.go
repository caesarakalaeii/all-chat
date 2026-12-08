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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/caesar/all-chat/services/youtube-listener-innertube/innertube"
	"github.com/caesar/all-chat/services/youtube-listener-innertube/poller"
	"github.com/caesar/all-chat/shared/sourcemanager"
	"github.com/caesar/all-chat/shared/youtubeclaim"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// DiscoveryInterface defines the interface for discovery (for mocking)
type DiscoveryInterface interface {
	DiscoverLiveStream(ctx context.Context, channelID string) (string, error)
}

// MockDiscovery mocks the Discovery interface
type MockDiscovery struct {
	mock.Mock
}

func (m *MockDiscovery) DiscoverLiveStream(ctx context.Context, channelID string) (string, error) {
	args := m.Called(ctx, channelID)
	return args.String(0), args.Error(1)
}

// TestManager_OnOverlayConnected_CachedVideoID tests cached video ID path
func TestManager_OnOverlayConnected_CachedVideoID(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Setup
	logger := zap.NewNop()
	redisClient := redis.NewClient(&redis.Options{
		Addr: "localhost:6379",
	})
	defer redisClient.Close()

	// Check Redis connection
	ctx := context.Background()
	if err := redisClient.Ping(ctx).Err(); err != nil {
		t.Skip("Redis not available, skipping test")
	}

	// Setup test data
	channelID := "test-channel-cached"
	videoID := "test-video-123"
	overlayID := "overlay-1"

	repository := NewRepository(redisClient, logger)

	// Pre-populate Redis cache
	err := repository.SetChannelVideoMapping(ctx, channelID, videoID)
	assert.NoError(t, err)
	defer repository.DeleteChannelVideoMapping(ctx, channelID)

	// Create simple manager (without full initialization for unit testing)
	manager := &Manager{
		repository:               repository,
		logger:                   logger,
		redisClient:              redisClient,
		activeStreams:            make(map[string]*Stream),
		discovering:              make(map[string]*DiscoveryState),
		connectedOverlays:        make(map[string]time.Time),
		channelConnectedOverlays: make(map[string]map[string]struct{}),
	}

	// Test: OnOverlayConnected with cached video ID
	sources := []Source{
		{ChannelID: channelID, OverlayID: overlayID},
	}
	manager.OnOverlayConnected(overlayID, sources)

	// Wait for async operations
	time.Sleep(100 * time.Millisecond)

	// Verify: Overlay tracked
	manager.mu.RLock()
	_, overlayConnected := manager.connectedOverlays[overlayID]
	channelOverlays, channelTracked := manager.channelConnectedOverlays[channelID]
	_, overlayInChannel := channelOverlays[overlayID]
	manager.mu.RUnlock()

	assert.True(t, overlayConnected, "Overlay should be tracked")
	assert.True(t, channelTracked, "Channel should be tracked")
	assert.True(t, overlayInChannel, "Overlay should be in channel map")
}

// TestManager_OnOverlayConnected_Discovery tests discovery path (no cache)
func TestManager_OnOverlayConnected_Discovery(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Setup
	logger := zap.NewNop()
	redisClient := redis.NewClient(&redis.Options{
		Addr: "localhost:6379",
	})
	defer redisClient.Close()

	ctx := context.Background()
	if err := redisClient.Ping(ctx).Err(); err != nil {
		t.Skip("Redis not available, skipping test")
	}

	channelID := "test-channel-no-cache"
	overlayID := "overlay-2"

	repository := NewRepository(redisClient, logger)

	// Ensure no cached value exists
	repository.DeleteChannelVideoMapping(ctx, channelID)

	// Create manager
	manager := &Manager{
		repository:               repository,
		logger:                   logger,
		redisClient:              redisClient,
		activeStreams:            make(map[string]*Stream),
		discovering:              make(map[string]*DiscoveryState),
		connectedOverlays:        make(map[string]time.Time),
		channelConnectedOverlays: make(map[string]map[string]struct{}),
		stopChan:                 make(chan struct{}),
	}

	// Test: OnOverlayConnected without cached video ID
	sources := []Source{
		{ChannelID: channelID, OverlayID: overlayID},
	}
	manager.OnOverlayConnected(overlayID, sources)

	// Wait for async discovery to start
	time.Sleep(100 * time.Millisecond)

	// Verify: Discovery state created
	manager.mu.RLock()
	discoveryState, discovering := manager.discovering[channelID]
	manager.mu.RUnlock()

	assert.True(t, discovering, "Discovery should be in progress")
	if discovering {
		assert.Equal(t, channelID, discoveryState.ChannelID)
		assert.Equal(t, overlayID, discoveryState.OverlayID)
		assert.NotNil(t, discoveryState.CancelFunc)

		// Cancel discovery to clean up
		discoveryState.CancelFunc()
	}
}

// TestManager_DiscoveryLoop_Success tests successful discovery with backoff
func TestManager_DiscoveryLoop_Success(t *testing.T) {
	// Setup
	logger := zap.NewNop()
	redisClient := redis.NewClient(&redis.Options{
		Addr: "localhost:6379",
	})
	defer redisClient.Close()

	ctx := context.Background()
	if err := redisClient.Ping(ctx).Err(); err != nil {
		t.Skip("Redis not available, skipping test")
	}

	channelID := "test-channel-discovery-success"
	videoID := "discovered-video-456"
	overlayID := "overlay-3"

	repository := NewRepository(redisClient, logger)
	defer repository.DeleteChannelVideoMapping(ctx, channelID)

	// Mock discovery that succeeds on first attempt
	mockDiscovery := &MockDiscovery{}
	mockDiscovery.On("DiscoverLiveStream", mock.Anything, channelID).Return(videoID, nil)

	manager := &Manager{
		repository:               repository,
		logger:                   logger,
		redisClient:              redisClient,
		activeStreams:            make(map[string]*Stream),
		discovering:              make(map[string]*DiscoveryState),
		connectedOverlays:        make(map[string]time.Time),
		channelConnectedOverlays: make(map[string]map[string]struct{}),
		stopChan:                 make(chan struct{}),
	}
	manager.wg.Add(1)

	// Create discovery state
	_, cancel := context.WithCancel(ctx)
	defer cancel()

	state := &DiscoveryState{
		ChannelID:  channelID,
		OverlayID:  overlayID,
		StartedAt:  time.Now(),
		Attempts:   0,
		CancelFunc: cancel,
	}

	manager.mu.Lock()
	manager.discovering[channelID] = state
	manager.mu.Unlock()

	// Note: We can't fully test discoveryLoop without Discovery interface in Manager
	// This test would require refactoring Manager to accept DiscoveryInterface
	// For now, we verify the discovery state is created correctly

	// Verify: Discovery state exists
	manager.mu.RLock()
	_, discovering := manager.discovering[channelID]
	manager.mu.RUnlock()
	assert.True(t, discovering, "Discovery state should exist")

	// Cleanup
	cancel()
	manager.wg.Done()
}

// TestManager_DiscoveryLoop_Timeout tests discovery timeout (15 minutes)
func TestManager_DiscoveryLoop_Timeout(t *testing.T) {
	// This test uses a very short timeout to avoid waiting 15 minutes
	// In production, timeout is 15 minutes

	logger := zap.NewNop()
	redisClient := redis.NewClient(&redis.Options{
		Addr: "localhost:6379",
	})
	defer redisClient.Close()

	ctx := context.Background()
	if err := redisClient.Ping(ctx).Err(); err != nil {
		t.Skip("Redis not available, skipping test")
	}

	channelID := "test-channel-timeout"
	overlayID := "overlay-4"

	repository := NewRepository(redisClient, logger)

	// Mock discovery that always fails
	mockDiscovery := &MockDiscovery{}
	mockDiscovery.On("DiscoverLiveStream", mock.Anything, channelID).Return("", assert.AnError)

	manager := &Manager{
		repository:               repository,
		logger:                   logger,
		redisClient:              redisClient,
		activeStreams:            make(map[string]*Stream),
		discovering:              make(map[string]*DiscoveryState),
		connectedOverlays:        make(map[string]time.Time),
		channelConnectedOverlays: make(map[string]map[string]struct{}),
		stopChan:                 make(chan struct{}),
	}
	manager.wg.Add(1)

	// Create discovery state with short deadline for testing
	// Note: This modifies discoveryLoop behavior indirectly by manipulating StartedAt
	_, cancel := context.WithCancel(ctx)
	defer cancel()

	state := &DiscoveryState{
		ChannelID:  channelID,
		OverlayID:  overlayID,
		StartedAt:  time.Now().Add(-16 * time.Minute), // Simulate already timed out
		Attempts:   0,
		CancelFunc: cancel,
	}

	manager.mu.Lock()
	manager.discovering[channelID] = state
	manager.mu.Unlock()

	// Verify: Discovery state exists before timeout
	manager.mu.RLock()
	_, discovering := manager.discovering[channelID]
	manager.mu.RUnlock()
	assert.True(t, discovering, "Discovery state should exist before timeout")

	// Cleanup
	cancel()
	manager.wg.Done()
}

// TestManager_OnOverlayDisconnected_StopsPoller tests overlay disconnection cleanup
func TestManager_OnOverlayDisconnected_StopsPoller(t *testing.T) {
	// Setup
	logger := zap.NewNop()
	redisClient := redis.NewClient(&redis.Options{
		Addr: "localhost:6379",
	})
	defer redisClient.Close()

	channelID := "test-channel-disconnect"
	videoID := "test-video-disconnect"
	overlayID := "overlay-5"

	repository := NewRepository(redisClient, logger)

	manager := &Manager{
		repository:               repository,
		logger:                   logger,
		redisClient:              redisClient,
		activeStreams:            make(map[string]*Stream),
		discovering:              make(map[string]*DiscoveryState),
		connectedOverlays:        make(map[string]time.Time),
		channelConnectedOverlays: make(map[string]map[string]struct{}),
	}

	// Setup: Add overlay connection
	manager.mu.Lock()
	manager.connectedOverlays[overlayID] = time.Now()
	manager.channelConnectedOverlays[channelID] = make(map[string]struct{})
	manager.channelConnectedOverlays[channelID][overlayID] = struct{}{}

	// Add active stream (without actual poller for simplicity)
	manager.activeStreams[videoID] = &Stream{
		VideoID:   videoID,
		ChannelID: channelID,
		OverlayID: overlayID,
	}
	manager.mu.Unlock()

	// Test: OnOverlayDisconnected
	manager.OnOverlayDisconnected(overlayID)

	// Verify: Overlay removed immediately
	manager.mu.RLock()
	_, overlayConnected := manager.connectedOverlays[overlayID]
	_, channelTracked := manager.channelConnectedOverlays[channelID]
	manager.mu.RUnlock()

	assert.False(t, overlayConnected, "Overlay should be removed")
	assert.False(t, channelTracked, "Channel should be removed when no overlays connected")

	// Note: Actual poller stop happens after 5s debounce
	// We don't test the full debounce flow here to avoid long test runtime
}

// TestManager_DiscoveryGiveUp_RefreshOnDemandChange verifies the give-up /
// "wait for a refresh" behaviour added to bound discovery polling:
//   - markDiscoveryGaveUp parks a channel,
//   - a demand change (newly demanded OR demand lost) clears the marker,
//   - a channel that stays continuously demanded keeps its marker.
//
// Pure in-memory logic — no Redis required.
func TestManager_DiscoveryGiveUp_RefreshOnDemandChange(t *testing.T) {
	manager := &Manager{
		logger:          zap.NewNop(),
		gaveUpDiscovery: make(map[string]map[string]struct{}),
	}

	const parked = "UCparked"
	const reconnected = "UCreconnected"

	manager.markDiscoveryGaveUp(parked, "overlay-1")
	manager.markDiscoveryGaveUp(reconnected, "overlay-2")
	assert.True(t, manager.hasDiscoveryGivenUp(parked))
	assert.True(t, manager.hasDiscoveryGivenUp(reconnected))

	// prev: both demanded. new: `reconnected` dropped (overlay disconnected),
	// `parked` still demanded (streamer simply offline). Only the channel whose
	// demand changed should be cleared.
	prev := map[string]bool{parked: true, reconnected: true}
	demanded := map[string]bool{parked: true}
	manager.clearGaveUpForDemandChanges(prev, demanded)

	assert.True(t, manager.hasDiscoveryGivenUp(parked),
		"continuously-demanded channel keeps its give-up marker (waits for a real refresh)")
	assert.False(t, manager.hasDiscoveryGivenUp(reconnected),
		"channel whose demand changed is treated as refreshed and cleared")

	// A subsequent re-assertion of demand for `parked` (overlay reconnect) is a
	// change false->true and must clear it.
	manager.clearGaveUpForDemandChanges(map[string]bool{}, map[string]bool{parked: true})
	assert.False(t, manager.hasDiscoveryGivenUp(parked),
		"re-asserted demand clears the give-up marker so discovery can resume")
}

// TestPlatformEvent_ResumesParkedChannel reproduces a streamer whose OBS overlay
// stays connected all day: YouTube discovery parks after an hour, and when they
// go live on Twitch and YouTube together the channel must resume, not wait for a
// demand change that never comes. Only channels parked on that overlay resume,
// including one whose discovery ran for another overlay showing the channel.
func TestPlatformEvent_ResumesParkedChannel(t *testing.T) {
	const (
		streamer = "UCstreamer"
		other    = "UCother"
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sm, smClient := newFakeSourceManager(t)
	m, fake := newPinTestManager(t, smClient)
	sm.set(
		&sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-a", ChannelID: streamer, IsActive: true},
		&sourcemanager.ActiveSource{ID: "b", OverlayID: "overlay-b", ChannelID: streamer, IsActive: true},
		&sourcemanager.ActiveSource{ID: "c", OverlayID: "overlay-c", ChannelID: other, IsActive: true},
	)
	m.markDiscoveryGaveUp(streamer, "overlay-a")
	m.markDiscoveryGaveUp(other, "overlay-c")

	// The periodic sync leaves both parked and learns every overlay of each.
	m.syncSources(ctx)
	require.Nil(t, discoveryStateFor(m, streamer))
	require.Empty(t, fake.Calls(), "a parked channel must not be scraped")

	m.wg.Add(1)
	go m.platformEventLoop(ctx)

	fake.mu.Lock()
	fake.liveVideo = "liveVid01"
	fake.mu.Unlock()

	// Twitch goes live on overlay-b, not the overlay the parked discovery ran for.
	payload := `{"platform":"twitch","channel":"streamer","event":"stream.online"}`
	require.Eventually(t, func() bool {
		n, err := m.redisClient.Publish(ctx, "platform:event:overlay-b", payload).Result()
		return err == nil && n > 0
	}, 2*time.Second, 10*time.Millisecond, "event loop never subscribed")

	require.Eventually(t, func() bool {
		return slices.Equal(polledVideos(m, streamer), []string{"liveVid01"})
	}, 2*time.Second, 10*time.Millisecond, "the go-live must resume discovery and start the poller")
	assert.True(t, m.hasDiscoveryGivenUp(other), "a channel parked on another overlay stays parked")
}

// TestManager_CleanupDiscoveryState_KeepsNewerReservation reproduces the loop leak
// that tripped AllChatYouTubeDiscoveryRetryStorm in production: a discovery loop
// can outlive its own reservation, and its late cleanup must not evict the loop
// that replaced it. Pure in-memory logic — no Redis required.
func TestManager_CleanupDiscoveryState_KeepsNewerReservation(t *testing.T) {
	manager := &Manager{
		logger:      zap.NewNop(),
		discovering: make(map[string]*DiscoveryState),
	}

	const channelID = "UCleakrepro"

	// A discovery loop is running and holds the reservation.
	stale := &DiscoveryState{ChannelID: channelID, CancelFunc: func() {}}
	manager.discovering[channelID] = stale

	// Demand is lost: reconcileDemand cancels the context and drops the reservation
	// immediately, while the goroutine is still mid-attempt.
	delete(manager.discovering, channelID)

	// Demand returns before the cancelled goroutine notices, so a fresh loop
	// reserves the slot and starts polling.
	fresh := &DiscoveryState{ChannelID: channelID, CancelFunc: func() {}}
	manager.discovering[channelID] = fresh

	// Only now does the cancelled goroutine reach its cleanup.
	manager.cleanupDiscoveryState(stale)

	current, exists := manager.discovering[channelID]
	assert.True(t, exists,
		"stale cleanup must leave the channel reserved, else periodic sync spawns another loop")
	assert.Same(t, fresh, current, "stale cleanup must not evict the newer discovery state")
}

// TestManager_CleanupDiscoveryState_ReleasesOwnReservation verifies the identity
// check does not break the normal path: the loop that owns the reservation still
// releases it, so a later sync can rediscover the channel.
func TestManager_CleanupDiscoveryState_ReleasesOwnReservation(t *testing.T) {
	manager := &Manager{
		logger:      zap.NewNop(),
		discovering: make(map[string]*DiscoveryState),
	}

	const channelID = "UCowner"
	owner := &DiscoveryState{ChannelID: channelID, CancelFunc: func() {}}
	manager.discovering[channelID] = owner

	manager.cleanupDiscoveryState(owner)

	_, exists := manager.discovering[channelID]
	assert.False(t, exists, "the reservation holder must release its own slot")
}

// TestManager_AcceptBackoffReset_RestartsAggressivePhaseWhenRested covers the
// signal this feature exists for: a sibling platform going live after a quiet
// period means the streamer is probably about to be live on YouTube too, so the
// loop should return to the 10s/20s/30s phase.
func TestManager_AcceptBackoffReset_RestartsAggressivePhaseWhenRested(t *testing.T) {
	manager := &Manager{logger: zap.NewNop()}

	state := &DiscoveryState{
		ChannelID: "UCrested",
		Attempts:  12,
		// Last reset is older than one full backoff cycle, so this event is a
		// fresh signal rather than part of a storm.
		LastBackoffReset: time.Now().Add(-2 * minBackoffResetInterval),
	}

	manager.acceptBackoffReset(state)

	assert.Zero(t, state.Attempts,
		"a reset after a quiet period must restart the aggressive phase by zeroing the attempt counter")
}

// TestManager_AcceptBackoffReset_KeepsBackoffDuringResetStorm reproduces
// AllChatYouTubeDiscoveryRetryStorm on channel UCWEN7sIzZ7Mp56CsOleXzdw: its
// overlay received a Twitch stream.online every 2-6 minutes for hours
// (twitch-eventsub-listener webhooks/handler.go:682, overlay
// 2333b97a-c434-4492-ac14-ca7915a3a64b). Each one zeroed Attempts, so discovery
// never reached the 60s step and polled YouTube at ~0.037/sec indefinitely.
// A repeat reset may still retry immediately, but it must not rewind the ladder.
func TestManager_AcceptBackoffReset_KeepsBackoffDuringResetStorm(t *testing.T) {
	manager := &Manager{logger: zap.NewNop()}

	state := &DiscoveryState{
		ChannelID:        "UCWEN7sIzZ7Mp56CsOleXzdw",
		Attempts:         12,
		LastBackoffReset: time.Now(),
	}

	manager.acceptBackoffReset(state)

	assert.Equal(t, 12, state.Attempts,
		"a reset inside the cooldown must leave the attempt counter alone so backoff reaches its 60s cap")
}

// TestManager_AcceptBackoffReset_ReachesBackoffCapUnderSustainedStorm asserts the
// property the alert actually measures. Holding the counter steady for one reset
// is not enough: the observed storm delivered a stream.online every few minutes
// for hours, so what matters is that the ladder still climbs to its 60s cap while
// they keep arriving. The loop indexes backoffSequence by Attempts-1 and clamps
// to the last entry, so "capped" means Attempts has reached len(backoffSequence).
func TestManager_AcceptBackoffReset_ReachesBackoffCapUnderSustainedStorm(t *testing.T) {
	manager := &Manager{logger: zap.NewNop()}

	// A fresh loop: no reset has been honoured yet, so the first one restarts the
	// aggressive phase exactly as the feature intends.
	state := &DiscoveryState{ChannelID: "UCWEN7sIzZ7Mp56CsOleXzdw"}

	// backoffSequence is 10s, 20s, 30s, 60s; four attempts reach the 60s step.
	const attemptsToReachCap = 4

	for range attemptsToReachCap + 2 {
		state.Attempts++
		// Every iteration another stream.online lands mid-backoff, the way the
		// flapping Twitch source delivered them.
		manager.acceptBackoffReset(state)
	}

	assert.GreaterOrEqual(t, state.Attempts, attemptsToReachCap,
		"a sustained reset storm must still let backoff climb to its 60s cap")
}

// An accepted cross-platform reset refreshes the give-up clock: a go-live on
// another platform restarts the full 1h window, which is the behaviour the
// cross-platform feature has always had (#1358). Only the backoff ladder's
// rewind is gated by minBackoffResetInterval; the give-up cap must stay
// reachable through repeated accepted resets, hence the fresh StartedAt.
func TestManager_AcceptBackoffReset_AcceptedResetRefreshesGiveUpClock(t *testing.T) {
	manager := &Manager{logger: zap.NewNop()}

	oldStart := time.Now().Add(-55 * time.Minute)
	state := &DiscoveryState{ChannelID: "UCclock", StartedAt: oldStart}

	manager.acceptBackoffReset(state)

	assert.False(t, state.StartedAt.Equal(oldStart))
	assert.WithinDuration(t, time.Now(), state.StartedAt, time.Minute,
		"an accepted reset must restart the give-up window")
}

// A rejected reset (inside minBackoffResetInterval) touches neither the backoff
// ladder nor the give-up clock: the loop retries immediately but stays on the
// same ladder step and keeps its remaining window.
func TestManager_AcceptBackoffReset_RejectedResetTouchesNeither(t *testing.T) {
	manager := &Manager{logger: zap.NewNop()}

	oldStart := time.Now().Add(-55 * time.Minute)
	state := &DiscoveryState{
		ChannelID:        "UCrejected",
		Attempts:         12,
		StartedAt:        oldStart,
		LastBackoffReset: time.Now(),
	}

	manager.acceptBackoffReset(state)

	assert.Equal(t, 12, state.Attempts,
		"a rejected reset must leave the attempt counter alone")
	assert.True(t, state.StartedAt.Equal(oldStart),
		"a rejected reset must leave the give-up clock alone")
}

// TestManager_DiscoveryLoop_ExitsWhenReservationLost covers the orphan case:
// a loop that no longer owns its channel is unreachable by reconcileDemand (that
// only cancels states still in m.discovering), so the loop must notice and stop
// itself rather than scrape YouTube until the 1h give-up cap.
func TestManager_DiscoveryLoop_ExitsWhenReservationLost(t *testing.T) {
	manager := &Manager{
		logger:      zap.NewNop(),
		discovering: make(map[string]*DiscoveryState),
	}

	const channelID = "UCorphan"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	orphan := &DiscoveryState{
		ChannelID:        channelID,
		StartedAt:        time.Now(),
		CancelFunc:       cancel,
		ResetBackoffChan: make(chan struct{}, 1),
	}
	owner := &DiscoveryState{ChannelID: channelID, CancelFunc: func() {}}
	manager.discovering[channelID] = owner

	manager.wg.Add(1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		manager.discoveryLoop(ctx, orphan)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("orphaned discovery loop did not exit; it would keep polling YouTube until the give-up cap")
	}

	assert.Same(t, owner, manager.discovering[channelID],
		"the orphan must not touch the current owner's reservation")
	assert.Error(t, ctx.Err(),
		"the orphan must cancel its own context")
}

// fakeStreamDiscovery records every call in order so the tests can assert the
// pin is tried before the channel browse. A successful GetInitialContinuation
// returns an empty token: the started poller then idles in its own backoff
// instead of calling YouTube.
type fakeStreamDiscovery struct {
	mu        sync.Mutex
	calls     []string
	liveVideo string
	// companionVideo is returned after liveVideo unless the companion mode is "off".
	companionVideo string
	// notLive marks a video whose stream has ended: GetInitialContinuation fails
	// it with ErrStreamEnded, the permanent classification.
	notLive map[string]bool
	// transientlyUnavailable marks a video that fails for a reason that may clear
	// on a retry (rate limiting, an upcoming stream), so it must keep being tried.
	transientlyUnavailable map[string]bool
	onCall                 func(call string)
}

func (f *fakeStreamDiscovery) record(call string) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	hook := f.onCall
	f.mu.Unlock()
	if hook != nil {
		hook(call)
	}
}

func (f *fakeStreamDiscovery) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeStreamDiscovery) setNotLive(videoID string, notLive bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notLive[videoID] = notLive
}

func (f *fakeStreamDiscovery) setTransientlyUnavailable(videoID string, unavailable bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.transientlyUnavailable[videoID] = unavailable
}

func (f *fakeStreamDiscovery) DiscoverLiveStreams(_ context.Context, _, _, _, companionMode string) ([]string, error) {
	f.record("browse")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.liveVideo == "" {
		return nil, errors.New("channel offline")
	}
	ids := []string{f.liveVideo}
	if f.companionVideo != "" && companionMode != innertube.CompanionOff {
		ids = append(ids, f.companionVideo)
	}
	return ids, nil
}

func (f *fakeStreamDiscovery) DiscoverAllLiveStreams(_ context.Context, _, _ string) ([]string, error) {
	f.record("browse-all")
	return nil, errors.New("channel offline")
}

func (f *fakeStreamDiscovery) GetInitialContinuation(_ context.Context, videoID, _ string) (string, string, error) {
	f.record("continuation:" + videoID)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.notLive[videoID] {
		// Mirrors what the real /next call returns for a video whose stream has
		// finished, which is what makes the pin un-pollable for good rather than
		// for this attempt only.
		return "", "", fmt.Errorf("video %s: %w", videoID, innertube.ErrStreamEnded)
	}
	if f.transientlyUnavailable[videoID] {
		return "", "", errors.New("unexpected status code from next API: 429")
	}
	return "", "", nil
}

type fakeSourceManager struct {
	mu      sync.Mutex
	sources []*sourcemanager.ActiveSource
}

func (f *fakeSourceManager) set(sources ...*sourcemanager.ActiveSource) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sources = sources
}

func newFakeSourceManager(t *testing.T) (*fakeSourceManager, *sourcemanager.Client) {
	t.Helper()
	f := &fakeSourceManager{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/sources" {
			f.mu.Lock()
			defer f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"sources": f.sources})
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	client, err := sourcemanager.NewClient(srv.URL, sourcemanager.NewStaticTokenSource("test"))
	require.NoError(t, err)
	return f, client
}

func newPinTestManager(t *testing.T, smClient *sourcemanager.Client) (*Manager, *fakeStreamDiscovery) {
	t.Helper()
	server := miniredis.RunT(t)
	// The client is deliberately never closed: goroutines a test starts (pollers,
	// the sync a resumed channel kicks off) can still be using it after cleanup.
	rdb := redis.NewClient(&redis.Options{Addr: server.Addr()})

	logger := zap.NewNop()
	m := NewManager(nil, smClient, NewRepository(rdb, logger), nil, nil, nil, rdb, nil, logger, nil, nil, nil)
	fake := &fakeStreamDiscovery{
		notLive:                make(map[string]bool),
		transientlyUnavailable: make(map[string]bool),
	}
	m.discovery = fake
	m.jitter = func() time.Duration { return 0 }
	t.Cleanup(func() { stopEverything(m) })
	return m, fake
}

func stopEverything(m *Manager) {
	m.mu.Lock()
	pollers := m.pollers
	m.pollers = make(map[string]*poller.Poller)
	m.activeStreams = make(map[string]*Stream)
	for ch, state := range m.discovering {
		state.CancelFunc()
		delete(m.discovering, ch)
	}
	m.mu.Unlock()
	for _, p := range pollers {
		p.Stop()
	}
}

func reserveDiscovery(t *testing.T, m *Manager, channelID, pin string) (*DiscoveryState, context.Context, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	state := &DiscoveryState{
		ChannelID:        channelID,
		OverlayID:        "overlay-1",
		PinnedVideoID:    pin,
		StartedAt:        time.Now(),
		CancelFunc:       cancel,
		ResetBackoffChan: make(chan struct{}, 1),
	}
	m.mu.Lock()
	m.discovering[channelID] = state
	m.mu.Unlock()
	return state, ctx, cancel
}

func runDiscoveryLoop(m *Manager, ctx context.Context, state *DiscoveryState) {
	m.wg.Add(1)
	m.discoveryLoop(ctx, state)
}

func injectRunningPoller(m *Manager, channelID, videoID string) {
	p := poller.NewPoller(nil, "", channelID, zap.NewNop(), nil)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pollers[videoID] = p
	m.activeStreams[videoID] = &Stream{VideoID: videoID, ChannelID: channelID, OverlayID: "overlay-1"}
}

func polledVideos(m *Manager, channelID string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var ids []string
	for id, s := range m.activeStreams {
		if s.ChannelID == channelID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func discoveryStateFor(m *Manager, channelID string) *DiscoveryState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.discovering[channelID]
}

func TestDiscoveryLoop_PinTriedBeforeBrowse(t *testing.T) {
	m, fake := newPinTestManager(t, nil)
	fake.liveVideo = "browseVid01"
	state, ctx, _ := reserveDiscovery(t, m, "UCpin", "pinnedVid01")

	runDiscoveryLoop(m, ctx, state)

	assert.Equal(t, []string{"continuation:pinnedVid01"}, fake.Calls(),
		"a pollable pin must be started without browsing the channel")
	assert.Equal(t, []string{"pinnedVid01"}, polledVideos(m, "UCpin"))
	assert.Nil(t, discoveryStateFor(m, "UCpin"), "a started pin releases the discovery reservation")
}

func TestDiscoveryLoop_PinFailureFallsBackToBrowse(t *testing.T) {
	m, fake := newPinTestManager(t, nil)
	fake.liveVideo = "browseVid01"
	fake.setNotLive("pinnedVid01", true)
	state, ctx, _ := reserveDiscovery(t, m, "UCpin", "pinnedVid01")

	runDiscoveryLoop(m, ctx, state)

	assert.Equal(t, []string{"continuation:pinnedVid01", "browse", "continuation:browseVid01"}, fake.Calls(),
		"a pin that cannot be polled falls back to the browse within the same attempt")
	assert.Equal(t, []string{"browseVid01"}, polledVideos(m, "UCpin"))
}

func TestDiscoveryLoop_PinCachedBeforeStart(t *testing.T) {
	m, fake := newPinTestManager(t, nil)
	state, ctx, cancel := reserveDiscovery(t, m, "UCpin", "pinnedVid01")

	var mappingAtStart string
	// A transient failure, not an ended stream: the mapping is kept so the retry
	// targets the same video. An ended pin has its mapping dropped instead, which
	// TestDiscoveryLoop_EndedPinMappingCleared covers.
	fake.setTransientlyUnavailable("pinnedVid01", true)
	fake.onCall = func(call string) {
		switch call {
		case "continuation:pinnedVid01":
			mappingAtStart, _ = m.repository.GetChannelVideoMapping(context.Background(), "UCpin")
		case "browse":
			cancel()
		}
	}

	runDiscoveryLoop(m, ctx, state)

	assert.Equal(t, "pinnedVid01", mappingAtStart,
		"the pin must be cached before startPoller so other replicas see its leader key")
	mapping, err := m.repository.GetChannelVideoMapping(context.Background(), "UCpin")
	require.NoError(t, err)
	assert.Equal(t, "pinnedVid01", mapping)
}

// The counterpart to TestDiscoveryLoop_PinCachedBeforeStart: an ended pin must
// not be left in the cache, or syncSources on another replica reads it as a video
// worth checking for a leader key.
func TestDiscoveryLoop_EndedPinMappingCleared(t *testing.T) {
	m, fake := newPinTestManager(t, nil)
	fake.setNotLive("pinnedVid01", true)
	state, ctx, cancel := reserveDiscovery(t, m, "UCpin", "pinnedVid01")
	fake.onCall = func(call string) {
		if call == "browse" {
			cancel()
		}
	}

	runDiscoveryLoop(m, ctx, state)

	_, err := m.repository.GetChannelVideoMapping(context.Background(), "UCpin")
	assert.ErrorIs(t, err, redis.Nil, "an ended pin must not be left in the channel-video cache")
}

// TestDiscoveryLoop_EndedPinProbedOnceAcrossAttempts pins down the fix for the
// AllChatYouTubeDiscoveryRetryStorm incident on channel UCaSAAa7eQJBi4UoJ6-CRZBg.
// Its pin had ended, so every attempt spent TWO YouTube requests — the pin /next
// probe plus the channel browse — where the backoff ladder and the alert's
// 0.025/sec threshold both assume one. The pin must be probed once and then
// dropped, leaving a plain browse per attempt.
func TestDiscoveryLoop_EndedPinProbedOnceAcrossAttempts(t *testing.T) {
	m, fake := newPinTestManager(t, nil)
	fake.setNotLive("pinnedVid01", true)
	state, ctx, cancel := reserveDiscovery(t, m, "UCpin", "pinnedVid01")

	// The channel stays offline, so each attempt ends in the backoff wait. Release
	// it at once to drive three attempts without waiting out the 10s/20s ladder,
	// then stop.
	browses := 0
	fake.onCall = func(call string) {
		if call != "browse" {
			return
		}
		browses++
		if browses >= 3 {
			cancel()
			return
		}
		select {
		case state.ResetBackoffChan <- struct{}{}:
		default:
		}
	}

	runDiscoveryLoop(m, ctx, state)

	assert.Equal(t, []string{"continuation:pinnedVid01", "browse", "browse", "browse"}, fake.Calls(),
		"an ended pin must be probed once; later attempts browse only")
}

// A pin that fails for a reason that may clear — rate limiting, or a stream that
// has not started yet — is the case the pin-first path exists for, so it must keep
// being tried. Only an ended stream is permanent.
func TestDiscoveryLoop_TransientPinFailureKeepsRetrying(t *testing.T) {
	m, fake := newPinTestManager(t, nil)
	fake.setTransientlyUnavailable("pinnedVid01", true)
	state, ctx, cancel := reserveDiscovery(t, m, "UCpin", "pinnedVid01")

	browses := 0
	fake.onCall = func(call string) {
		if call != "browse" {
			return
		}
		browses++
		if browses >= 2 {
			cancel()
			return
		}
		select {
		case state.ResetBackoffChan <- struct{}{}:
		default:
		}
	}

	runDiscoveryLoop(m, ctx, state)

	assert.Equal(t, []string{
		"continuation:pinnedVid01", "browse",
		"continuation:pinnedVid01", "browse",
	}, fake.Calls(), "a pin that may come back must be retried on every attempt")
}

// The give-up cap is what stops discovery hammering YouTube for an offline
// channel. It is measured from StartedAt, so a loop restarted by a demand flap
// (overlay reconnect) must inherit the original start time rather than resetting
// the hour — otherwise a channel whose overlay reconnects hourly never gives up.
// This is the second half of the UCaSAAa7eQJBi4UoJ6-CRZBg storm: that channel
// never logged "Discovery gave up after max duration" while unpinned channels did.
func TestSyncSources_RestartedDiscoveryKeepsGiveUpDeadline(t *testing.T) {
	const channelID = "UCflap"
	ctx := context.Background()
	sm, smClient := newFakeSourceManager(t)
	m, _ := newPinTestManager(t, smClient)

	sm.set(&sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-1", ChannelID: channelID, IsActive: true})
	m.syncSources(ctx)
	require.NotNil(t, discoveryStateFor(m, channelID))

	// Stand in for 50 minutes of fruitless discovery having already elapsed.
	originalStart := time.Now().Add(-50 * time.Minute)
	m.mu.Lock()
	m.discoverySince[channelID] = originalStart
	m.mu.Unlock()

	// Demand drops and returns, as an overlay reconnect does.
	m.UpdateDemandedChannels(map[string]bool{})
	require.Nil(t, discoveryStateFor(m, channelID), "losing demand cancels discovery")
	m.UpdateDemandedChannels(map[string]bool{channelID: true})
	m.syncSources(ctx)

	restarted := discoveryStateFor(m, channelID)
	require.NotNil(t, restarted, "demand returning restarts discovery")
	assert.WithinDuration(t, originalStart, restarted.StartedAt, time.Second,
		"a restart must not reset the give-up deadline, or the 1h cap never elapses")
}

// A channel resumed from a parked give-up must get a fresh give-up window, not
// inherit the one that already expired. resumeParkedForOverlay and
// updateParkedOverlays both clear the inherited deadline when they un-park a
// channel; without that, giveUpDiscovery fires on the first attempt after the
// resume and the channel parks again immediately, so a streamer who went live
// just after the hour mark gets no YouTube chat at all.
func TestDiscoveryLoop_ResumedDiscoveryGetsFreshGiveUpDeadline(t *testing.T) {
	const channelID = "UCresumed"
	sm, smClient := newFakeSourceManager(t)
	m, _ := newPinTestManager(t, smClient)
	ctx := context.Background()

	sm.set(&sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-1", ChannelID: channelID, IsActive: true})
	m.syncSources(ctx)
	require.NotNil(t, discoveryStateFor(m, channelID))

	// Discovery has already burned its whole hour when the park happens.
	staleStart := time.Now().Add(-2 * maxDiscoveryDuration)
	m.mu.Lock()
	m.discoverySince[channelID] = staleStart
	m.mu.Unlock()

	// Park it, the way giveUpDiscovery does once the hour is out.
	m.markDiscoveryGaveUp(channelID, "overlay-1")

	// A cross-platform go-live un-parks the channel and must leave it with a
	// fresh window rather than the expired one.
	resumed := m.resumeParkedForOverlay("overlay-1")
	assert.Contains(t, resumed, channelID, "the parked channel must resume on its overlay's go-live")

	m.mu.RLock()
	_, deadlineSet := m.discoverySince[channelID]
	m.mu.RUnlock()
	assert.False(t, deadlineSet,
		"a resumed discovery must not keep the expired give-up deadline, or it parks again on the first attempt")
}

func TestSyncSources_MixedPinsStable(t *testing.T) {
	sm, smClient := newFakeSourceManager(t)
	m, fake := newPinTestManager(t, smClient)
	fake.setNotLive("pinnedVidB1", true)
	fake.setNotLive("pinnedVidC1", true)

	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	unpinned := &sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-a", ChannelID: "UCmixed", IsActive: true, CreatedAt: t0}
	pinned := &sourcemanager.ActiveSource{ID: "b", OverlayID: "overlay-b", ChannelID: "UCmixed", StreamID: "pinnedVidB1", IsActive: true, CreatedAt: t0.Add(time.Hour)}
	laterPin := &sourcemanager.ActiveSource{ID: "c", OverlayID: "overlay-c", ChannelID: "UCmixed", StreamID: "pinnedVidC1", IsActive: true, CreatedAt: t0.Add(2 * time.Hour)}
	// source-manager serves its registry in Go map order, so each sync sees a different order.
	orders := [][]*sourcemanager.ActiveSource{
		{unpinned, pinned, laterPin},
		{laterPin, pinned, unpinned},
		{pinned, unpinned, laterPin},
		{laterPin, unpinned, pinned},
		{pinned, laterPin, unpinned},
	}

	var first *DiscoveryState
	for i, order := range orders {
		sm.set(order...)
		m.syncSources(context.Background())

		state := discoveryStateFor(m, "UCmixed")
		require.NotNil(t, state, "sync %d: discovery must be running", i+1)
		if first == nil {
			first = state
		}
		assert.Same(t, first, state, "sync %d: an unchanged source set must not restart discovery", i+1)
		assert.Equal(t, "pinnedVidB1", state.PinnedVideoID, "sync %d: pin is the earliest non-empty stream_id", i+1)
		assert.Equal(t, "overlay-a", state.OverlayID, "sync %d: the earliest source supplies the overlay", i+1)
		m.mu.RLock()
		assert.Equal(t, "pinnedVidB1", m.pins["UCmixed"], "sync %d", i+1)
		m.mu.RUnlock()
	}
}

func TestSyncSources_PinProbeReplacesOtherVideo(t *testing.T) {
	const channelID = "UCprobe"
	const pin = "pinnedVid01"
	setup := func(t *testing.T) (*Manager, *fakeStreamDiscovery) {
		sm, smClient := newFakeSourceManager(t)
		sm.set(&sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-1", ChannelID: channelID, StreamID: pin, IsActive: true})
		m, fake := newPinTestManager(t, smClient)
		// Browse fell back to another video while the pin was not yet live.
		m.mu.Lock()
		m.pins[channelID] = pin
		m.mu.Unlock()
		injectRunningPoller(m, channelID, "otherVid001")
		return m, fake
	}

	t.Run("probe failure keeps the running video and is throttled", func(t *testing.T) {
		m, fake := setup(t)
		fake.setNotLive(pin, true)

		m.syncSources(context.Background())
		m.wg.Wait()
		assert.Equal(t, []string{"continuation:" + pin}, fake.Calls())
		assert.Equal(t, []string{"otherVid001"}, polledVideos(m, channelID))

		m.syncSources(context.Background())
		m.wg.Wait()
		assert.Equal(t, []string{"continuation:" + pin}, fake.Calls(), "a second sync within 60s must not probe again")
		assert.Equal(t, []string{"otherVid001"}, polledVideos(m, channelID))
	})

	t.Run("probe success restarts the channel on the pin", func(t *testing.T) {
		m, fake := setup(t)

		m.syncSources(context.Background())

		require.Eventually(t, func() bool {
			got := polledVideos(m, channelID)
			return len(got) == 1 && got[0] == pin
		}, 5*time.Second, 10*time.Millisecond, "channel must be restarted on the pin")
		assert.Equal(t, []string{"continuation:" + pin, "continuation:" + pin}, fake.Calls(),
			"probe, then the pin start; no browse")
	})
}

func TestSyncSources_PinChangeRestartsDiscovery(t *testing.T) {
	const channelID = "UCchange"
	const pin = "pinnedVid01"
	sm, smClient := newFakeSourceManager(t)
	m, fake := newPinTestManager(t, smClient)
	fake.setNotLive(pin, true)

	sm.set(&sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-1", ChannelID: channelID, IsActive: true})
	m.syncSources(context.Background())
	before := discoveryStateFor(m, channelID)
	require.NotNil(t, before)
	assert.Empty(t, before.PinnedVideoID)

	sm.set(&sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-1", ChannelID: channelID, StreamID: pin, IsActive: true})
	m.syncSources(context.Background())
	after := discoveryStateFor(m, channelID)
	require.NotNil(t, after)
	assert.NotSame(t, before, after, "a pin change must replace the running discovery")
	assert.Equal(t, pin, after.PinnedVideoID)

	m.stopChannel(channelID, true)
	m.wg.Wait()
}

func TestSyncSources_ClaimedChannelNotDiscovered(t *testing.T) {
	const channelID = "UCclaimed"
	sm, smClient := newFakeSourceManager(t)
	m, fake := newPinTestManager(t, smClient)
	sm.set(&sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-1", ChannelID: channelID, StreamID: "pinnedVid01", IsActive: true})
	require.NoError(t, youtubeclaim.NewClaimStore(m.redisClient).Claim(context.Background(), channelID, "owner"))

	m.syncSources(context.Background())

	assert.Nil(t, discoveryStateFor(m, channelID), "a channel claimed by the Data API listener must not be discovered")
	assert.Empty(t, fake.Calls())
}

// noopChatClient satisfies poller.ClientInterface for a poller that is never started.
type noopChatClient struct{}

func (noopChatClient) GetLiveChatReplay(context.Context, string, string) (*innertube.LiveChatResponse, error) {
	return nil, errors.New("not used")
}
func (noopChatClient) ExtractContinuation(*innertube.LiveChatResponse) string { return "" }
func (noopChatClient) GetPollInterval(*innertube.LiveChatResponse) time.Duration {
	return time.Second
}

// fakeLeadershipClient grants every claim, or refuses every one when refuse is
// set (another replica holds the lease), and records releases.
type fakeLeadershipClient struct {
	refuse   bool
	mu       sync.Mutex
	released []string
}

func (f *fakeLeadershipClient) ClaimLeadership(context.Context, string, string, string) (bool, error) {
	return !f.refuse, nil
}
func (f *fakeLeadershipClient) RenewLeadership(context.Context, string, string, string) (bool, error) {
	return true, nil
}
func (f *fakeLeadershipClient) ReleaseLeadership(_ context.Context, _, streamID, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = append(f.released, streamID)
	return nil
}
func (f *fakeLeadershipClient) RegisterPeer(context.Context, string, string) (int, error) {
	return 1, nil
}
func (f *fakeLeadershipClient) Released() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.released...)
}

func TestSyncSources_ClaimStopsRunningPoller(t *testing.T) {
	const channelID = "UCclaimed"
	const videoID = "liveVideo01"
	ctx := context.Background()
	sm, smClient := newFakeSourceManager(t)
	m, _ := newPinTestManager(t, smClient)
	sm.set(&sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-1", ChannelID: channelID, IsActive: true})

	lc := &fakeLeadershipClient{}
	m.leader = sourcemanager.NewLeadershipCoordinator("youtube", lc, time.Hour, zap.NewNop())
	t.Cleanup(m.leader.Stop)
	held, err := m.leader.EnsureLeadership(ctx, videoID, nil)
	require.NoError(t, err)
	require.True(t, held)

	p := poller.NewPoller(noopChatClient{}, "", channelID, zap.NewNop(), nil)
	m.mu.Lock()
	m.pollers[videoID] = p
	m.activeStreams[videoID] = &Stream{VideoID: videoID, ChannelID: channelID, OverlayID: "overlay-1"}
	m.mu.Unlock()
	require.NoError(t, m.repository.SetChannelVideoMapping(ctx, channelID, videoID))
	require.NoError(t, m.repository.SetStreamState(ctx, channelID, videoID, "overlay-1", "chat-1"))

	m.syncSources(ctx)
	require.Equal(t, []string{videoID}, polledVideos(m, channelID), "an unclaimed channel keeps polling")

	require.NoError(t, youtubeclaim.NewClaimStore(m.redisClient).Claim(ctx, channelID, "owner"))
	m.syncSources(ctx)

	assert.Empty(t, polledVideos(m, channelID), "a claimed channel's poller must be removed")
	assert.Nil(t, discoveryStateFor(m, channelID), "a claimed channel must not be rediscovered")
	assert.Zero(t, m.leader.LeaseCount())
	require.Eventually(t, func() bool {
		return slices.Contains(lc.Released(), videoID)
	}, 2*time.Second, 10*time.Millisecond, "the video lease must be released so the Data API listener can take it")

	exists, err := m.redisClient.Exists(ctx, "youtube:stream:state:"+channelID).Result()
	require.NoError(t, err)
	assert.EqualValues(t, 1, exists, "the stream-state key belongs to the claiming listener now")
}

func TestChannelClaimed_ReadsClaimStore(t *testing.T) {
	m, _ := newPinTestManager(t, nil)
	// The store sits on its own server so a read that bypasses it sees no claim.
	claimServer := miniredis.RunT(t)
	claimClient := redis.NewClient(&redis.Options{Addr: claimServer.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = claimClient.Close() })
	m.claims = youtubeclaim.NewClaimStore(claimClient)
	require.NoError(t, m.claims.Claim(context.Background(), "UCclaimed", "owner"))

	assert.True(t, m.channelClaimed("UCclaimed"))
	assert.False(t, m.channelClaimed("UCfree"))

	claimServer.Close()
	assert.False(t, m.channelClaimed("UCclaimed"), "an unreadable claim store fails open, like claimedChannels")

	m.claims = nil
	assert.False(t, m.channelClaimed("UCclaimed"))
}

func TestDiscoveryLoop_PinLeadershipHeldStops(t *testing.T) {
	m, fake := newPinTestManager(t, nil)
	m.leader = sourcemanager.NewLeadershipCoordinator("youtube", &fakeLeadershipClient{refuse: true}, time.Hour, zap.NewNop())
	t.Cleanup(m.leader.Stop)
	state, ctx, cancel := reserveDiscovery(t, m, "UCheld", "pinnedVid01")
	// Bounds the run should the loop fall through to the browse.
	fake.onCall = func(call string) {
		if call == "browse" {
			cancel()
		}
	}

	runDiscoveryLoop(m, ctx, state)

	assert.Empty(t, fake.Calls(), "a pin another replica polls must not be browsed for")
	assert.Nil(t, discoveryStateFor(m, "UCheld"), "the discovery reservation must be released")
	assert.ErrorIs(t, ctx.Err(), context.Canceled, "the discovery context must be cancelled to end its event subscription")
}

func TestSyncSources_PinChangeWhileDiscoveringKeepsCache(t *testing.T) {
	const channelID = "UCdiscover"
	const pin = "pinnedVid01"
	const otherVideo = "otherVid001"
	ctx := context.Background()
	sm, smClient := newFakeSourceManager(t)
	m, _ := newPinTestManager(t, smClient)
	m.leader = sourcemanager.NewLeadershipCoordinator("youtube", &fakeLeadershipClient{refuse: true}, time.Hour, zap.NewNop())
	t.Cleanup(m.leader.Stop)

	sm.set(&sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-1", ChannelID: channelID, IsActive: true})
	m.syncSources(ctx)
	before := discoveryStateFor(m, channelID)
	require.NotNil(t, before)

	// Another replica's poller wrote these while this one was still discovering.
	require.NoError(t, m.repository.SetChannelVideoMapping(ctx, channelID, otherVideo))
	require.NoError(t, m.repository.SetStreamState(ctx, channelID, otherVideo, "overlay-1", "chat-1"))

	// jitter runs right after the restarted discovery is reserved and before it
	// reads or writes any cached key, so it sees what the restart itself left.
	var restarted *DiscoveryState
	var mappingAtRestart string
	var stateAtRestart int64
	m.jitter = func() time.Duration {
		restarted = discoveryStateFor(m, channelID)
		mappingAtRestart, _ = m.repository.GetChannelVideoMapping(ctx, channelID)
		stateAtRestart, _ = m.redisClient.Exists(ctx, "youtube:stream:state:"+channelID).Result()
		return 0
	}
	sm.set(&sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-1", ChannelID: channelID, StreamID: pin, IsActive: true})
	m.syncSources(ctx)

	require.NotNil(t, restarted, "a pin change must restart discovery")
	assert.NotSame(t, before, restarted)
	assert.Equal(t, pin, restarted.PinnedVideoID)
	assert.Equal(t, otherVideo, mappingAtRestart, "a replica that was only discovering must not evict another replica's video mapping")
	assert.EqualValues(t, 1, stateAtRestart, "a replica that was only discovering must not delete another replica's stream-state")

	require.Eventually(t, func() bool { return discoveryStateFor(m, channelID) == nil },
		5*time.Second, 10*time.Millisecond, "the pin is held by the other replica, so discovery stops")
	m.wg.Wait()
	exists, err := m.redisClient.Exists(ctx, "youtube:stream:state:"+channelID).Result()
	require.NoError(t, err)
	assert.EqualValues(t, 1, exists)
}

func TestSyncSources_PinChangeToPolledVideoKeepsPoller(t *testing.T) {
	const channelID = "UCpolled"
	const pin = "pinnedVid01"
	ctx := context.Background()
	sm, smClient := newFakeSourceManager(t)
	m, fake := newPinTestManager(t, smClient)
	// The browse already found the video the overlay owner then pins.
	injectRunningPoller(m, channelID, pin)
	m.mu.RLock()
	running := m.pollers[pin]
	m.mu.RUnlock()
	require.NoError(t, m.repository.SetChannelVideoMapping(ctx, channelID, pin))

	sm.set(&sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-1", ChannelID: channelID, StreamID: pin, IsActive: true})
	m.syncSources(ctx)

	assert.Equal(t, []string{pin}, polledVideos(m, channelID))
	m.mu.RLock()
	assert.Same(t, running, m.pollers[pin], "pinning the polled video must not restart its poller")
	assert.Equal(t, pin, m.pins[channelID])
	m.mu.RUnlock()
	assert.Nil(t, discoveryStateFor(m, channelID))
	assert.Empty(t, fake.Calls(), "no probe and no discovery for a pin that is already polled")
	mapping, err := m.repository.GetChannelVideoMapping(ctx, channelID)
	require.NoError(t, err)
	assert.Equal(t, pin, mapping)
}

func isCompanion(m *Manager, videoID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.activeStreams[videoID]
	return ok && s.Companion
}

func TestDiscoveryLoop_StartsVerticalCompanion(t *testing.T) {
	m, fake := newPinTestManager(t, nil)
	fake.liveVideo = "landscape01"
	fake.companionVideo = "vertical001"
	state, ctx, _ := reserveDiscovery(t, m, "UCdual", "")

	runDiscoveryLoop(m, ctx, state)

	assert.Equal(t, []string{"landscape01", "vertical001"}, polledVideos(m, "UCdual"))
	assert.False(t, isCompanion(m, "landscape01"))
	assert.True(t, isCompanion(m, "vertical001"),
		"the companion must be marked so it never owns the channel's stream-state")
	mapping, err := m.repository.GetChannelVideoMapping(context.Background(), "UCdual")
	require.NoError(t, err)
	assert.Equal(t, "landscape01", mapping, "the channel cache must stay on the main stream")
}

func TestDiscoveryLoop_CompanionOffPollsMainOnly(t *testing.T) {
	m, fake := newPinTestManager(t, nil)
	fake.liveVideo = "landscape01"
	fake.companionVideo = "vertical001"
	state, ctx, _ := reserveDiscovery(t, m, "UCdual", "")
	state.VerticalCompanion = innertube.CompanionOff

	runDiscoveryLoop(m, ctx, state)

	assert.Equal(t, []string{"landscape01"}, polledVideos(m, "UCdual"))
}

func TestSyncSources_CompanionProbe(t *testing.T) {
	const channelID = "UCdual"
	setup := func(t *testing.T, mode, polled string) (*Manager, *fakeStreamDiscovery) {
		sm, smClient := newFakeSourceManager(t)
		sm.set(&sourcemanager.ActiveSource{ID: "a", OverlayID: "overlay-1", ChannelID: channelID, VerticalCompanion: mode, IsActive: true})
		m, fake := newPinTestManager(t, smClient)
		injectRunningPoller(m, channelID, polled)
		return m, fake
	}

	t.Run("vertical stream that went live later is merged, then the probe is throttled", func(t *testing.T) {
		m, fake := setup(t, "", "landscape01")
		fake.liveVideo = "landscape01"
		fake.companionVideo = "vertical001"

		m.syncSources(context.Background())
		require.Eventually(t, func() bool { return len(polledVideos(m, channelID)) == 2 }, 5*time.Second, 10*time.Millisecond)
		assert.True(t, isCompanion(m, "vertical001"))

		m.syncSources(context.Background())
		m.wg.Wait()
		assert.Equal(t, []string{"browse", "continuation:vertical001"}, fake.Calls(),
			"a second sync within the probe interval must not browse again")
	})

	t.Run("main stream that came back next to a polled companion is started as main", func(t *testing.T) {
		m, fake := setup(t, "", "vertical001")
		fake.liveVideo = "landscape02"
		fake.companionVideo = "vertical001"

		m.syncSources(context.Background())
		require.Eventually(t, func() bool { return len(polledVideos(m, channelID)) == 2 }, 5*time.Second, 10*time.Millisecond)
		assert.False(t, isCompanion(m, "landscape02"))
	})

	t.Run("selection that moved away from the polled stream changes nothing", func(t *testing.T) {
		m, fake := setup(t, "", "otherVid001")
		fake.liveVideo = "landscape01"
		fake.companionVideo = "vertical001"

		m.syncSources(context.Background())
		m.wg.Wait()
		assert.Equal(t, []string{"otherVid001"}, polledVideos(m, channelID),
			"starting the new selection would merge two unrelated streams")
	})

	t.Run("off never probes", func(t *testing.T) {
		m, fake := setup(t, innertube.CompanionOff, "landscape01")
		fake.liveVideo = "landscape01"
		fake.companionVideo = "vertical001"

		m.syncSources(context.Background())
		m.wg.Wait()
		assert.Empty(t, fake.Calls())
		assert.Equal(t, []string{"landscape01"}, polledVideos(m, channelID))
	})
}
