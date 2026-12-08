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
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caesar/all-chat/services/youtube-listener-innertube/deletion"
	"github.com/caesar/all-chat/services/youtube-listener-innertube/innertube"
	"github.com/caesar/all-chat/services/youtube-listener-innertube/metrics"
	"github.com/caesar/all-chat/services/youtube-listener-innertube/poller"
	"github.com/caesar/all-chat/services/youtube-listener-innertube/publisher"
	"github.com/caesar/all-chat/services/youtube-listener-innertube/status"
	"github.com/caesar/all-chat/services/youtube-listener-innertube/subscribers"
	"github.com/caesar/all-chat/shared/sourcemanager"
	"github.com/caesar/all-chat/shared/youtubeclaim"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// errLeadershipHeld is returned by startPoller when another instance holds leadership
// for the stream. It is NOT a real error — the caller should fall through to discovery
// to check if the cached video ID is stale (i.e. the old stream ended and a new one started).
var errLeadershipHeld = errors.New("leadership held by another instance")

// Source represents a YouTube source configuration from source-manager
type Source struct {
	ChannelID     string
	OverlayID     string
	StreamSelect  string // Stream selection strategy (e.g. "most_viewers")
	StreamMatch   string // Match term for title_match strategy
	PinnedVideoID string // config.stream_id: a video polled directly, e.g. an unlisted stream
	// VerticalCompanion is config.vertical_companion: innertube.CompanionAuto/On/Off.
	VerticalCompanion string
}

// streamDiscovery is the part of *innertube.Discovery the manager drives. It is an
// interface so discovery and pin handling can be exercised without YouTube.
type streamDiscovery interface {
	DiscoverLiveStreams(ctx context.Context, channelID, strategy, matchTerm, companionMode string) ([]string, error)
	DiscoverAllLiveStreams(ctx context.Context, channelID, titleFilter string) ([]string, error)
	poller.ContinuationRefresher
}

// Stream represents an active YouTube stream being polled
type Stream struct {
	VideoID      string
	ChannelID    string
	OverlayID    string
	Continuation string
	StartedAt    time.Time
	// LiveChatID is the official activeLiveChatId, resolved once per stream (videos.list)
	// and published to the youtube:stream:state cache for auth-service / moderation-service.
	// Empty until resolution completes (or if no resolver is configured).
	LiveChatID string
	// Companion marks the extra vertical broadcast merged next to the channel's main
	// stream. The channel's stream-state (streamer sends, moderation) belongs to the main
	// stream, so a companion never writes or clears it.
	Companion bool
}

// DiscoveryState tracks ongoing discovery attempts for a channel
type DiscoveryState struct {
	ChannelID         string
	OverlayID         string
	StreamSelect      string // Stream selection strategy
	StreamMatch       string // Match term for title_match
	PinnedVideoID     string // Tried before the channel browse on every attempt
	VerticalCompanion string // innertube.CompanionAuto/On/Off
	// pinEnded records that YouTube reported PinnedVideoID's stream as finished.
	// The pin itself is left alone: it is the configured value syncSources compares
	// against to detect a change. Only this loop's use of it stops.
	pinEnded         bool
	StartedAt        time.Time
	Attempts         int
	CancelFunc       context.CancelFunc
	ResetBackoffChan chan struct{} // Signal to reset backoff when other platforms go live
	// LastBackoffReset is when a cross-platform event last restarted the
	// aggressive phase. Zero means never. See acceptBackoffReset.
	LastBackoffReset time.Time
}

// Manager manages active YouTube streams and coordinates with source-manager
// Matches official youtube-listener's architecture:
//   - LeadershipCoordinator for stream ownership
//   - Async discovery with exponential backoff
//   - Redis-cached channel→video mappings
//   - Overlay connection lifecycle tracking
type Manager struct {
	leader           *sourcemanager.LeadershipCoordinator
	smClient         *sourcemanager.Client // Source manager client for querying active sources
	repository       *Repository
	discovery        streamDiscovery
	publisher        *publisher.StreamPublisher
	client           *innertube.Client
	redisClient      *redis.Client
	liveChatResolver LiveChatResolver // resolves activeLiveChatId for the send/mod cache; nil = disabled
	logger           *zap.Logger
	metrics          *metrics.InnerTubeMetrics
	statusPublisher  *status.Publisher
	batchDetector    *deletion.BatchDetector  // Batch deletion detector for cleanup
	deletionBuffer   *deletion.DeletionBuffer // Deletion event buffer for cleanup
	// claims lists channels the Data API listener serves (ADR-0065); nil = none.
	claims *youtubeclaim.ClaimStore

	// subscriberRunner starts/stops the per-channel subscriber poll loop on the
	// same lifecycle boundaries as the chat poller. nil = subscriber alerts
	// disabled (credentials not configured); every call is a no-op then.
	subscriberRunner *subscribers.Runner

	mu                       sync.RWMutex
	activeStreams            map[string]*Stream             // videoID → stream state
	pollers                  map[string]*poller.Poller      // videoID → active poller
	discovering              map[string]*DiscoveryState     // channelID → discovery state
	connectedOverlays        map[string]time.Time           // overlay_id → connection_time
	channelConnectedOverlays map[string]map[string]struct{} // channel_id → overlay_ids
	// pins is the last pinned video id syncSources saw per channel; a change
	// restarts the channel, because source-manager carries no change events.
	pins map[string]string
	// pinProbedAt throttles probing a pin while the channel polls another video.
	pinProbedAt map[string]time.Time
	// discoverySince is when discovery for a channel first started, carried across
	// the cancel/restart cycles a flapping overlay causes. maxDiscoveryDuration is
	// measured from here rather than from the current loop's StartedAt, because a
	// loop that is restarted more often than once an hour would otherwise never
	// reach the give-up cap and would scrape YouTube forever. Cleared when the
	// channel stops being discovered for a reason other than a restart.
	discoverySince map[string]time.Time
	// companionProbedAt throttles looking for a vertical companion while polling.
	companionProbedAt map[string]time.Time

	// jitter overrides the discovery start spread; nil = random 0-5s.
	jitter func() time.Duration

	// Demand-driven gating (Phase 5 gap closure)
	demandMu         sync.RWMutex
	demandedChannels map[string]bool // channelID -> has demand; nil = no filtering (backward compat)

	// Discovery give-up tracking: channels whose discovery loop stopped after
	// maxDiscoveryDuration of fruitless polling, each with the overlays it serves.
	// Periodic sync skips these until a refresh (demand change, Rediscover, or a
	// go-live on another platform of one of those overlays) clears the marker.
	// Guarded by gaveUpMu.
	gaveUpMu        sync.Mutex
	gaveUpDiscovery map[string]map[string]struct{} // channelID → overlay IDs

	// Per-channel debounce timers for demand-loss. Cancelled if demand is restored
	// before the timer fires, preventing brief WebSocket disconnects from killing
	// the poller and losing messages that the api-gateway replay buffer captured.
	demandStopMu     sync.Mutex
	demandStopTimers map[string]*time.Timer // channelID -> pending stop timer

	stopChan chan struct{}
	wg       sync.WaitGroup
}

// NewManager creates a new stream manager
func NewManager(
	leader *sourcemanager.LeadershipCoordinator,
	smClient *sourcemanager.Client,
	repository *Repository,
	discovery *innertube.Discovery,
	publisher *publisher.StreamPublisher,
	client *innertube.Client,
	redisClient *redis.Client,
	liveChatResolver LiveChatResolver,
	logger *zap.Logger,
	m *metrics.InnerTubeMetrics,
	batchDetector *deletion.BatchDetector,
	deletionBuffer *deletion.DeletionBuffer,
) *Manager {
	var claims *youtubeclaim.ClaimStore
	if redisClient != nil {
		claims = youtubeclaim.NewClaimStore(redisClient)
	}
	return &Manager{
		leader:                   leader,
		smClient:                 smClient,
		repository:               repository,
		discovery:                discovery,
		publisher:                publisher,
		client:                   client,
		redisClient:              redisClient,
		liveChatResolver:         liveChatResolver,
		logger:                   logger,
		metrics:                  m,
		statusPublisher:          status.NewPublisher(redisClient, logger),
		batchDetector:            batchDetector,
		deletionBuffer:           deletionBuffer,
		claims:                   claims,
		activeStreams:            make(map[string]*Stream),
		pollers:                  make(map[string]*poller.Poller),
		discovering:              make(map[string]*DiscoveryState),
		connectedOverlays:        make(map[string]time.Time),
		channelConnectedOverlays: make(map[string]map[string]struct{}),
		pins:                     make(map[string]string),
		pinProbedAt:              make(map[string]time.Time),
		discoverySince:           make(map[string]time.Time),
		companionProbedAt:        make(map[string]time.Time),
		gaveUpDiscovery:          make(map[string]map[string]struct{}),
		demandStopTimers:         make(map[string]*time.Timer),
		stopChan:                 make(chan struct{}),
	}
}

// SetSubscriberRunner wires the per-channel subscriber poll loop. Nil (the
// default) disables subscriber alerts entirely; a nil-receiver Runner is also
// a no-op, so every call site below is unconditional.
func (m *Manager) SetSubscriberRunner(r *subscribers.Runner) {
	m.subscriberRunner = r
}

// Start begins managing streams (non-blocking)
// Matches official youtube-listener pattern: periodic sync + PostgreSQL LISTEN
func (m *Manager) Start(ctx context.Context) error {
	m.logger.Info("Starting stream manager")

	// Start periodic sync (every 30s, matches official listener)
	m.wg.Add(1)
	go m.periodicSync(ctx)

	// Heartbeat the youtube:stream:state live-chat-id cache so it stays fresh while a
	// stream is live and expires shortly after it ends (see streamStateRefreshLoop).
	m.wg.Add(1)
	go m.streamStateRefreshLoop(ctx)

	// One subscription to every overlay's cross-platform events (platform:event:*),
	// so a go-live elsewhere reaches discovery loops and parked channels alike.
	m.wg.Add(1)
	go m.platformEventLoop(ctx)

	// TODO: Add PostgreSQL LISTEN for instant source changes
	// For now, rely on periodic sync only

	return nil
}

// OnOverlayConnected handles overlay connection events from API Gateway
// Triggers async discovery for all YouTube sources in the overlay
func (m *Manager) OnOverlayConnected(overlayID string, sources []Source) {
	m.logger.Info("Overlay connected",
		zap.String("overlay_id", overlayID),
		zap.Int("youtube_source_count", len(sources)),
	)

	// Track overlay connection
	m.mu.Lock()
	m.connectedOverlays[overlayID] = time.Now()
	m.mu.Unlock()

	// Start async discovery for each YouTube source the Data API listener does not serve
	for _, source := range sources {
		if m.channelClaimed(source.ChannelID) {
			continue
		}
		m.startAsyncDiscovery(source.ChannelID, overlayID, DiscoveryOpts{PinnedVideoID: source.PinnedVideoID})
	}
}

// OnOverlayDisconnected handles overlay disconnection events
// Stops pollers after debounce delay if no other overlays connected
func (m *Manager) OnOverlayDisconnected(overlayID string) {
	m.logger.Info("Overlay disconnected",
		zap.String("overlay_id", overlayID),
	)

	// Remove overlay from tracking
	m.mu.Lock()
	delete(m.connectedOverlays, overlayID)

	// Check which channels are affected
	channelsToCheck := make([]string, 0)
	for channelID, overlays := range m.channelConnectedOverlays {
		if _, exists := overlays[overlayID]; exists {
			delete(overlays, overlayID)
			if len(overlays) == 0 {
				channelsToCheck = append(channelsToCheck, channelID)
				delete(m.channelConnectedOverlays, channelID)
			}
		}
	}
	m.mu.Unlock()

	// Stop pollers for channels with no connected overlays (debounced to handle reconnects)
	for _, channelID := range channelsToCheck {
		go m.stopPollerAfterDebounce(channelID, 5*time.Second)
	}
}

// DiscoveryOpts holds optional parameters for stream discovery.
type DiscoveryOpts struct {
	StreamSelect  string // Stream selection strategy (e.g. "most_viewers")
	StreamMatch   string // Match term for title_match strategy
	PinnedVideoID string // Video tried before the channel browse
	// VerticalCompanion is innertube.CompanionAuto/On/Off.
	VerticalCompanion string
}

// startAsyncDiscovery starts background discovery for a channel
// Checks Redis cache first, falls back to HTML discovery
func (m *Manager) startAsyncDiscovery(channelID, overlayID string, opts DiscoveryOpts) {
	streamSelect := opts.StreamSelect
	streamMatch := opts.StreamMatch

	// Build the discovery state up front so we can reserve the m.discovering slot
	// synchronously, before any slow work. Previously the slot was only written
	// *after* a 0-5s jitter sleep and a Redis round-trip, leaving a multi-second
	// TOCTOU window in which concurrent callers (periodic sync, overlay-connect,
	// demand updates) each passed the guard and spawned a duplicate discovery
	// loop. Those loops leaked and hammered YouTube independently — observed as
	// 8+ concurrent loops scraping the same offline channel.
	discoveryCtx, cancel := context.WithCancel(context.Background())
	state := &DiscoveryState{
		ChannelID:         channelID,
		OverlayID:         overlayID,
		StreamSelect:      streamSelect,
		StreamMatch:       streamMatch,
		PinnedVideoID:     opts.PinnedVideoID,
		VerticalCompanion: opts.VerticalCompanion,
		StartedAt:         time.Now(),
		Attempts:          0,
		CancelFunc:        cancel,
		ResetBackoffChan:  make(chan struct{}, 1), // Buffered to prevent blocking
	}

	m.mu.Lock()

	// Check if already discovering
	if existing, exists := m.discovering[channelID]; exists {
		m.logger.Debug("Discovery already in progress",
			zap.String("channel_id", channelID),
			zap.String("existing_overlay_id", existing.OverlayID),
		)
		m.mu.Unlock()
		cancel()
		return
	}

	// Track channel→overlay connection
	if _, exists := m.channelConnectedOverlays[channelID]; !exists {
		m.channelConnectedOverlays[channelID] = make(map[string]struct{})
	}
	m.channelConnectedOverlays[channelID][overlayID] = struct{}{}

	// Reserve the discovery slot now, before the jitter/Redis work below, so a
	// concurrent caller observes it as in-progress and bails out.
	m.discovering[channelID] = state

	// Inherit the give-up deadline from an earlier loop for this channel, so a
	// restart (demand flap, pin change) continues the hour rather than beginning
	// a new one. Without this the cap is unreachable for any channel restarted
	// more often than maxDiscoveryDuration.
	if since, ok := m.discoverySince[channelID]; ok {
		state.StartedAt = since
	} else {
		m.discoverySince[channelID] = state.StartedAt
	}

	m.mu.Unlock()

	// Jitter to avoid thundering-herd on YouTube watch page when many channels start simultaneously
	// (e.g. pod restart with 20+ channels). Random 0-5s spread reduces 429 rate limiting.
	jitter := time.Duration(rand.IntN(5000)) * time.Millisecond
	if m.jitter != nil {
		jitter = m.jitter()
	}
	time.Sleep(jitter)

	// Check Redis cache first
	ctx := context.Background()
	cachedVideoID, err := m.repository.GetChannelVideoMapping(ctx, channelID)
	if err == nil && cachedVideoID != "" {
		m.logger.Info("Using cached video ID, starting poller immediately",
			zap.String("channel_id", channelID),
			zap.String("video_id", cachedVideoID),
		)
		// Start poller with cached video ID.
		// If another instance already holds leadership (errLeadershipHeld) we still fall
		// through to async discovery: the other instance might be polling a stale/ended
		// stream whose video ID was never evicted from the cache (e.g. stream ended without
		// a liveChatEnded error). Discovery will find the new video ID and overwrite the cache.
		if err := m.startPoller(ctx, channelID, cachedVideoID, overlayID); err != nil {
			if !errors.Is(err, errLeadershipHeld) {
				m.logger.Error("Failed to start poller with cached video ID, falling back to discovery",
					zap.String("channel_id", channelID),
					zap.String("video_id", cachedVideoID),
					zap.Error(err),
				)
			}
			// Fall through to async discovery below (covers both real errors and leadership contention)
		} else {
			// Poller started from cache — release the discovery reservation we
			// took above and stop, no discovery loop needed.
			m.cleanupDiscoveryState(state)
			cancel()
			return
		}
	}

	// No cache hit, start async discovery
	m.logger.Info("No cached video ID, starting async discovery",
		zap.String("channel_id", channelID),
		zap.String("overlay_id", overlayID),
	)

	// Start discovery loop in background
	m.wg.Add(1)
	go m.discoveryLoop(discoveryCtx, state)
}

// maxDiscoveryDuration caps how long discovery will poll YouTube for a single
// channel before giving up. A channel that is simply offline (streamer not
// live) would otherwise be scraped from YouTube every ~60s forever; across many
// such channels that is an unacceptable, near-DDoS request volume against
// YouTube's InnerTube endpoints. After this much wall-clock time of fruitless
// polling the loop stops, surfaces an error on the platform indicator, and waits
// for a refresh before polling again: a demand change (see
// clearGaveUpForDemandChanges), a Rediscover, or another platform on one of the
// channel's overlays going live (see resumeParkedForOverlay).
const maxDiscoveryDuration = 1 * time.Hour

// discoveryLoop attempts discovery with exponential backoff.
// Backoff sequence: 10s, 20s, 30s, 60s — aggressive detection capped at 1 minute so a
// channel going live is picked up within ~1m. The loop gives up after
// maxDiscoveryDuration of fruitless polling (see giveUpDiscovery) so we never hammer
// YouTube indefinitely for an offline channel. Discovery only runs for demanded
// channels (an overlay is connected), so the 1m cap stays well within YouTube's
// tolerance for the InnerTube channel-page scrape.
func (m *Manager) discoveryLoop(ctx context.Context, state *DiscoveryState) {
	defer m.wg.Done()

	// Track concurrent loops per channel so a leak is visible directly rather than
	// having to be inferred from the scrape rate. Every exit path below runs this
	// defer, so the gauge returns to 0 when the last loop for the channel stops.
	if m.metrics != nil {
		m.metrics.DiscoveryLoopsActive.WithLabelValues(metrics.ServiceLabel, state.ChannelID).Inc()
		defer m.metrics.DiscoveryLoopsActive.WithLabelValues(metrics.ServiceLabel, state.ChannelID).Dec()
	}

	// Exponential backoff capped at 1 minute. Keep polling indefinitely until a stream is
	// discovered or the source is deactivated.
	backoffSequence := []time.Duration{
		10 * time.Second,
		20 * time.Second,
		30 * time.Second,
		60 * time.Second, // Max backoff - continue at 1m intervals
	}

	for {
		// Check if context cancelled (source deactivated or service shutdown)
		select {
		case <-ctx.Done():
			m.logger.Info("Discovery cancelled",
				zap.String("channel_id", state.ChannelID),
				zap.Int("attempts", state.Attempts),
			)
			m.cleanupDiscoveryState(state)
			return
		default:
		}

		// Defence in depth against orphaned loops: if we no longer hold the
		// reservation, another loop owns this channel and we must stop. An orphan is
		// invisible to reconcileDemand (which can only cancel states still in
		// m.discovering), so nothing else would ever stop it before the give-up cap.
		// Cancelling our own context here is safe: every path that starts a poller
		// returns from this loop immediately, so no poller is bound to this context
		// at the top of an iteration.
		if !m.ownsDiscovery(state) {
			m.logger.Info("Discovery reservation lost to another loop, exiting",
				zap.String("channel_id", state.ChannelID),
				zap.Int("attempts", state.Attempts),
			)
			state.CancelFunc()
			return
		}

		// Hard wall-clock cap: stop polling YouTube once we've spent
		// maxDiscoveryDuration looking for a stream that never appeared. Surface
		// an error and park until a refresh, rather than scraping forever.
		if time.Since(state.StartedAt) >= maxDiscoveryDuration {
			m.giveUpDiscovery(state)
			return
		}

		// Attempt discovery
		state.Attempts++
		if m.metrics != nil {
			m.metrics.DiscoveryAttempts.WithLabelValues(metrics.ServiceLabel, state.ChannelID).Inc()
		}
		m.logger.Info("Attempting discovery",
			zap.String("channel_id", state.ChannelID),
			zap.Int("attempt", state.Attempts),
			zap.String("strategy", state.StreamSelect),
		)

		// A pinned video is polled by id because the channel browse never lists an
		// unlisted stream. It is cached before startPoller so a non-leader replica's
		// syncSources finds its leader key and stays out of discovery.
		//
		// The pin stops being tried once YouTube reports its stream has ended,
		// because that verdict does not change: re-probing it on every attempt
		// doubles our request rate against YouTube for as long as the channel stays
		// offline, which is what tripped AllChatYouTubeDiscoveryRetryStorm. Every
		// other failure (429, network, a stream that has not started yet) may clear,
		// so the pin is kept and retried -- that is the case the pin-first path
		// exists for.
		if pin := state.PinnedVideoID; pin != "" && !state.pinEnded {
			if err := m.repository.SetChannelVideoMapping(ctx, state.ChannelID, pin); err != nil {
				m.logger.Warn("Failed to cache pinned video ID",
					zap.String("channel_id", state.ChannelID),
					zap.String("video_id", pin),
					zap.Error(err),
				)
			}
			err := m.startPoller(ctx, state.ChannelID, pin, state.OverlayID)
			if err == nil {
				m.cleanupDiscoveryState(state)
				return
			}
			if errors.Is(err, errLeadershipHeld) {
				// No poller is bound to ctx here, so cancelling it only ends the
				// cross-platform subscription another replica has no use for.
				m.cleanupDiscoveryState(state)
				state.CancelFunc()
				return
			}
			state.pinEnded = errors.Is(err, innertube.ErrStreamEnded)
			m.logger.Info("Pinned video not pollable, falling back to channel browse",
				zap.String("channel_id", state.ChannelID),
				zap.String("video_id", pin),
				zap.Bool("pin_ended", state.pinEnded),
				zap.Error(err),
			)
		}

		// discoveryErr captures why this attempt failed so the backoff warning can
		// surface it. Without this, schema regressions (e.g. YouTube replacing
		// videoRenderer with lockupViewModel) look identical to "channel offline".
		var discoveryErr error

		// Multi-stream strategies: discover and poll every matching stream
		if innertube.IsMultiStreamStrategy(state.StreamSelect) {
			titleFilter := ""
			if state.StreamSelect == innertube.StrategyTitleMatchAll {
				titleFilter = state.StreamMatch
			}
			videoIDs, err := m.discovery.DiscoverAllLiveStreams(ctx, state.ChannelID, titleFilter)
			if err == nil {
				m.logger.Info("All-streams discovery successful",
					zap.String("channel_id", state.ChannelID),
					zap.Int("stream_count", len(videoIDs)),
					zap.Int("attempts", state.Attempts),
				)
				started := 0
				for _, vid := range videoIDs {
					if err := m.repository.SetChannelVideoMapping(ctx, state.ChannelID, vid); err != nil {
						m.logger.Warn("Failed to cache video ID", zap.String("video_id", vid), zap.Error(err))
					}
					if err := m.startPoller(ctx, state.ChannelID, vid, state.OverlayID); err != nil {
						if !errors.Is(err, errLeadershipHeld) {
							m.logger.Warn("Failed to start poller for stream", zap.String("video_id", vid), zap.Error(err))
						}
					} else {
						started++
					}
				}
				if started > 0 {
					m.cleanupDiscoveryState(state)
					return
				}
				// All pollers failed (leadership held etc.) — fall through to backoff
				discoveryErr = errors.New("all pollers failed to start (leadership contention)")
			} else {
				discoveryErr = err
			}
		} else {
			// Single-stream strategies
			videoIDs, err := m.discovery.DiscoverLiveStreams(ctx, state.ChannelID, state.StreamSelect, state.StreamMatch, state.VerticalCompanion)
			if err == nil {
				videoID := videoIDs[0]
				m.logger.Info("Discovery successful",
					zap.String("channel_id", state.ChannelID),
					zap.String("video_id", videoID),
					zap.Int("attempts", state.Attempts),
					zap.Duration("total_time", time.Since(state.StartedAt)),
				)

				// Persist to Redis cache
				if err := m.repository.SetChannelVideoMapping(ctx, state.ChannelID, videoID); err != nil {
					m.logger.Warn("Failed to cache video ID",
						zap.String("channel_id", state.ChannelID),
						zap.String("video_id", videoID),
						zap.Error(err),
					)
				}

				// Start poller
				if err := m.startPoller(ctx, state.ChannelID, videoID, state.OverlayID); err != nil {
					if errors.Is(err, errLeadershipHeld) {
						m.logger.Info("Another instance claimed leadership for newly-discovered stream",
							zap.String("channel_id", state.ChannelID),
							zap.String("video_id", videoID),
						)
						m.cleanupDiscoveryState(state)
						return
					}
					m.logger.Error("Failed to start poller after discovery, will retry",
						zap.String("channel_id", state.ChannelID),
						zap.String("video_id", videoID),
						zap.Error(err),
					)
					discoveryErr = err
					// Fall through to backoff and retry the whole discovery+poller process
				} else {
					for _, companionID := range videoIDs[1:] {
						m.startCompanionPoller(ctx, state.ChannelID, companionID, state.OverlayID)
					}
					m.cleanupDiscoveryState(state)
					return
				}
			} else {
				discoveryErr = err
			}
		}

		// Discovery failed or all pollers failed — apply backoff
		attemptIndex := state.Attempts - 1
		if attemptIndex >= len(backoffSequence) {
			attemptIndex = len(backoffSequence) - 1
		}
		backoffDuration := backoffSequence[attemptIndex]

		m.logger.Warn("Discovery failed, applying backoff",
			zap.String("channel_id", state.ChannelID),
			zap.Duration("backoff", backoffDuration),
			zap.Int("attempt", state.Attempts),
			zap.Error(discoveryErr),
		)

		// Notify overlay: channel is reconnecting (no live stream found yet)
		nextRetry := time.Now().Add(backoffDuration)
		m.statusPublisher.Publish(ctx, status.Message{
			Platform:     "youtube",
			ChannelID:    state.ChannelID,
			Status:       "reconnecting",
			NextRetryAt:  &nextRetry,
			ErrorMessage: "Searching for stream",
		})

		// Wait with backoff, reset signal, or context cancellation
		timer := time.NewTimer(backoffDuration)
		select {
		case <-ctx.Done():
			timer.Stop()
			m.cleanupDiscoveryState(state)
			return
		case <-state.ResetBackoffChan:
			// Cross-platform trigger: another platform went live, retry immediately.
			timer.Stop()
			m.acceptBackoffReset(state)
			// Continue to next attempt immediately
		case <-timer.C:
			// Backoff elapsed, continue to next attempt
		}
	}
}

// minBackoffResetInterval is how long a channel must go without a cross-platform
// reset before the next one may restart the aggressive discovery phase.
//
// It has to exceed the spacing of a storm to damp one: the events that fired the
// alert arrived 2-6 minutes apart, so anything under ~6m would still have let
// every one of them rewind the ladder. 15m clears that with margin and is still
// far below maxDiscoveryDuration (1h), so a genuinely dormant channel can be
// re-triggered several times before discovery gives up.
const minBackoffResetInterval = 15 * time.Minute

// acceptBackoffReset decides whether a cross-platform event may restart the
// aggressive discovery phase, and zeroes the attempt counter when it may.
//
// The signal is worth acting on because a sibling platform going live means this
// streamer is probably about to be live on YouTube too. But it is only worth
// acting on ONCE per going-live: a source that emits stream.online every few
// minutes (a flapping Twitch stream, or an overlay whose subscriptions churn)
// otherwise rewinds the ladder forever and the loop never reaches its 60s cap.
// That is exactly what fired AllChatYouTubeDiscoveryRetryStorm for channel
// UCWEN7sIzZ7Mp56CsOleXzdw at 0.037/sec. A rejected reset still retries
// immediately — the caller has already stopped the timer — it just leaves
// Attempts alone so the next wait is the next step up, not 10s again.
func (m *Manager) acceptBackoffReset(state *DiscoveryState) {
	if !state.LastBackoffReset.IsZero() && time.Since(state.LastBackoffReset) < minBackoffResetInterval {
		m.logger.Info("Cross-platform reset ignored for backoff, retrying without restarting the aggressive phase",
			zap.String("channel_id", state.ChannelID),
			zap.String("overlay_id", state.OverlayID),
			zap.Int("attempt", state.Attempts),
			zap.Duration("since_last_reset", time.Since(state.LastBackoffReset)),
		)
		return
	}

	state.Attempts = 0
	state.LastBackoffReset = time.Now()
	// The accepted reset also refreshes the give-up clock, keeping the behaviour
	// the cross-platform feature has always had: a go-live on another platform
	// restarts the full 1h window, because it is a strong signal the streamer is
	// about to be live on YouTube too. Only the backoff ladder is what the reset
	// storm exploited, and only its rewind is gated by minBackoffResetInterval.
	state.StartedAt = time.Now()
	m.logger.Info("Backoff reset by cross-platform event, retrying discovery immediately",
		zap.String("channel_id", state.ChannelID),
		zap.String("overlay_id", state.OverlayID),
	)
}

// giveUpDiscovery stops discovery for a channel that has been polled for
// maxDiscoveryDuration without finding a live stream. It surfaces an error on
// the platform indicator and removes the channel from the in-progress set so a
// refresh can restart discovery. The gave-up marker prevents the periodic source
// sync from immediately restarting the loop — the channel stays parked until a
// demand change, a Rediscover, or a go-live on another platform of its overlays.
func (m *Manager) giveUpDiscovery(state *DiscoveryState) {
	m.logger.Warn("Discovery gave up after max duration, awaiting refresh to avoid hammering YouTube",
		zap.String("channel_id", state.ChannelID),
		zap.Int("attempts", state.Attempts),
		zap.Duration("max_duration", maxDiscoveryDuration),
	)

	if m.metrics != nil {
		m.metrics.DiscoveryGaveUp.WithLabelValues(metrics.ServiceLabel, state.ChannelID).Inc()
	}

	ctx := context.Background()

	// Surface a distinct "paused" state (not a generic error): discovery is
	// intentionally parked until re-triggered, so the indicator must read as "action
	// needed" rather than "broken". Point the streamer at the chat monitor's
	// Rediscover — a plain overlay refresh does NOT clear the give-up marker.
	m.statusPublisher.Publish(ctx, status.Message{
		Platform:     "youtube",
		ChannelID:    state.ChannelID,
		Status:       "paused",
		ErrorMessage: "No live stream found after 1h — discovery paused until Twitch goes live on this overlay, or hit Rediscover in your chat monitor when you go live",
	})

	// Mark gave-up first, then drop the in-progress reservation, so there is no
	// window in which the channel looks idle to a concurrent periodic sync.
	m.markDiscoveryGaveUp(state.ChannelID, state.OverlayID)
	m.cleanupDiscoveryState(state)
	m.clearDiscoveryDeadline(state.ChannelID)

	if state.CancelFunc != nil {
		state.CancelFunc()
	}
}

// markDiscoveryGaveUp records that discovery for a channel has stopped and is
// awaiting a refresh. overlayID is the overlay the loop ran for; syncSources adds
// the channel's other overlays (updateParkedOverlays).
func (m *Manager) markDiscoveryGaveUp(channelID, overlayID string) {
	m.gaveUpMu.Lock()
	defer m.gaveUpMu.Unlock()
	m.gaveUpDiscovery[channelID] = map[string]struct{}{overlayID: {}}
}

// clearDiscoveryDeadline forgets when discovery for a channel first started, so
// the next one begins a fresh maxDiscoveryDuration. Called wherever discovery
// ends for a reason other than a restart: it found a stream, it gave up, or the
// channel was stopped. A restart deliberately does not call this — inheriting the
// deadline is what keeps the give-up cap reachable.
func (m *Manager) clearDiscoveryDeadline(channelID string) {
	m.mu.Lock()
	delete(m.discoverySince, channelID)
	m.mu.Unlock()
}

// hasDiscoveryGivenUp reports whether discovery for a channel is parked awaiting
// a refresh.
func (m *Manager) hasDiscoveryGivenUp(channelID string) bool {
	m.gaveUpMu.Lock()
	defer m.gaveUpMu.Unlock()
	_, parked := m.gaveUpDiscovery[channelID]
	return parked
}

// updateParkedOverlays reports whether a channel is parked and, if so, replaces
// the overlays whose go-live resumes it with the current source list, so an event
// on any overlay showing the channel wakes it, not just the one discovery ran for.
func (m *Manager) updateParkedOverlays(channelID string, overlayIDs []string) bool {
	m.gaveUpMu.Lock()
	if _, parked := m.gaveUpDiscovery[channelID]; !parked {
		m.gaveUpMu.Unlock()
		return false
	}
	overlays := make(map[string]struct{}, len(overlayIDs))
	for _, id := range overlayIDs {
		overlays[id] = struct{}{}
	}
	m.gaveUpDiscovery[channelID] = overlays
	m.gaveUpMu.Unlock()

	// The channel is already past its give-up window, so keeping the expired
	// deadline would leave a resumed discovery with none: giveUpDiscovery would
	// fire on the first attempt. Clear it so the resync starts a fresh window.
	m.clearDiscoveryDeadline(channelID)
	return true
}

// clearGaveUpForDemandChanges treats any change in a channel's demand status
// (newly demanded, or demand lost) as the refresh that re-enables discovery: it
// drops the gave-up marker so the next sync can poll YouTube again. A channel
// that stays continuously demanded keeps its marker — that is the "wait for a
// refresh" behaviour for a streamer who is simply offline for a long time.
func (m *Manager) clearGaveUpForDemandChanges(prev, demanded map[string]bool) {
	var refreshed []string
	m.gaveUpMu.Lock()
	for ch := range m.gaveUpDiscovery {
		// Indexing a nil map yields false, so this is safe when either side is nil.
		if prev[ch] != demanded[ch] {
			delete(m.gaveUpDiscovery, ch)
			refreshed = append(refreshed, ch)
			m.logger.Info("Demand change detected, clearing discovery give-up marker",
				zap.String("channel_id", ch))
		}
	}
	m.gaveUpMu.Unlock()

	// An un-parked channel starts its give-up window again: this is the explicit
	// refresh the cap waits for, not the restart churn the window exists to
	// survive. Done outside gaveUpMu because it takes m.mu.
	for _, ch := range refreshed {
		m.clearDiscoveryDeadline(ch)
	}
}

// resumeParkedForOverlay clears the give-up marker of every channel parked on
// overlayID and returns those channels. Another platform of the overlay going
// live is the refresh a parked channel waits for: the streamer is about to go
// live on YouTube too, and an overlay that stays connected around the clock
// never produces the demand change that would otherwise resume discovery.
func (m *Manager) resumeParkedForOverlay(overlayID string) []string {
	m.gaveUpMu.Lock()
	var resumed []string
	for ch, overlays := range m.gaveUpDiscovery {
		if _, ok := overlays[overlayID]; ok {
			delete(m.gaveUpDiscovery, ch)
			resumed = append(resumed, ch)
		}
	}
	m.gaveUpMu.Unlock()

	// A resumed discovery is the explicit refresh the give-up cap waits for, so
	// it starts a fresh window rather than inheriting the one that ran out
	// before the park. Same treatment clearGaveUpForDemandChanges gives a
	// demand-change refresh; it takes m.mu, hence outside gaveUpMu.
	for _, ch := range resumed {
		m.clearDiscoveryDeadline(ch)
	}
	return resumed
}

const platformEventPrefix = "platform:event:"

// platformEventLoop receives every overlay's cross-platform events (published by
// the other listeners, e.g. Twitch stream.online) on one pattern subscription for
// the manager's lifetime and hands each to onPlatformEvent.
func (m *Manager) platformEventLoop(ctx context.Context) {
	defer m.wg.Done()
	if m.redisClient == nil {
		return
	}

	pubsub := m.redisClient.PSubscribe(ctx, platformEventPrefix+"*")
	defer pubsub.Close()
	events := pubsub.Channel()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopChan:
			return
		case msg, ok := <-events:
			if !ok {
				return
			}
			m.onPlatformEvent(ctx, strings.TrimPrefix(msg.Channel, platformEventPrefix), msg.Payload)
		}
	}
}

// onPlatformEvent reacts to another platform of overlayID going live: running
// discovery loops for the overlay retry immediately, and channels parked on it
// are resumed by a fresh sync.
func (m *Manager) onPlatformEvent(ctx context.Context, overlayID, payload string) {
	m.mu.RLock()
	for _, state := range m.discovering {
		if state.OverlayID != overlayID {
			continue
		}
		m.logger.Info("Cross-platform event received, signaling backoff reset",
			zap.String("channel_id", state.ChannelID),
			zap.String("overlay_id", overlayID),
			zap.String("event", payload),
		)
		select {
		case state.ResetBackoffChan <- struct{}{}:
		default:
			// A reset is already pending.
		}
	}
	m.mu.RUnlock()

	resumed := m.resumeParkedForOverlay(overlayID)
	if len(resumed) == 0 {
		return
	}
	m.logger.Info("Cross-platform event received, resuming parked discovery",
		zap.Strings("channel_ids", resumed),
		zap.String("overlay_id", overlayID),
		zap.String("event", payload),
	)
	// The sync re-reads each channel's strategy and pin from source-manager, the
	// same path Rediscover takes.
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.syncSources(ctx)
	}()
}

// startPoller starts a poller for a discovered stream
// Claims leadership via LeadershipCoordinator before starting
func (m *Manager) startPoller(ctx context.Context, channelID, videoID, overlayID string) error {
	return m.startStreamPoller(ctx, channelID, videoID, overlayID, false)
}

// startCompanionPoller polls a channel's vertical companion broadcast next to its main
// stream. It is best-effort: a failure only costs the companion's chat, so it is logged
// and the main stream carries on. The channel→video cache stays on the main stream.
func (m *Manager) startCompanionPoller(ctx context.Context, channelID, videoID, overlayID string) {
	err := m.startStreamPoller(ctx, channelID, videoID, overlayID, true)
	switch {
	case err == nil:
		m.logger.Info("Polling vertical companion stream",
			zap.String("channel_id", channelID),
			zap.String("video_id", videoID),
		)
	case errors.Is(err, errLeadershipHeld):
	default:
		m.logger.Warn("Failed to start vertical companion poller",
			zap.String("channel_id", channelID),
			zap.String("video_id", videoID),
			zap.Error(err),
		)
	}
}

func (m *Manager) startStreamPoller(ctx context.Context, channelID, videoID, overlayID string, companion bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Check if poller already exists
	if _, exists := m.pollers[videoID]; exists {
		m.logger.Debug("Poller already running",
			zap.String("video_id", videoID),
		)
		return nil
	}

	// Claim leadership for this stream
	if m.leader != nil {
		isLeader, err := m.leader.EnsureLeadership(ctx, videoID, func(streamID string) func() {
			// Leadership loss callback
			return func() {
				m.handleLeadershipLoss(context.Background(), streamID)
			}
		}(videoID))
		if err != nil {
			return fmt.Errorf("failed to claim leadership: %w", err)
		}
		if !isLeader {
			m.logger.Debug("Leadership held by another instance",
				zap.String("video_id", videoID),
			)
			return errLeadershipHeld
		}
	}

	m.logger.Info("Starting poller for stream",
		zap.String("channel_id", channelID),
		zap.String("video_id", videoID),
		zap.String("overlay_id", overlayID),
	)

	// Get initial continuation token from watch page
	initialContinuation, visitorData, err := m.discovery.GetInitialContinuation(ctx, videoID, channelID)
	if err != nil {
		m.logger.Error("Failed to get initial continuation token",
			zap.String("video_id", videoID),
			zap.String("channel_id", channelID),
			zap.Error(err),
		)
		if m.leader != nil {
			m.leader.Release(videoID)
		}
		// If the stream has ended (isReplay or no liveChatRenderer), clear the Redis
		// cache so discovery will find the new live stream instead of retrying the ended one.
		// For transient errors (429, network), keep the cache so we retry the same video.
		errStr := err.Error()
		if errors.Is(err, innertube.ErrStreamEnded) ||
			strings.Contains(errStr, "stream may have ended") ||
			strings.Contains(errStr, "isReplay") {
			if delErr := m.repository.DeleteChannelVideoMapping(ctx, channelID); delErr != nil {
				m.logger.Warn("Failed to clear stale video mapping", zap.Error(delErr))
			}
		}
		return fmt.Errorf("get initial continuation: %w", err)
	}

	// Create and start poller
	p := poller.NewPoller(
		m.client,
		initialContinuation,
		channelID,
		m.logger,
		&poller.PollerOptions{
			Interval:            2 * time.Second,
			VideoID:             videoID,
			VisitorData:         visitorData,
			Metrics:             m.metrics,
			Refresher:           m.discovery,
			ZeroActionThreshold: 150, // ~5 minutes at 2s floor interval
		},
	)

	// Set message callback to publish to Redis Streams
	p.SetMessageCallback(func(messages []*innertube.RawChatMessage) {
		for _, msg := range messages {
			if err := m.publisher.Publish(ctx, msg); err != nil {
				m.logger.Error("Failed to publish message",
					zap.String("message_id", msg.MessageID),
					zap.Error(err),
				)
			}
		}
	})

	if err := p.Start(ctx); err != nil {
		if m.leader != nil {
			m.leader.Release(videoID)
		}
		return fmt.Errorf("failed to start poller: %w", err)
	}

	// Track active stream and poller
	stream := &Stream{
		VideoID:      videoID,
		ChannelID:    channelID,
		OverlayID:    overlayID,
		Continuation: initialContinuation,
		StartedAt:    time.Now(),
		Companion:    companion,
	}
	m.activeStreams[videoID] = stream
	m.pollers[videoID] = p

	// Discovery for this channel is over: a poller is running. Forget the start
	// time so the next discovery, whenever the stream ends, gets a fresh
	// maxDiscoveryDuration. Safe to touch directly — m.mu is held for this whole
	// function, which is why clearDiscoveryDeadline (which takes it) is not used.
	delete(m.discoverySince, channelID)

	// Subscriber alerts share the chat poller's lifecycle: quota is spent only
	// while the stream is live on this leader.
	m.subscriberRunner.StartChannel(channelID, videoID)

	// Notify overlay: channel is now connected
	m.statusPublisher.Publish(context.Background(), status.Message{
		Platform:  "youtube",
		ChannelID: channelID,
		Status:    "connected",
	})

	// Resolve and cache the official activeLiveChatId so auth-service (streamer chat send)
	// and moderation-service can target this channel's live chat. Done off the hot path:
	// it is network I/O and must not run under m.mu, which this function holds.
	if m.liveChatResolver != nil && !companion {
		go m.resolveAndCacheLiveChat(channelID, videoID, overlayID)
	}

	// Watch for self-termination (e.g. stream went offline detected inside poller).
	// When the poller exits on its own, clean up maps and release leadership so
	// syncSources can trigger rediscovery.
	go func() {
		<-p.IsDone()

		m.mu.Lock()
		// Only clean up if this specific poller is still the registered one
		// (it might have already been replaced by stopPollerAfterDebounce).
		selfTerminated := false
		if current, exists := m.pollers[videoID]; exists && current == p {
			delete(m.pollers, videoID)
			delete(m.activeStreams, videoID)
			selfTerminated = true
			m.logger.Info("Poller self-terminated, cleaned up state",
				zap.String("channel_id", channelID),
				zap.String("video_id", videoID),
				zap.String("final_state", string(p.GetState())),
			)
		}
		m.mu.Unlock()

		// The chat poller is gone, so the subscriber loop stops with it — keyed
		// by this poller's video id, so a rediscovered stream's loop survives.
		m.subscriberRunner.StopChannel(channelID, videoID)

		// Stream ended — drop the live-chat-id cache now so a streamer send no longer
		// targets a dead chat (the heartbeat TTL would otherwise expire it within ~2m).
		if selfTerminated && !companion {
			if err := m.repository.DeleteStreamState(context.Background(), channelID); err != nil {
				m.logger.Warn("Failed to clear stream state on self-termination",
					zap.String("channel_id", channelID),
					zap.Error(err),
				)
			}
		}

		if m.leader != nil {
			m.leader.Release(videoID)
		}
	}()

	// Mark source active in the DB so the cleanup job doesn't deactivate it.
	// Fire-and-forget: log on failure but don't block poller startup.
	if m.smClient != nil {
		go func() {
			if err := m.smClient.ActivateSource(context.Background(), "youtube", channelID); err != nil {
				m.logger.Warn("Failed to activate source in DB",
					zap.String("channel_id", channelID),
					zap.Error(err),
				)
			}
		}()
	}

	return nil
}

// resolveAndCacheLiveChat resolves the official activeLiveChatId for a freshly-started
// stream (one videos.list call) and publishes it to the youtube:stream:state cache. Runs
// in its own goroutine — never under m.mu — because it performs network I/O. A failure is
// non-fatal: the listener keeps reading chat; only the streamer-send fast path is affected.
func (m *Manager) resolveAndCacheLiveChat(channelID, videoID, overlayID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	liveChatID, err := m.liveChatResolver.Resolve(ctx, videoID)
	if err != nil {
		m.logger.Warn("Failed to resolve live chat ID; streamer-send cache not populated",
			zap.String("channel_id", channelID),
			zap.String("video_id", videoID),
			zap.Error(err),
		)
		return
	}

	// Record on the stream so the heartbeat keeps the cache fresh — but only if this
	// stream is still active (it may have ended while we were resolving).
	m.mu.Lock()
	stream, ok := m.activeStreams[videoID]
	if ok {
		stream.LiveChatID = liveChatID
	}
	m.mu.Unlock()
	if !ok {
		return
	}

	if err := m.repository.SetStreamState(ctx, channelID, videoID, overlayID, liveChatID); err != nil {
		m.logger.Warn("Failed to cache stream state",
			zap.String("channel_id", channelID),
			zap.Error(err),
		)
		return
	}
	m.logger.Info("Cached YouTube live chat ID for streamer sends / moderation",
		zap.String("channel_id", channelID),
		zap.String("video_id", videoID),
		zap.String("live_chat_id", liveChatID),
	)
}

// streamStateRefreshInterval is how often the live-chat-id cache is re-published. It must be
// comfortably shorter than streamStateTTL so the entry never lapses while a stream is live.
const streamStateRefreshInterval = 30 * time.Second

// streamStateRefreshLoop periodically re-publishes the youtube:stream:state cache for every
// actively-polled stream whose live chat id has been resolved, refreshing its TTL. A stream
// that stops being polled simply drops out of the snapshot, so its entry expires after
// streamStateTTL — that is the primary cleanup path, so no teardown site has to delete it.
func (m *Manager) streamStateRefreshLoop(ctx context.Context) {
	defer m.wg.Done()

	ticker := time.NewTicker(streamStateRefreshInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopChan:
			return
		case <-ticker.C:
			for _, st := range m.streamStatesToRefresh() {
				if err := m.repository.SetStreamState(ctx, st.ChannelID, st.StreamID, st.OverlayID, st.LiveChatID); err != nil {
					m.logger.Warn("Failed to refresh stream state",
						zap.String("channel_id", st.ChannelID),
						zap.Error(err),
					)
				}
			}
		}
	}
}

// streamStatesToRefresh snapshots the active streams that have a resolved live chat id, so
// the heartbeat can re-publish them without holding m.mu during the Redis writes.
func (m *Manager) streamStatesToRefresh() []StreamState {
	m.mu.RLock()
	defer m.mu.RUnlock()

	states := make([]StreamState, 0, len(m.activeStreams))
	for _, s := range m.activeStreams {
		if s.LiveChatID == "" {
			continue
		}
		states = append(states, StreamState{
			ChannelID:  s.ChannelID,
			StreamID:   s.VideoID,
			OverlayID:  s.OverlayID,
			LiveChatID: s.LiveChatID,
		})
	}
	return states
}

// stopPollerAfterDebounce stops a poller after a debounce delay
// Allows for overlay reconnection before stopping (e.g., page refresh)
func (m *Manager) stopPollerAfterDebounce(channelID string, delay time.Duration) {
	time.Sleep(delay)

	// Check if any overlays still connected for this channel
	m.mu.RLock()
	overlays, exists := m.channelConnectedOverlays[channelID]
	hasConnections := exists && len(overlays) > 0
	m.mu.RUnlock()

	if hasConnections {
		m.logger.Debug("Overlay reconnected during debounce, keeping poller",
			zap.String("channel_id", channelID),
		)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	for videoID, stream := range m.activeStreams {
		if stream.ChannelID == channelID {
			if p, exists := m.pollers[videoID]; exists {
				m.logger.Info("Stopping poller (no connected overlays)",
					zap.String("channel_id", channelID),
					zap.String("video_id", videoID),
				)
				p.Stop()
				delete(m.pollers, videoID)
				delete(m.activeStreams, videoID)

				// The subscriber loop shares this lifecycle. Async: the stop
				// waits on an in-flight poll and must not stall the manager
				// lock; the runner deletes the map entry first, so a fresh
				// start of a different stream is unaffected.
				go m.subscriberRunner.StopChannel(channelID, videoID)

				// Release leadership
				if m.leader != nil {
					m.leader.Release(videoID)
				}

				// Cleanup batch detector state for this channel
				if m.batchDetector != nil {
					if err := m.batchDetector.Cleanup(channelID); err != nil {
						m.logger.Warn("Failed to cleanup batch detector",
							zap.String("channel_id", channelID),
							zap.Error(err),
						)
					}
				}

				// Cleanup deletion buffer for this channel (flush remaining events)
				if m.deletionBuffer != nil {
					m.deletionBuffer.Cleanup(channelID)
				}

				// Clear Redis cache to force rediscovery
				ctx := context.Background()
				if err := m.repository.DeleteChannelVideoMapping(ctx, channelID); err != nil {
					m.logger.Warn("Failed to clear channel video mapping",
						zap.String("channel_id", channelID),
						zap.Error(err),
					)
				}

				// Notify overlay: channel is now offline
				m.statusPublisher.Publish(ctx, status.Message{
					Platform:  "youtube",
					ChannelID: channelID,
					Status:    "offline",
				})

				// Mark source inactive so admin panel reflects actual state immediately
				// rather than waiting up to 24 h for the cleanup job.
				if m.smClient != nil {
					go func(chID string) {
						if err := m.smClient.DeactivateSource(context.Background(), "youtube", chID); err != nil {
							m.logger.Warn("Failed to deactivate source in DB",
								zap.String("channel_id", chID),
								zap.Error(err),
							)
						}
					}(channelID)
				}
			}
			break
		}
	}
}

// ForceRediscoverChannel forcibly restarts stream discovery for a channel. It
// recovers the "platform shows connected but no chat" case where YouTube keeps
// reporting an ended/crashed stream as live: the poller sits on a dead video ID
// (cached in Redis and held under leadership) so the periodic sync skips it and no
// messages flow until the empty-continuation timeout eventually fails over. An
// overlay owner triggers this from the /view monitor (moderation-service publishes
// on the youtube:control channel) to recover immediately.
//
// It stops every poller this pod runs for the channel, cancels any in-progress
// discovery, clears the give-up marker and, unless the channel is claimed by the
// official-API listener, the cached video mapping + stream-state, then
// kicks an immediate sync so a fresh discovery picks up the current live stream (or
// correctly reports offline). Safe to run on every pod: only the leader holds the
// poller, the Redis deletes are idempotent, and leadership election serialises who
// re-polls. overlayID is informational (logging only).
func (m *Manager) ForceRediscoverChannel(_ context.Context, channelID, overlayID string) {
	m.logger.Info("Forced rediscovery requested",
		zap.String("channel_id", channelID),
		zap.String("overlay_id", overlayID),
	)

	// A claimed channel's stream-state belongs to the Data API listener; the sync
	// below leaves the channel to it.
	m.stopChannel(channelID, !m.channelClaimed(channelID))

	// Kick an immediate sync — the canonical "discover now" path (mirrors
	// UpdateDemandedChannels). It re-reads the source's stream_select strategy from
	// source-manager and starts a fresh poller for the current live stream.
	go m.syncSources(context.Background())
}

// stopChannel tears down everything this pod runs for a channel so the next
// startAsyncDiscovery starts from scratch: every poller (a multi-stream strategy
// runs several) and its lease, the discovery loop and its reservation, and the
// give-up marker. Unlike stopPollerAfterDebounce it leaves the source active,
// because the channel is meant to come straight back.
//
// clearCache also evicts the cached video mapping, so discovery cannot re-select
// the old video, and the stream-state, so a streamer send no longer targets its
// chat. Pass false when another listener owns the channel and those keys with it.
func (m *Manager) stopChannel(channelID string, clearCache bool) {
	m.mu.Lock()
	stopped := false
	for videoID, stream := range m.activeStreams {
		if stream.ChannelID != channelID {
			continue
		}
		if p, exists := m.pollers[videoID]; exists {
			m.logger.Info("Stopping poller for channel restart",
				zap.String("channel_id", channelID),
				zap.String("video_id", videoID),
			)
			p.Stop()
			delete(m.pollers, videoID)
		}
		delete(m.activeStreams, videoID)
		if m.leader != nil {
			m.leader.Release(videoID)
		}
		stopped = true
	}
	// startAsyncDiscovery bails while m.discovering[channelID] is set.
	if state, ok := m.discovering[channelID]; ok {
		if state.CancelFunc != nil {
			state.CancelFunc()
		}
		delete(m.discovering, channelID)
	}
	m.mu.Unlock()

	if stopped {
		if m.batchDetector != nil {
			if err := m.batchDetector.Cleanup(channelID); err != nil {
				m.logger.Warn("Failed to cleanup batch detector during channel restart",
					zap.String("channel_id", channelID), zap.Error(err))
			}
		}
		if m.deletionBuffer != nil {
			m.deletionBuffer.Cleanup(channelID)
		}
	}

	m.gaveUpMu.Lock()
	delete(m.gaveUpDiscovery, channelID)
	m.gaveUpMu.Unlock()

	// A deliberate stop ends this round of discovery, so the next one starts a
	// fresh give-up window. This covers a pin change, which is a configuration
	// change by the streamer and deserves the full hour, and a channel handed to
	// the official-API listener.
	m.clearDiscoveryDeadline(channelID)

	if !clearCache {
		return
	}
	ctx := context.Background()
	if err := m.repository.DeleteChannelVideoMapping(ctx, channelID); err != nil {
		m.logger.Warn("Failed to clear channel video mapping during channel restart",
			zap.String("channel_id", channelID), zap.Error(err))
	}
	if err := m.repository.DeleteStreamState(ctx, channelID); err != nil {
		m.logger.Warn("Failed to clear stream state during channel restart",
			zap.String("channel_id", channelID), zap.Error(err))
	}
}

// handleLeadershipLoss handles loss of leadership for a stream
// Called by LeadershipCoordinator when leadership is lost
func (m *Manager) handleLeadershipLoss(ctx context.Context, videoID string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.logger.Warn("Lost leadership for stream",
		zap.String("video_id", videoID),
	)

	// Get channel ID before deleting stream
	var channelID string
	if stream, exists := m.activeStreams[videoID]; exists {
		channelID = stream.ChannelID
	}

	if p, exists := m.pollers[videoID]; exists {
		p.Stop()
		delete(m.pollers, videoID)
	}
	delete(m.activeStreams, videoID)

	// Another instance owns this stream now; stop spending quota on it here.
	// Async: the stop waits on an in-flight poll and must not stall the lock.
	if channelID != "" {
		go m.subscriberRunner.StopChannel(channelID, videoID)
	}

	// Cleanup batch detector state for this channel
	if channelID != "" && m.batchDetector != nil {
		if err := m.batchDetector.Cleanup(channelID); err != nil {
			m.logger.Warn("Failed to cleanup batch detector",
				zap.String("channel_id", channelID),
				zap.Error(err),
			)
		}
	}

	// Cleanup deletion buffer for this channel
	if channelID != "" && m.deletionBuffer != nil {
		m.deletionBuffer.Cleanup(channelID)
	}

	// Notify overlay: channel is offline (leadership lost, other instance takes over)
	if channelID != "" {
		m.statusPublisher.Publish(ctx, status.Message{
			Platform:  "youtube",
			ChannelID: channelID,
			Status:    "offline",
		})

		// Mark source inactive. The pod that wins the new leadership election will
		// call ActivateSource when it starts its poller; this pod must deactivate
		// to avoid both appearing active simultaneously.
		if m.smClient != nil {
			go func(chID string) {
				if err := m.smClient.DeactivateSource(context.Background(), "youtube", chID); err != nil {
					m.logger.Warn("Failed to deactivate source after leadership loss",
						zap.String("channel_id", chID),
						zap.Error(err),
					)
				}
			}(channelID)
		}
	}
}

// cleanupDiscoveryState releases the m.discovering reservation held by state,
// after completion or cancellation.
//
// The identity check is load-bearing. A discovery loop routinely outlives its own
// reservation: reconcileDemand cancels the context and drops the map entry
// immediately, but the goroutine only observes ctx.Done() on its next iteration —
// potentially seconds later, mid-HTTP-request. If demand returns inside that
// window a fresh loop reserves the slot, and a key-only delete from the dying loop
// would evict the *new* owner. The channel then looks idle to the 30s periodic
// sync, which spawns yet another loop while the evicted one is still running.
// Loops accumulate, and none of them can be stopped by reconcileDemand any more
// (it only cancels states still present in m.discovering), so each keeps scraping
// YouTube every 60s until maxDiscoveryDuration. Observed in production as 6 loops
// started per pod per hour for a single offline channel, tripping
// AllChatYouTubeDiscoveryRetryStorm.
func (m *Manager) cleanupDiscoveryState(state *DiscoveryState) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if current, exists := m.discovering[state.ChannelID]; exists && current == state {
		delete(m.discovering, state.ChannelID)
	}
}

// ownsDiscovery reports whether state still holds the m.discovering reservation for
// its channel. A loop that has lost the reservation must stop: another loop owns
// the channel now, and continuing would multiply the YouTube poll rate.
func (m *Manager) ownsDiscovery(state *DiscoveryState) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	return m.discovering[state.ChannelID] == state
}

// periodicSync periodically syncs active sources (fallback for PostgreSQL LISTEN)
func (m *Manager) periodicSync(ctx context.Context) {
	defer m.wg.Done()

	// Perform initial sync immediately
	m.syncSources(ctx)

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			m.syncSources(ctx)
		case <-m.stopChan:
			return
		case <-ctx.Done():
			return
		}
	}
}

// syncSources queries source-manager for active YouTube sources and starts discovery
func (m *Manager) syncSources(ctx context.Context) {
	if m.smClient == nil {
		m.logger.Debug("No source-manager client configured, skipping sync")
		return
	}

	sources, err := m.smClient.GetSources(ctx, "youtube")
	if err != nil {
		m.logger.Error("Failed to query source-manager for YouTube sources",
			zap.Error(err),
		)
		return
	}

	// Read before anything acts on a channel: a claimed channel must never reach
	// the pin-change restart below, whose stopChannel would delete the stream-state
	// the Data API listener now writes.
	claimed := m.claimedChannels(ctx)
	m.releaseClaimedChannels(claimed)

	// Rebalance leadership leases before acquiring new ones.
	// Released video IDs will have their pollers stopped below.
	if m.leader != nil {
		if released, err := m.leader.Rebalance(ctx, len(sources)); err != nil {
			m.logger.Warn("Leadership rebalance failed", zap.Error(err))
		} else if len(released) > 0 {
			m.logger.Info("Rebalanced: released excess streams",
				zap.Int("released", len(released)),
				zap.Int("total_sources", len(sources)),
			)
			// Stop pollers for released video IDs so another pod can take over
			m.mu.Lock()
			for _, videoID := range released {
				if p, exists := m.pollers[videoID]; exists {
					m.logger.Info("Stopping poller (rebalanced away)",
						zap.String("video_id", videoID),
					)
					p.Stop()
					delete(m.pollers, videoID)
					delete(m.activeStreams, videoID)
				}
			}
			m.mu.Unlock()
		}
	}

	m.logger.Debug("Synced YouTube sources from source-manager",
		zap.Int("source_count", len(sources)),
	)

	// source-manager serves its registry in map order. Without a stable order the
	// "first source wins" rules below would flip between syncs, and a flipping
	// pin would restart the channel every 30s.
	slices.SortFunc(sources, func(a, b *sourcemanager.ActiveSource) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})

	// channelSourceInfo carries per-channel overlay IDs and stream selection config.
	// When multiple overlays share a channel, the earliest source's strategy is used
	// and the pin is the earliest non-empty stream_id.
	type channelSourceInfo struct {
		OverlayIDs    []string
		StreamSelect  string
		StreamMatch   string
		PinnedVideoID string
		// VerticalCompanion follows the earliest source, like the strategy.
		VerticalCompanion string
	}

	// Group sources by channel to handle multiple overlays for same channel
	channelOverlays := make(map[string]*channelSourceInfo)
	for _, source := range sources {
		if source.IsActive {
			info, exists := channelOverlays[source.ChannelID]
			if !exists {
				info = &channelSourceInfo{
					StreamSelect:      source.StreamSelect,
					StreamMatch:       source.StreamMatch,
					VerticalCompanion: source.VerticalCompanion,
				}
				channelOverlays[source.ChannelID] = info
			}
			if info.PinnedVideoID == "" {
				info.PinnedVideoID = source.StreamID
			}
			info.OverlayIDs = append(info.OverlayIDs, source.OverlayID)
		}
	}

	for channelID := range claimed {
		delete(channelOverlays, channelID)
	}

	// Filter by demand: only process channels with active overlay demand
	m.demandMu.RLock()
	demanded := m.demandedChannels
	m.demandMu.RUnlock()

	if demanded != nil {
		for channelID := range channelOverlays {
			if _, ok := demanded[channelID]; !ok {
				delete(channelOverlays, channelID)
			}
		}
		m.logger.Debug("Filtered sources by demand",
			zap.Int("demanded_channels", len(demanded)),
			zap.Int("active_channels", len(channelOverlays)))
	}

	// For each channel, ensure we have a poller or discovery in progress
	for channelID, info := range channelOverlays {
		opts := DiscoveryOpts{
			StreamSelect:      info.StreamSelect,
			StreamMatch:       info.StreamMatch,
			PinnedVideoID:     info.PinnedVideoID,
			VerticalCompanion: info.VerticalCompanion,
		}

		m.mu.Lock()
		// Check if we're already discovering or polling this channel
		_, isDiscovering := m.discovering[channelID]
		var polled []string
		for videoID, stream := range m.activeStreams {
			if stream.ChannelID == channelID {
				polled = append(polled, videoID)
			}
		}
		pinChanged := m.pins[channelID] != info.PinnedVideoID
		if pinChanged {
			m.pins[channelID] = info.PinnedVideoID
		}
		m.mu.Unlock()
		isPolling := len(polled) > 0
		pinPolled := info.PinnedVideoID != "" && slices.Contains(polled, info.PinnedVideoID)

		// Pinning the video already being polled needs no restart, and a restart
		// would race the async lease release of the poller it replaces.
		if pinChanged && !pinPolled && (isPolling || isDiscovering || m.hasDiscoveryGivenUp(channelID)) {
			m.logger.Info("Pinned video changed, restarting channel",
				zap.String("channel_id", channelID),
				zap.String("pinned_video_id", info.PinnedVideoID),
			)
			// Only a poller here makes the cached keys this replica's: a replica that
			// was discovering may be racing another replica's live poller for them.
			m.stopChannel(channelID, isPolling)
			isPolling, isDiscovering = false, false
		}

		if isPolling {
			if info.PinnedVideoID != "" && !pinPolled {
				m.probePin(ctx, channelID, info.OverlayIDs[0], opts)
			} else if info.PinnedVideoID == "" && len(polled) == 1 && wantsCompanion(opts) {
				m.probeCompanion(ctx, channelID, info.OverlayIDs[0], polled[0], opts)
			}
			// Heartbeat: keep ocs.is_active = true in the DB while we are actively polling.
			// This ensures (a) new overlay sources added while the poller is already running
			// get activated, and (b) the cleanup job doesn't mark sources stale after 24 h.
			go func(chID string, ids []string) {
				if err := m.smClient.ActivateSource(context.Background(), "youtube", chID); err != nil {
					m.logger.Warn("Failed to heartbeat-activate source",
						zap.String("channel_id", chID),
						zap.Error(err),
					)
				}
			}(channelID, info.OverlayIDs)
			continue
		}

		// Skip channels whose discovery gave up after maxDiscoveryDuration. They
		// stay parked until a refresh clears the marker; recording every overlay
		// of the channel lets a go-live on any of them resume it.
		if m.updateParkedOverlays(channelID, info.OverlayIDs) {
			continue
		}

		if !isDiscovering {
			// Before starting discovery, check if another pod already holds leadership
			// for a known video ID. If so, skip — we don't need to discover or publish
			// spurious "reconnecting" statuses when another replica is actively polling.
			anotherPodPolling := false
			if cachedVideoID, err := m.repository.GetChannelVideoMapping(ctx, channelID); err == nil && cachedVideoID != "" {
				leaderKey := "leader:youtube:" + cachedVideoID
				if val, err := m.redisClient.Get(ctx, leaderKey).Result(); err == nil && val != "" {
					anotherPodPolling = true
					m.logger.Debug("Another pod holds leadership for channel, skipping discovery",
						zap.String("channel_id", channelID),
						zap.String("video_id", cachedVideoID),
					)
				}
			}

			if !anotherPodPolling {
				m.logger.Info("Starting async discovery for new YouTube source",
					zap.String("channel_id", channelID),
					zap.Strings("overlay_ids", info.OverlayIDs),
					zap.String("stream_select", info.StreamSelect),
					zap.String("pinned_video_id", info.PinnedVideoID),
				)
				m.startAsyncDiscovery(channelID, info.OverlayIDs[0], opts)
			}
		}
	}
}

// claimedChannels returns the channels the Data API listener serves. A Redis
// error yields none: innertube keeps serving every channel rather than dropping
// chat it cannot prove someone else is reading.
func (m *Manager) claimedChannels(ctx context.Context) map[string]struct{} {
	if m.claims == nil {
		return nil
	}
	claimed, err := m.claims.ClaimedChannels(ctx)
	if err != nil {
		m.logger.Warn("Failed to read official-API claims, serving all channels", zap.Error(err))
		return nil
	}
	return claimed
}

// channelClaimed is the single-key form of claimedChannels for paths that start
// work on one channel; it fails open the same way.
func (m *Manager) channelClaimed(channelID string) bool {
	if m.claims == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	claimed, err := m.claims.IsClaimed(ctx, channelID)
	if err != nil {
		m.logger.Warn("Failed to read official-API claim, serving channel",
			zap.String("channel_id", channelID), zap.Error(err))
		return false
	}
	return claimed
}

// releaseClaimedChannels stops what this pod polls or discovers on claimed
// channels. Leases are released so the Data API listener can take the video;
// the cached keys are left alone because that listener owns them now.
func (m *Manager) releaseClaimedChannels(claimed map[string]struct{}) {
	if len(claimed) == 0 {
		return
	}
	m.mu.RLock()
	var running []string
	for _, stream := range m.activeStreams {
		if _, ok := claimed[stream.ChannelID]; ok && !slices.Contains(running, stream.ChannelID) {
			running = append(running, stream.ChannelID)
		}
	}
	for channelID := range m.discovering {
		if _, ok := claimed[channelID]; ok && !slices.Contains(running, channelID) {
			running = append(running, channelID)
		}
	}
	m.mu.RUnlock()

	for _, channelID := range running {
		m.logger.Info("Channel claimed by the official-API listener, stopping innertube",
			zap.String("channel_id", channelID))
		m.stopChannel(channelID, false)
	}
}

// pinProbeInterval bounds how often a pinned channel that fell back to another
// video re-checks its pin: one watch-page fetch per channel per minute.
const pinProbeInterval = 60 * time.Second

// probePin checks, off the sync path, whether the pin of a channel that is
// polling some other video has become pollable — the browse fell back while the
// pin was upcoming or rate-limited. If it has, the channel is restarted, and its
// discovery starts the pin first.
func (m *Manager) probePin(ctx context.Context, channelID, overlayID string, opts DiscoveryOpts) {
	pin := opts.PinnedVideoID
	m.mu.Lock()
	if last, ok := m.pinProbedAt[channelID]; ok && time.Since(last) < pinProbeInterval {
		m.mu.Unlock()
		return
	}
	m.pinProbedAt[channelID] = time.Now()
	m.mu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		if _, _, err := m.discovery.GetInitialContinuation(ctx, pin, channelID); err != nil {
			m.logger.Debug("Pinned video still not pollable",
				zap.String("channel_id", channelID),
				zap.String("video_id", pin),
				zap.Error(err),
			)
			return
		}

		// A sync may have moved the pin, or a restart may already poll it, while
		// the probe was in flight; either way there is nothing left to replace. A
		// claim taken meanwhile hands the channel to the Data API listener.
		m.mu.RLock()
		stale := m.pins[channelID] != pin
		if stream, ok := m.activeStreams[pin]; ok && stream.ChannelID == channelID {
			stale = true
		}
		m.mu.RUnlock()
		if stale || m.channelClaimed(channelID) {
			return
		}

		m.logger.Info("Pinned video is pollable, moving channel onto it",
			zap.String("channel_id", channelID),
			zap.String("video_id", pin),
		)
		m.stopChannel(channelID, true)
		m.startAsyncDiscovery(channelID, overlayID, opts)
	}()
}

// companionProbeInterval bounds how often a channel polling a single stream browses
// for a vertical companion that went live after it: one browse per channel per
// interval. Dual-format broadcasts usually start together and are found by the first
// discovery; this catches the one started a few minutes later.
const companionProbeInterval = 3 * time.Minute

// wantsCompanion reports whether a channel's config can merge a vertical companion:
// not when turned off, and not under a multi-stream strategy, which already polls
// every broadcast.
func wantsCompanion(opts DiscoveryOpts) bool {
	return opts.VerticalCompanion != innertube.CompanionOff && !innertube.IsMultiStreamStrategy(opts.StreamSelect)
}

// probeCompanion re-runs single-stream discovery, off the sync path, for a channel
// that polls exactly one stream. When the polled stream is the selected main stream, the
// companion is started; when it is the selected companion (the main stream started
// later or restarted), the main stream is started so it owns the stream-state.
func (m *Manager) probeCompanion(ctx context.Context, channelID, overlayID, polled string, opts DiscoveryOpts) {
	m.mu.Lock()
	if last, ok := m.companionProbedAt[channelID]; ok && time.Since(last) < companionProbeInterval {
		m.mu.Unlock()
		return
	}
	m.companionProbedAt[channelID] = time.Now()
	m.mu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		videoIDs, err := m.discovery.DiscoverLiveStreams(ctx, channelID, opts.StreamSelect, opts.StreamMatch, opts.VerticalCompanion)
		if err != nil {
			m.logger.Debug("Companion probe found no live streams",
				zap.String("channel_id", channelID),
				zap.Error(err),
			)
			return
		}
		// Act only when the polled stream is part of the selection. Otherwise the selection
		// moved to another broadcast (viewer counts shift between two landscape streams),
		// and starting it would merge two unrelated streams: keep today's behaviour.
		if !slices.Contains(videoIDs, polled) || len(videoIDs) < 2 || m.channelClaimed(channelID) {
			return
		}
		if videoIDs[0] == polled {
			for _, videoID := range videoIDs[1:] {
				m.startCompanionPoller(ctx, channelID, videoID, overlayID)
			}
			return
		}
		// The polled stream is the companion; its main stream is new or came back.
		if err := m.startPoller(ctx, channelID, videoIDs[0], overlayID); err != nil && !errors.Is(err, errLeadershipHeld) {
			m.logger.Warn("Companion probe failed to start main stream poller",
				zap.String("channel_id", channelID),
				zap.String("video_id", videoIDs[0]),
				zap.Error(err),
			)
		}
	}()
}

// demandStopDebounce is how long we wait after demand-loss before actually
// stopping a poller. Must exceed any realistic transient WebSocket disconnect
// (page refresh, network blip, browser tab backgrounded). Set to 5 minutes:
//   - WebSocket disconnect grace period is 60s, so a real reconnect re-establishes
//     demand within ~60s
//   - Browser tab backgrounding can suspend the tab for minutes on mobile
//   - The api-gateway replay buffer covers this same window so messages produced
//     by the still-running poller are replayed to the client on reconnect
const demandStopDebounce = 5 * time.Minute

// UpdateDemandedChannels receives the set of channel IDs that currently have overlay demand.
// nil means no demand filtering (backward compat). Empty map means zero demand.
// Channels that lose demand have their poller stopped after a 5-minute debounce;
// channels that gain demand trigger an immediate syncSources to start discovery.
func (m *Manager) UpdateDemandedChannels(demanded map[string]bool) {
	m.demandMu.Lock()
	prev := m.demandedChannels
	m.demandedChannels = demanded
	m.demandMu.Unlock()

	m.logger.Info("Demanded channels updated",
		zap.Int("demanded_count", len(demanded)))

	// A change in demand (overlay reconnect/refresh) is the "refresh" that
	// re-enables discovery for channels parked after maxDiscoveryDuration.
	m.clearGaveUpForDemandChanges(prev, demanded)

	// Cancel any pending stop timers for channels whose demand has been restored.
	// This is the key reconnect path: if a brief disconnect scheduled a stop and
	// the overlay reconnects within the debounce window, the timer is cancelled
	// and the poller keeps running uninterrupted.
	m.cancelStopTimersForRestoredDemand(demanded)

	// Detect newly-demanded channels (present in new set, absent in old set).
	// These need discovery immediately — don't wait for the next 30s periodic sync.
	hasNewChannels := false
	if demanded != nil {
		for ch := range demanded {
			if prev == nil || !prev[ch] {
				hasNewChannels = true
				break
			}
		}
	}
	if hasNewChannels {
		ctx := context.Background()
		go m.syncSources(ctx)
	}

	// Schedule deferred stops for channels that lost demand, cancel in-progress discovery.
	m.reconcileDemand()
}

// cancelStopTimersForRestoredDemand stops any pending stop timer for channels
// that are in the new demanded set. Called when a demand update arrives.
func (m *Manager) cancelStopTimersForRestoredDemand(demanded map[string]bool) {
	if demanded == nil {
		return
	}
	m.demandStopMu.Lock()
	defer m.demandStopMu.Unlock()
	for channelID := range demanded {
		if timer, exists := m.demandStopTimers[channelID]; exists {
			if timer.Stop() {
				m.logger.Info("Demand restored during debounce, cancelling pending poller stop",
					zap.String("channel_id", channelID))
			}
			delete(m.demandStopTimers, channelID)
		}
	}
}

// reconcileDemand schedules deferred poller stops for channels that lost demand,
// and cancels in-progress discovery for the same set. The 5-minute debounce lets
// brief WebSocket disconnects recover before the poller is killed.
func (m *Manager) reconcileDemand() {
	m.demandMu.RLock()
	demanded := m.demandedChannels
	m.demandMu.RUnlock()

	if demanded == nil {
		return // nil = no filtering (backward compat)
	}

	// Collect channels that lost demand.
	m.mu.RLock()
	var lostPolledChannels []string
	for _, stream := range m.activeStreams {
		if _, ok := demanded[stream.ChannelID]; !ok {
			lostPolledChannels = append(lostPolledChannels, stream.ChannelID)
		}
	}
	var lostDiscoveries []string
	for channelID := range m.discovering {
		if _, ok := demanded[channelID]; !ok {
			lostDiscoveries = append(lostDiscoveries, channelID)
		}
	}
	m.mu.RUnlock()

	// Schedule deferred stop for each polled channel that lost demand.
	// If the channel already has a pending timer, leave it — the first scheduled
	// stop time stands so a flapping overlay doesn't extend the polling window
	// indefinitely.
	for _, channelID := range lostPolledChannels {
		m.scheduleDeferredStop(channelID)
	}

	// Cancel discovery immediately — it hasn't published yet so there's no
	// message continuity to preserve, and we save YouTube watch-page calls.
	if len(lostDiscoveries) > 0 {
		m.mu.Lock()
		for _, channelID := range lostDiscoveries {
			if state, exists := m.discovering[channelID]; exists {
				m.demandMu.RLock()
				_, stillDemanded := m.demandedChannels[channelID]
				m.demandMu.RUnlock()
				if !stillDemanded {
					state.CancelFunc()
					delete(m.discovering, channelID)
					m.logger.Info("Demand lost, cancelling discovery",
						zap.String("channel_id", channelID))
				}
			}
		}
		m.mu.Unlock()
	}
}

// scheduleDeferredStop registers a 5-minute timer that will stop the poller for
// channelID unless demand is restored before the timer fires. Idempotent — a
// second call while a timer is already pending does nothing.
func (m *Manager) scheduleDeferredStop(channelID string) {
	m.demandStopMu.Lock()
	if _, exists := m.demandStopTimers[channelID]; exists {
		// Already scheduled — keep the original deadline.
		m.demandStopMu.Unlock()
		return
	}
	timer := time.AfterFunc(demandStopDebounce, func() {
		m.executeDeferredStop(channelID)
	})
	m.demandStopTimers[channelID] = timer
	m.demandStopMu.Unlock()

	m.logger.Info("Demand lost, scheduling deferred poller stop",
		zap.String("channel_id", channelID),
		zap.Duration("debounce", demandStopDebounce))
}

// executeDeferredStop fires when the 5-minute debounce elapses. It re-checks
// demand under lock, and only stops the poller if demand is still absent.
func (m *Manager) executeDeferredStop(channelID string) {
	m.demandStopMu.Lock()
	delete(m.demandStopTimers, channelID)
	m.demandStopMu.Unlock()

	m.demandMu.RLock()
	demanded := m.demandedChannels
	m.demandMu.RUnlock()

	if demanded == nil {
		return
	}
	if _, ok := demanded[channelID]; ok {
		m.logger.Info("Demand restored before debounce fired, keeping poller",
			zap.String("channel_id", channelID))
		return
	}

	// Demand still absent — stop the poller.
	m.mu.Lock()
	defer m.mu.Unlock()

	for videoID, stream := range m.activeStreams {
		if stream.ChannelID != channelID {
			continue
		}
		if p, exists := m.pollers[videoID]; exists {
			p.Stop()
			delete(m.pollers, videoID)
			m.logger.Info("Demand lost, stopping poller after debounce",
				zap.String("channel_id", channelID),
				zap.String("video_id", videoID))
		}
		delete(m.activeStreams, videoID)

		if m.leader != nil {
			m.leader.Release(videoID)
		}
		if m.batchDetector != nil {
			if err := m.batchDetector.Cleanup(channelID); err != nil {
				m.logger.Warn("Failed to cleanup batch detector",
					zap.String("channel_id", channelID),
					zap.Error(err))
			}
		}
		if m.deletionBuffer != nil {
			m.deletionBuffer.Cleanup(channelID)
		}

		ctx := context.Background()
		if err := m.repository.DeleteChannelVideoMapping(ctx, channelID); err != nil {
			m.logger.Warn("Failed to clear channel video mapping",
				zap.String("channel_id", channelID),
				zap.Error(err))
		}
		m.statusPublisher.Publish(ctx, status.Message{
			Platform:  "youtube",
			ChannelID: channelID,
			Status:    "offline",
		})

		if m.smClient != nil {
			chID := channelID
			go func() {
				if err := m.smClient.DeactivateSource(context.Background(), "youtube", chID); err != nil {
					m.logger.Warn("Failed to deactivate source after demand loss",
						zap.String("channel_id", chID),
						zap.Error(err))
				}
			}()
		}
		break
	}
}

// Shutdown gracefully shuts down the manager
// Stops all pollers, cancels discovery goroutines, releases leadership
func (m *Manager) Shutdown(ctx context.Context) error {
	m.logger.Info("Shutting down stream manager")

	// Signal stop
	close(m.stopChan)

	// Cancel pending deferred-stop timers so they don't fire after shutdown
	m.demandStopMu.Lock()
	for channelID, timer := range m.demandStopTimers {
		timer.Stop()
		delete(m.demandStopTimers, channelID)
	}
	m.demandStopMu.Unlock()

	// Cancel all discovery goroutines
	m.mu.Lock()
	for _, state := range m.discovering {
		state.CancelFunc()
	}
	m.mu.Unlock()

	// Stop all pollers and collect channel IDs to deactivate
	var channelsToDeactivate []string
	m.mu.Lock()
	for videoID, p := range m.pollers {
		m.logger.Info("Stopping poller",
			zap.String("video_id", videoID),
		)
		p.Stop()

		// Release leadership
		if m.leader != nil {
			m.leader.Release(videoID)
		}
	}
	for _, stream := range m.activeStreams {
		channelsToDeactivate = append(channelsToDeactivate, stream.ChannelID)
	}
	m.pollers = make(map[string]*poller.Poller)
	m.activeStreams = make(map[string]*Stream)
	m.mu.Unlock()

	// Stop the subscriber loops after releasing the maps (their own stops wait
	// for in-flight polls, which must not run under m.mu).
	m.subscriberRunner.StopAll()

	// Mark all active sources inactive so admin panel reflects actual state after restart.
	if m.smClient != nil {
		for _, channelID := range channelsToDeactivate {
			if err := m.smClient.DeactivateSource(ctx, "youtube", channelID); err != nil {
				m.logger.Warn("Failed to deactivate source during shutdown",
					zap.String("channel_id", channelID),
					zap.Error(err),
				)
			}
		}
	}

	// Wait for goroutines with timeout
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		m.logger.Info("Stream manager shutdown complete")
		return nil
	case <-time.After(25 * time.Second):
		m.logger.Warn("Stream manager shutdown timeout exceeded")
		return fmt.Errorf("shutdown timeout")
	}
}
