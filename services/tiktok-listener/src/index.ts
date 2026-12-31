/**
 * This file is part of All-Chat.
 * Copyright (C) 2026 caesarakalaeii
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU Affero General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
 * GNU Affero General Public License for more details.
 *
 * You should have received a copy of the GNU Affero General Public License
 * along with this program. If not, see <https://www.gnu.org/licenses/>.
 */

/**
 * TikTok Listener Service
 *
 * Connects to TikTok LIVE streams using the unofficial TikTok-Live-Connector library
 * and publishes chat messages to Redis Streams for processing.
 *
 * IMPORTANT: This service uses an UNOFFICIAL library based on reverse engineering.
 * When TikTok releases an official Live Chat API, this should be replaced.
 *
 * Features:
 * - Monitors multiple TikTok live streams simultaneously
 * - Publishes raw messages to Redis Streams (chat:raw)
 * - Dynamic stream management (add/remove channels)
 * - Health check HTTP endpoint
 * - Graceful shutdown
 */

// IMPORTANT: Tracing must be initialized before any other imports for auto-instrumentation to work
import { initTracing, shutdownTracing } from './tracing.js';
initTracing();

import {
  IsLiveRouteConfig,
  RoomIdRouteConfig,
  RouteConfig,
  SignConfig,
  TikTokLiveConnection,
  WebcastEvent,
  userAgentToDevicePreset
} from 'tiktok-live-connector';
import { createClient, RedisClientType } from 'redis';
import { request } from 'undici';
import { createChromeTlsProxyAgent, type WsEgressAgent } from './ws/chrome-tls.js';
import { Pool } from 'pg';
import { randomUUID } from 'crypto';
import http from 'http';
import { EventEmitter } from 'events';

// Import new live detection modules
import { TikTokStatusChecker } from './livestream/status-checker.js';
import { BackoffManager } from './livestream/backoff-manager.js';
import { LiveStreamPoller } from './livestream/poller.js';
import { createUsRelay } from './livestream/us-relay.js';
import { PrometheusMetrics } from './metrics/prometheus.js';
import { HeartbeatMonitor } from './reliability/heartbeat-monitor.js';
import { MessageDeduplicator } from './deduplication/message-deduplicator.js';
import {
  budgetRefusalRetryAfterMs,
  connectDisposition,
  isBudgetRefusalError,
  isWsFlapError,
  nextFlapRetryDelayMs,
  NoLaneCache,
  silentFailureParkMs,
  WS_FLAP_MAX_FAST_RETRIES,
  WS_FLAP_RETRY_DELAY_MS
} from './reliability/connection-decisions.js';
import { CanaryConsumer } from './canary/canary-consumer.js';
import { FallbackConsumer } from './canary/fallback-consumer.js';
import { PremiumChecker } from './fallback/premium.js';
import { warmTargetTab } from './sign/warm-target-tab.js';

// Import coordination modules (leadership-based)
import { SourceManagerClient } from './coordination/client.js';
import { LeadershipCoordinator } from './coordination/leadership.js';
import { FleetRegistry, planHandoff, type FleetPeer } from './coordination/egress-handoff.js';

// Import demand subscriber (Phase 5)
import { DemandSubscriber, DemandSource } from './demand/subscriber.js';

// Euler Stream retirement (issue #698)
import { loadSignConfiguration } from './sign/config.js';
import { installSignConfiguration } from './sign/installer.js';
import { EulerSigner } from './sign/euler.js';
import { fetchWebshareCredentials } from './sign/webshare.js';
import { fallbackPromotionAvailable, pickSignClients } from './sign/sign-clients.js';
import { RedisConnectBudgetStore } from './sign/connect-budget-store.js';
import type { PureNodeSigner } from './sign/pure-node.js';
import type { SelfSigner } from './sign/self.js';
import { pickAvatarUrl, tiktokAvatarUrl } from './avatar.js';
// Namespace import so the tag-writing spread in handleChatMessage is the
// only place the wire tag name appears in this file.
import * as emotes from './emotes.js';
import type { TikTokChatEmoteView } from './emotes.js';
import {
  hasTikTokChestPayload,
  isTikTokCoinChest,
  isTikTokEnvelopeDrop,
  type TikTokEnvelopeData
} from './events/envelope.js';
import { isTikTokSuperFanBox, type TikTokSuperFanBoxFrame } from './events/superfan.js';
import {
  buildQuestionEvent,
  buildSubscriptionEvent,
  buildSuperFanBoxEvent,
  buildSuperFanJoinEvent,
  timestampFromCreateTime
} from './events/publish-builders.js';

// Environment variables
const LOG_LEVEL = process.env.LOG_LEVEL || 'info';
const LOG_FORMAT = process.env.LOG_FORMAT || 'json'; // 'json' or 'simple'
const REDIS_HOST = process.env.REDIS_HOST || 'localhost';
const REDIS_PORT = parseInt(process.env.REDIS_PORT || '6379');
// Cap for Redis (re)connect backoff. node-redis retries up to this delay so a
// transient outage (e.g. the redis pod restarting during a node reboot) is
// ridden out instead of crashing the pod into CrashLoopBackOff.
const REDIS_RECONNECT_MAX_DELAY_MS = 5000;
// How long the main Redis client may stay not-ready before /health/live fails
// and the kubelet restarts the pod. node-redis can stop reconnecting after a
// DNS failure (EAI_AGAIN during a kured node drain, 2026-11-04) and then holds
// every xAdd in its offline queue forever; readiness alone cannot fix that
// for a listener. Long enough to ride out a Redis failover.
const REDIS_UNREADY_LIVENESS_MS = 120_000;
const DATABASE_HOST = process.env.DATABASE_HOST || 'localhost';
const DATABASE_PORT = parseInt(process.env.DATABASE_PORT || '5432');
const DATABASE_USER = process.env.DATABASE_USER || 'allchat';
const DATABASE_PASSWORD = process.env.DATABASE_PASSWORD || '';
if (!DATABASE_PASSWORD) {
  console.error('DATABASE_PASSWORD must be set');
  process.exit(1);
}
const DATABASE_NAME = process.env.DATABASE_NAME || 'allchat';
const HTTP_PORT = parseInt(process.env.PORT || '8089');
// 25s, below source-manager's 30s PeerTTL (election/leader.go): each poll both
// re-registers this pod as a peer and drives rebalancing, so the poll interval
// must stay under the TTL or this pod's registration expires between polls and
// the observed peer count never stabilizes (the ADR-0007 gate then never opens).
// The Go listeners run the same loop at 30s (their syncInterval), which only
// works because their PeerTTL window has a full interval of slack; 25s gives the
// same margin without going full-second-fast.
const DEMAND_SAFETY_INTERVAL_MS = parseInt(process.env.DEMAND_SAFETY_INTERVAL_MS || '25000'); // 25 seconds
// How long a pod refuses to re-claim a lease it shed in rebalancing. Two
// demand cycles: the hold starts after the release, inside a poll, so a hold
// of exactly one interval has expired by the time this pod's next poll
// reaches its claim loop, and the releasing pod re-took the lease ~26s later
// whenever the other pod had not claimed it yet.
const REBALANCE_HOLD_MS = 2 * DEMAND_SAFETY_INTERVAL_MS;

// While this pod's egress is blocked and it has handed its offline rooms
// away, nothing exercises the live-status routes any more; one check this
// often notices that TikTok answers again.
const EGRESS_PROBE_INTERVAL_MS = 5 * 60_000;

// Coordinator configuration (Phase 6)
const COORDINATOR_URL = process.env.COORDINATOR_URL || 'http://source-manager:8088';
const SERVICE_JWT_SECRET = process.env.SERVICE_JWT_SECRET || '';
const POD_NAME = process.env.HOSTNAME || 'tiktok-listener-unknown';

// New TikTok live detection configuration
const TIKTOK_STATUS_CHECK_CACHE_TTL_MS = parseInt(process.env.TIKTOK_STATUS_CHECK_CACHE_TTL_MS || '10000');
const TIKTOK_POLLER_INTERVAL_MS = parseInt(process.env.TIKTOK_POLLER_INTERVAL_MS || '30000');
// services/tiktok-relay on Cloud Run (US). Unset disables the US fallback.
const TIKTOK_US_RELAY_URL = (process.env.TIKTOK_US_RELAY_URL || '').trim();
const TIKTOK_US_RELAY_TOKEN = (process.env.TIKTOK_US_RELAY_TOKEN || '').trim();
const TIKTOK_BASE_OFFLINE_BACKOFF_MS = parseInt(process.env.TIKTOK_BASE_OFFLINE_BACKOFF_MS || '60000');
const TIKTOK_MAX_OFFLINE_BACKOFF_MS = parseInt(process.env.TIKTOK_MAX_OFFLINE_BACKOFF_MS || '600000');
const TIKTOK_ERROR_BACKOFF_MS = parseInt(process.env.TIKTOK_ERROR_BACKOFF_MS || '2000');
const TIKTOK_MAX_ERROR_BACKOFF_MS = parseInt(process.env.TIKTOK_MAX_ERROR_BACKOFF_MS || '300000');
const TIKTOK_HEARTBEAT_INTERVAL_MS = parseInt(process.env.TIKTOK_HEARTBEAT_INTERVAL_MS || '30000');
const TIKTOK_HEARTBEAT_TIMEOUT_MS = parseInt(process.env.TIKTOK_HEARTBEAT_TIMEOUT_MS || '90000');

// Hard ceiling on concurrent WebSocket connections this pod will open. The Euler
// free tier proxies every connection through ws-fallback.eulerstream.com and caps
// concurrent cloud WebSockets (~25); above that the proxy still accepts the
// handshake but silently withholds live push, which looks exactly like a healthy
// connection to the library (ADR-0052; 2026-09-14 incident). Staying under it
// converts that failure mode into a visible skip here. Raise alongside a paid
// Euler plan, and remove when self-signing retires Euler entirely.
const TIKTOK_MAX_STREAMS_PER_POD = parseInt(process.env.TIKTOK_MAX_STREAMS_PER_POD || '20');

// Hard cap on internal admin HTTP request bodies (/api/retry, /api/reset-backoff).
// These accept small JSON payloads; capping prevents an oversized POST from spiking
// process memory and risking an OOMKill.
const MAX_REQUEST_BODY_BYTES = parseInt(process.env.MAX_REQUEST_BODY_BYTES || '65536'); // 64 KB

// Message deduplication configuration
const TIKTOK_DEDUP_TTL_MS = parseInt(process.env.TIKTOK_DEDUP_TTL_MS || '300000'); // 5 minutes
const TIKTOK_DEDUP_CLEANUP_INTERVAL_MS = parseInt(process.env.TIKTOK_DEDUP_CLEANUP_INTERVAL_MS || '60000'); // 1 minute
const TIKTOK_DEDUP_MAX_CACHE_SIZE = parseInt(process.env.TIKTOK_DEDUP_MAX_CACHE_SIZE || '10000');

// Euler Stream retirement configuration (issue #698). Read once at module load so every
// connection site agrees on it.
const SIGN_CONFIG = loadSignConfiguration();

// Bearer token for the tiktok-signer service, when it runs with auth enabled.
const TIKTOK_SIGNER_AUTH_TOKEN = (process.env.TIKTOK_SIGNER_AUTH_TOKEN || '').trim();

// Premium fallback (2026-09-16 transport plan, phase 3): when a room's
// primary WS attempt exhausts flap retries and the room's streamer is
// premium, delivery switches to the signer's viewer-tab relay. Off by
// default; requires self-signing (the relay endpoint lives on the signer).
const TIKTOK_FALLBACK_ENABLED =
  (process.env.TIKTOK_PREMIUM_FALLBACK || 'off').trim().toLowerCase() === 'on';
// Ceiling for one fallback stint. The fallback is a bridge: past this the
// room returns to the poller and retries the primary WS with a fresh flap
// budget, so no room can silently live on the relay tier forever.
const TIKTOK_FALLBACK_MAX_DURATION_MS = parseInt(
  process.env.TIKTOK_FALLBACK_MAX_DURATION_MS || '21600000', // 6 hours
  10
);

// WS flap fast-retry budget (2026-09-16 transport plan, phase 1). Lab
// measured 3x1s clearing by attempt 3; prod 2026-09-17 saw walls clearing on
// attempt 4-8, so the budget is env-tunable to keep that inside the fast
// path without a redeploy. Defaults live in connection-decisions.ts.
const TIKTOK_FLAP_MAX_FAST_RETRIES = parseInt(
  process.env.TIKTOK_FLAP_MAX_FAST_RETRIES || String(WS_FLAP_MAX_FAST_RETRIES),
  10
);
const TIKTOK_FLAP_RETRY_DELAY_MS = parseInt(
  process.env.TIKTOK_FLAP_RETRY_DELAY_MS || String(WS_FLAP_RETRY_DELAY_MS),
  10
);

// Canary rooms (2026-09-16 transport plan, phase 2): rooms whose primary WS
// connection is mirrored against the signer's viewer-tab relay. The
// consumer compares per-method decoded frames; divergence is logged and
// counted but never affects the primary connection.
const TIKTOK_CANARY_ROOMS = new Set(
  (process.env.TIKTOK_CANARY_ROOMS || '')
    .split(',')
    .map((r) => r.trim().toLowerCase())
    .filter(Boolean)
);

// Per-request timeout for calls to the tiktok-signer service. Page-viewer mode
// may need to try several proxy lanes inside one request: navigation (~10-30s)
// plus im/fetch capture bootstrap, times 2-3 lanes. Default in SelfSigner
// covers this; the env knob exists for tuning without a redeploy.
const TIKTOK_SIGNER_TIMEOUT_MS = parseInt(process.env.TIKTOK_SIGNER_TIMEOUT_MS || '180000', 10);

// Webshare API token for fetching the current residential-proxy credentials.
// The signed session TikTok issues is bound to the residential egress IP the
// signer's viewer captured it through, so the WebSocket handshake must
// egress via the same proxy. Reading credentials from the API (not a secret)
// keeps a redeploy out of webshare's dashboard-side rotations.
const SIGNER_WEBSHARE_TOKEN = (process.env.SIGNER_WEBSHARE_TOKEN || '').trim();



/**
 * Tag the connection's internal web client with the streamer handle. The
 * connector's sign route bag passes the web client (not the connection), so
 * this is the channel the route handler reads the handle from: viewer-mode
 * signers navigate to the room's live page by handle, not by room ID.
 * Per-connection state, safe under concurrent connects.
 */
function setConnectionUniqueId(connection: unknown, username: string): void {
  if (
    typeof connection === 'object' &&
    connection !== null &&
    '_webClient' in connection &&
    typeof connection._webClient === 'object' &&
    connection._webClient !== null
  ) {
    const webClient: { uniqueId?: string } = connection._webClient;
    webClient.uniqueId = username;
  }
}

type ClientPresets = {
  device: {
    user_agent: string;
    browser_name: string;
    browser_version: string;
    browser_platform: string;
    os: string;
  };
  screen: { screen_width: number; screen_height: number };
  location: { lang: string; lang_country: string; country: string; tz_name: string };
};

// Import logger interface
import { Logger } from './types/logger.js';
import { validateTikTokUsername } from './types/validation.js';

// Simple, reliable logger using console (Winston was causing issues)
// Outputs JSON format for log aggregation
const createLogger = (): Logger => {
  const _log = (level: string, message: string, meta?: any) => {
    const logEntry = {
      timestamp: new Date().toISOString(),
      level,
      service: 'tiktok-listener',
      version: process.env.APP_VERSION || 'dev',
      message,
      ...(meta || {})
    };

    const output = JSON.stringify(logEntry);
    if (level === 'error') {
      console.error(output);
    } else {
      console.log(output);
    }
  };

  const logLevel = LOG_LEVEL.toLowerCase();

  return {
    error: (message: string, meta?: any) => _log('error', message, meta),
    warn: (message: string, meta?: any) => _log('warn', message, meta),
    info: (message: string, meta?: any) => {
      if (logLevel === 'info' || logLevel === 'debug') {
        _log('info', message, meta);
      }
    },
    debug: (message: string, meta?: any) => {
      if (logLevel === 'debug') {
        _log('debug', message, meta);
      }
    }
  };
};

const logger = createLogger();

// Raw message format (matches YouTube/Twitch format)
interface RawChatMessage {
  message_id: string;
  platform: string;
  channel_id: string;
  stream_id?: string;
  user_id: string;
  username: string;
  text: string;
  timestamp: string; // ISO 8601
  tags: Record<string, string>;
  event_type?: string; // "gift", "follow", "like_aggregate", "share", "treasure_chest", etc.
  event_data?: Record<string, unknown>; // Event-specific payload
}

// Minimal typed views of the tiktok-live-connector v2.4+ event payloads.
//
// The library sources these message types from `tiktok-live-proto/v3` (a
// transitive dependency we intentionally do not import directly). We only
// declare the subset of fields this service consumes. Field names below reflect
// the current TikTok wire protocol; several were renamed relative to the older
// pre-v3 proto (noted inline) — that rename is why chat text silently vanished
// on the pinned 2.1.0 build.
interface TikTokImageModel {
  urlList?: string[];
}

interface TikTokUser {
  id?: string; // numeric user id (was `userId`)
  nickname?: string; // display name
  displayId?: string; // @handle (was `uniqueId`)
  // Profile picture image models, smallest → largest (was `profilePictureUrl`).
  // TikTok populates these inconsistently per message, so avatar selection
  // falls through thumb → medium → large; see tiktokAvatarUrl in ./avatar.
  avatarThumb?: TikTokImageModel;
  avatarMedium?: TikTokImageModel;
  avatarLarge?: TikTokImageModel;
}

// Per-message relationship flags relative to the broadcasting anchor.
interface TikTokUserIdentity {
  isFollowerOfAnchor?: boolean;
  isSubscriberOfAnchor?: boolean;
  isModeratorOfAnchor?: boolean;
}

// Localized display string attached to a message. `key` is a stable template id
// (e.g. `pm_mt_ttlive_superfanbox_join`) — the connector itself probes it to tell
// the envelope products apart; see isTikTokCoinChest.
interface TikTokDisplayText {
  key?: string;
}

interface TikTokCommon {
  msgId?: string;
  createTime?: string;
  displayText?: TikTokDisplayText;
}

interface TikTokChatData {
  common?: TikTokCommon;
  user?: TikTokUser;
  userIdentity?: TikTokUserIdentity;
  content?: string; // message text (was `comment`)
  emotes?: TikTokChatEmoteView[]; // native emotes embedded as "[token]" in content
}

interface TikTokGift {
  id?: string;
  name?: string;
  type?: number; // gift type: 1 = streakable (combo), other = non-streakable (was top-level `giftType`)
  diamondCount?: number;
}

interface TikTokGiftData {
  common?: TikTokCommon;
  user?: TikTokUser;
  giftId?: string; // now top-level (was `gift.giftId`)
  repeatCount?: number;
  repeatEnd?: number; // 1 once a streakable gift's combo has finished; intermediate frames are 0
  gift?: TikTokGift;
}

interface TikTokLikeData {
  common?: TikTokCommon;
  user?: TikTokUser;
  count?: number; // like count (was `likeCount`)
}

interface TikTokSocialData {
  common?: TikTokCommon;
  user?: TikTokUser;
}

// WebcastSubNotifyMessage. subMonth is an int64 serialized as string.
interface TikTokSubNotifyData {
  common?: TikTokCommon;
  user?: TikTokUser;
  subMonth?: string;
  // Gifted-by-platform marker: set (together with giftSource=PLATFORM, 1)
  // when TikTok community-gifted the sub rather than the user buying it.
  isSend?: boolean;
  giftSource?: number;
}

// WebcastBarrageMessage as the connector emits it for superFanJoin.
interface TikTokBarrageData {
  common?: TikTokCommon;
  user?: TikTokUser;
}

// WebcastQuestionNewMessage: the question block inlines the asker.
interface TikTokQuestionData {
  common?: TikTokCommon;
  data?: {
    questionId?: string;
    content?: string;
    createTime?: string; // Unix ms string; the question block stamps its own time
    user?: TikTokUser;
  };
}

// WebcastEmoteChatMessage: subscriber emote-only bubbles. There is no text;
// each entry is one emote the viewer sent.
interface TikTokEmoteChatData {
  common?: TikTokCommon;
  user?: TikTokUser;
  userIdentity?: TikTokUserIdentity;
  emoteList?: Array<{
    emoteId?: string;
    image?: TikTokImageModel;
  }>;
}

// Reads the TikTok @handle, falling back to the numeric id then a placeholder.
function tiktokUserHandle(user: TikTokUser | undefined): string {
  return user?.displayId || user?.id || 'unknown';
}

// Like aggregation window for tracking likes over 30-second periods
interface LikeAggregation {
  aggregation_id: string;
  username: string; // Channel username
  overlay_id: string;
  user_id: string;
  user_nickname: string;
  like_count: number;
  window_start: Date;
  last_published: Date;
}

// Active stream tracking
interface ActiveStream {
  username: string;
  overlay_id: string;
  connection: TikTokLiveConnection;
  is_connected: boolean;
}

export class TikTokListenerService {
  private redis: RedisClientType;
  private db: Pool;
  private activeStreams: Map<string, ActiveStream> = new Map();
  private isShuttingDown = false;
  private httpServer?: http.Server;

  // New live detection modules
  private statusChecker: TikTokStatusChecker;
  private backoffManager: BackoffManager;
  private livePoller: LiveStreamPoller;

  // Prometheus metrics
  private metrics: PrometheusMetrics;

  // Heartbeat monitoring
  private heartbeatMonitor: HeartbeatMonitor;

  // Message deduplication
  private messageDeduplicator: MessageDeduplicator;

  // Like aggregation tracking
  private likeAggregations: Map<string, LikeAggregation> = new Map();
  private likeAggregationTimer?: NodeJS.Timeout;
  private readonly LIKE_AGGREGATION_WINDOW_MS = 30000; // 30 seconds
  private readonly LIKE_PUBLISH_INTERVAL_MS = 5000; // Publish updates every 5 seconds

  // Connection state tracking to prevent concurrent connections
  private connectingStreams: Set<string> = new Set();

  // Handles already reported invalid. The demand snapshot re-offers a stored display
  // name every update (~10s), so an unconditional warn repeated forever (705 lines from
  // one pod in 6h on 2026-12-15); one warn per handle per process is enough.
  private reportedInvalidUsernames: Set<string> = new Set();

  // Latest demanded usernames from the most recent DemandUpdate (the authoritative
  // snapshot). connectToStream() re-checks this after its async live-status pre-check
  // so a stream that loses demand mid-connection bails out instead of becoming an
  // orphan (a live WebSocket + leadership lease with no downstream consumer).
  private demandedUsernames: Set<string> = new Set();

  // Streams this pod just shed in ADR-0007 rebalancing, with the timestamp of
  // the release. handleDemandUpdate refuses to re-claim these for
  // REBALANCE_HOLD_MS so a pod does not take back what it just released —
  // whichever path the demand snapshot arrives on (25s poll or Redis Pub/Sub).
  // The Go listeners need no such map because they claim from a single sync
  // loop; this service claims from two, and an overlay connect/disconnect can
  // republish the demand snapshot seconds after a release.
  private rebalanceHolds: Map<string, number> = new Map();

  // Leadership coordination
  private sourceManagerClient?: SourceManagerClient;
  private leadershipCoordinator?: LeadershipCoordinator;

  // Egress hand-off (coordination/egress-handoff.ts): this pod's view of the
  // fleet, and whether the last plan lets it claim rooms nobody holds.
  private fleetRegistry?: FleetRegistry;
  private handoffClaimNew = true;
  private lastEgressProbeAt = 0;

  // Signer identity (user agent + fingerprint the signer's signatures are bound
  // to), fetched once from the signer service when self signing is configured.
  // Connections pin their device presets to it so the /im/fetch/ identity, the
  // signature and the WebSocket handshake all describe the same browser.
  private signerPresets?: ClientPresets;

  // The self signer, kept as a field so a connection can pre-sign to learn
  // which proxy lane the capture rode and pin its WebSocket egress to the
  // same lane. Undefined when self signing is not configured.
  private selfSigner?: SelfSigner;

  // The pure-node session signer: set only in pure-node mode, where
  // the pre-sign reads the leased session's proxyHost instead of driving a
  // page capture. Exactly one of selfSigner/pureNodeSigner is ever set.
  private pureNodeSigner?: PureNodeSigner;


  // Pre-sign no-lane negative cache (see NoLaneCache): pool-wide, not per-room.
  private readonly noLaneCache = new NoLaneCache();
  // Canary consumers per room (phase 2): only rooms in TIKTOK_CANARY_ROOMS
  // get one; divergence is logged + counted, never load-bearing.
  private canaryConsumers: Map<string, CanaryConsumer> = new Map();
  // Premium fallback stints (phase 3): rooms whose delivery switched from
  // the primary WS to the signer relay after flap exhaustion. Keyed by
  // username; presence means the relay is the delivered stream right now.
  private fallbackConsumers: Map<string, FallbackConsumer> = new Map();
  private premiumChecker: PremiumChecker;

  // Current webshare proxy credentials for WS pinning, refreshed hourly.
  // Undefined until the first successful fetch; WS pinning stays off until
  // then (connections proceed unpinned).
  private proxyCredentials?: { username: string; password: string };
  private proxyCredentialsRefresh?: NodeJS.Timeout;

  // When the main Redis client was first seen not-ready by the liveness probe;
  // null while it is ready.
  private redisUnreadySince: number | null = null;

  // Demand subscriber (Phase 5)
  private demandSubscriber: DemandSubscriber | null = null;
  private demandSafetyInterval: NodeJS.Timeout | null = null;
  private livePollerRunning: boolean = false;

  constructor() {
    // Initialize Redis client.
    // reconnectStrategy makes node-redis keep retrying (with capped backoff)
    // instead of giving up, so a transient Redis outage — e.g. the
    // single-replica redis pod going down during a node reboot — is ridden out
    // rather than crashing the pod.
    this.redis = createClient({
      socket: {
        host: REDIS_HOST,
        port: REDIS_PORT,
        reconnectStrategy: (retries: number): number =>
          Math.min((retries + 1) * 500, REDIS_RECONNECT_MAX_DELAY_MS)
      }
    });

    // node-redis emits socket errors as 'error' events; an EventEmitter with no
    // 'error' listener throws, which would crash the whole process on any Redis
    // blip (this was the cause of the overnight TargetDown crashloop). Logging
    // it here lets the reconnectStrategy reconnect instead.
    this.redis.on('error', (err: Error) => {
      logger.error('Redis client error', { error: err.message });
    });

    // Initialize PostgreSQL pool
    this.db = new Pool({
      host: DATABASE_HOST,
      port: DATABASE_PORT,
      user: DATABASE_USER,
      password: DATABASE_PASSWORD,
      database: DATABASE_NAME,
      max: 10
    });

    // Initialize live detection modules
    this.statusChecker = new TikTokStatusChecker(
      logger,
      TIKTOK_STATUS_CHECK_CACHE_TTL_MS,
      createUsRelay(TIKTOK_US_RELAY_URL, TIKTOK_US_RELAY_TOKEN)
    );
    this.backoffManager = new BackoffManager(logger, {
      baseOfflineBackoffMs: TIKTOK_BASE_OFFLINE_BACKOFF_MS,
      maxOfflineBackoffMs: TIKTOK_MAX_OFFLINE_BACKOFF_MS,
      errorBackoffMs: TIKTOK_ERROR_BACKOFF_MS,
      maxErrorBackoffMs: TIKTOK_MAX_ERROR_BACKOFF_MS
    });
    this.livePoller = new LiveStreamPoller(
      this.statusChecker,
      this.backoffManager,
      logger,
      { pollIntervalMs: TIKTOK_POLLER_INTERVAL_MS }
    );

    // Set up callback for when poller detects a live stream. The lease check is
    // not redundant with handleDemandUpdate's: a poller target survives demand
    // snapshots this pod does not own (they are claimed by other pods), and
    // this callback fires from the poller's own 30s cycle — connecting without
    // holding the lease would open a second live connection to a room another
    // pod is already serving, against the same Euler concurrent cap.
    this.livePoller.setOnLiveCallback(async (username: string, overlayId: string) => {
      if (this.leadershipCoordinator && !this.leadershipCoordinator.hasLeadership(username)) {
        logger.debug('Skipping poller live callback (no leadership lease)', { username, overlay_id: overlayId });
        this.livePoller.removeTarget(username);
        return;
      }
      await this.connectToStream(username, overlayId);
    });

    // Initialize Prometheus metrics
    this.premiumChecker = new PremiumChecker({ db: this.db, logger });
    this.metrics = new PrometheusMetrics(logger);

    // Apply the Euler Stream retirement configuration to the connector's global route registry
    // (issue #698). Must happen before any TikTokLiveConnection is constructed, because the
    // connector reads these module-level singletons at connect time and caches its Euler client.
    // Mode-gated signer construction: euler/shadow
    // keep SelfSigner whenever a signer URL is configured (k8s default
    // relies on it for lane pinning and relay promotion); pure-node gets
    // the PureNodeSigner and no SelfSigner.
    const signClients = pickSignClients(SIGN_CONFIG.signerMode, {
      signerBaseUrl: SIGN_CONFIG.signerBaseUrl,
      authToken: TIKTOK_SIGNER_AUTH_TOKEN || undefined,
      selfTimeoutMs: TIKTOK_SIGNER_TIMEOUT_MS,
      maxWsConnectsPerHour: SIGN_CONFIG.maxWsConnectsPerHour,
      wsConnectBurst: SIGN_CONFIG.wsConnectBurst,
      budgetStore:
        SIGN_CONFIG.connectBudgetScope === 'fleet' ? new RedisConnectBudgetStore(this.redis, logger) : undefined,
      leaseConsumer: SIGN_CONFIG.leaseConsumer
    });
    this.selfSigner = signClients.selfSigner;
    this.pureNodeSigner = signClients.pureNodeSigner;
    installSignConfiguration(
      {
        routeConfig: RouteConfig,
        roomIdRouteConfig: RoomIdRouteConfig,
        isLiveRouteConfig: IsLiveRouteConfig,
        signConfig: SignConfig
      },
      SIGN_CONFIG,
      // Signer construction is mode-gated (pickSignClients, see above).
      {
        euler: new EulerSigner(RouteConfig.fetchSignedWebSocketFromProvider as never),
        self: signClients.selfSigner,
        pureNode: signClients.pureNodeSigner
      },
      this.metrics,
      logger
    );

    // Fetch the current webshare proxy credentials for WS-lane pinning, then
    // refresh hourly. Dashboard-side rotations of user/pass propagate without
    // a redeploy; the API token is stable. Disabled silently without a token.
    if (SIGNER_WEBSHARE_TOKEN) {
      const refresh = async (): Promise<void> => {
        try {
          this.proxyCredentials = await fetchWebshareCredentials(SIGNER_WEBSHARE_TOKEN);
          logger.info('Webshare proxy credentials refreshed');
        } catch (error) {
          logger.warn('Webshare proxy credential refresh failed; keeping previous', {
            error: (error as Error).message
          });
        }
      };
      void refresh();
      this.proxyCredentialsRefresh = setInterval(refresh, 60 * 60_000);
    }

    // Initialize heartbeat monitor
    this.heartbeatMonitor = new HeartbeatMonitor(
      logger,
      this.metrics,
      TIKTOK_HEARTBEAT_INTERVAL_MS,
      TIKTOK_HEARTBEAT_TIMEOUT_MS,
      // Asked about a room that stays silent on a live socket. A failed
      // check (TikTok API error, blocked egress) is "cannot tell", never
      // "offline": only a definite answer may drop a connection.
      async (username) => {
        const status = await this.statusChecker.checkLiveStatus(username);
        return status.error ? undefined : status.isLive;
      }
    );

    // Initialize message deduplicator
    this.messageDeduplicator = new MessageDeduplicator(logger, {
      ttlMs: TIKTOK_DEDUP_TTL_MS,
      cleanupIntervalMs: TIKTOK_DEDUP_CLEANUP_INTERVAL_MS,
      maxCacheSize: TIKTOK_DEDUP_MAX_CACHE_SIZE
    });
  }

  async start(): Promise<void> {
    logger.info('Starting TikTok Listener Service', {
      version: process.env.APP_VERSION || 'dev',
      live_detection_enabled: true,
      coordination_enabled: !!SERVICE_JWT_SECRET
    });

    // Start the HTTP server FIRST so the liveness/readiness/metrics endpoints
    // are available immediately. This keeps the Prometheus scrape target up (so
    // a dependency blip no longer surfaces as TargetDown) and keeps the pod
    // alive while Redis is briefly unreachable. Readiness gates on
    // this.redis.isReady, so traffic is still held off until Redis is connected.
    this.startHttpServer();

    try {
      // Connect to Redis, retrying instead of crashing if it is briefly down.
      await this.connectRedisWithRetry();
      logger.info('Connected to Redis', { host: REDIS_HOST, port: REDIS_PORT });

      // Test database connection
      await this.db.query('SELECT NOW()');
      logger.info('Connected to PostgreSQL', { host: DATABASE_HOST, port: DATABASE_PORT });

      // Initialize leadership-based coordination
      if (SERVICE_JWT_SECRET) {
        logger.info('Leadership coordination enabled', {
          source_manager_url: COORDINATOR_URL,
          pod_name: POD_NAME
        });

        this.sourceManagerClient = new SourceManagerClient(COORDINATOR_URL, SERVICE_JWT_SECRET, logger);
        this.leadershipCoordinator = new LeadershipCoordinator('tiktok', this.sourceManagerClient, logger);
        // Keyed by pod name, not the per-process caller ID: a restarted
        // container overwrites its own entry instead of leaving a ghost peer
        // for a TTL.
        this.fleetRegistry = new FleetRegistry(this.redis, POD_NAME);

        // Register as active peer for rebalancing
        const peerCount = await this.sourceManagerClient.registerPeer(
          'tiktok', this.leadershipCoordinator.getCallerID()
        );
        logger.info('Registered as peer', { peer_count: peerCount });
      } else {
        logger.warn('Leadership coordination disabled (SERVICE_JWT_SECRET not set)');
      }

      // When signing for ourselves, fetch the signer's browser identity once so
      // connections can pin their presets to it (see connectToStream). Failure
      // is not fatal: shadow mode does not need it, and self mode surfaces the
      // problem per-connection with a classified signature failure.
      if (SIGN_CONFIG.signerBaseUrl) {
        try {
          this.signerPresets = await this.fetchSignerPresets(SIGN_CONFIG.signerBaseUrl);
          logger.info('Pinned connector presets to signer identity', {
            signer_url: SIGN_CONFIG.signerBaseUrl,
            user_agent: this.signerPresets.device.user_agent
          });
        } catch (error) {
          logger.warn('Could not fetch signer identity; connections will use random presets', {
            signer_url: SIGN_CONFIG.signerBaseUrl,
            error: (error as Error).message
          });
        }
      }
      // Wire Redis client to livePoller for lifecycle event publishing (EXPIRY-06)
      this.livePoller.setRedisClient(this.redis);

      // Start message deduplicator cleanup
      this.messageDeduplicator.start();
      logger.info('Message deduplicator started');

      // Start like aggregation publisher
      this.startLikeAggregationPublisher();

      // Initialize demand subscriber (Phase 5)
      // Replaces old pollActiveStreams / startDatabaseListener approach.
      // source-manager publishes full-snapshot DemandUpdates to "source:demand".
      // No assignment-based filtering — tiktok-listener is leadership-based,
      // so all demanded tiktok sources are accepted. Pods claim streams
      // independently via live status checks.
      this.demandSubscriber = new DemandSubscriber(
        this.redis,
        (demanded) => this.handleDemandUpdate(demanded),
        logger
      );
      await this.demandSubscriber.subscribe();
      logger.info('Demand subscriber started');

      // Safety-net poll to restore state after Redis reconnect / missed events.
      // Also re-registers this pod as a peer (must stay under the 30s peer TTL,
      // see DEMAND_SAFETY_INTERVAL_MS above).
      this.demandSafetyInterval = setInterval(async () => {
        try {
          await this.pollDemandFallback();
        } catch (err) {
          logger.error('Demand safety-net poll failed', { error: String(err) });
        }
      }, DEMAND_SAFETY_INTERVAL_MS);

      // Start periodic metrics update (every 1 minute)
      setInterval(() => {
        this.updateBackoffMetrics();
      }, 60000);

      logger.info('TikTok Listener Service started successfully');
    } catch (error) {
      logger.error('Failed to start service', { error });
      throw error;
    }
  }

  /**
   * Fetch the signer service's browser identity (GET /v1/identity) and turn it
   * into connector clientPresets. The signer's signatures are computed inside a
   * browser with this exact user agent and fingerprint; if the connector's
   * presets disagreed, TikTok would see a fetch from one browser and a
   * WebSocket handshake from another.
   */
  private async fetchSignerPresets(baseUrl: string): Promise<ClientPresets> {
    const response = await request(`${baseUrl.replace(/\/+$/, '')}/v1/identity`, {
      headers: TIKTOK_SIGNER_AUTH_TOKEN
        ? { Authorization: `Bearer ${TIKTOK_SIGNER_AUTH_TOKEN}` }
        : undefined
    });
    if (response.statusCode !== 200) {
      throw new Error(`signer identity endpoint returned ${response.statusCode}`);
    }
    const identity = JSON.parse(await response.body.text()) as {
      userAgent: string;
      browserPlatform: string;
      os: string;
      screenWidth: number;
      screenHeight: number;
    };
    return {
      device: userAgentToDevicePreset(identity.userAgent),
      screen: { screen_width: identity.screenWidth, screen_height: identity.screenHeight },
      location: { lang: 'en', lang_country: 'en-US', country: 'US', tz_name: 'UTC' }
    };
  }

  /**
   * Connect to Redis, retrying with capped backoff instead of throwing.
   *
   * node-redis's reconnectStrategy only governs reconnections AFTER an initial
   * successful connect — the first connect() still rejects if Redis is
   * unreachable. Previously that rejection propagated to process.exit(1),
   * turning a transient Redis outage (e.g. the single-replica redis pod going
   * down during a node reboot) into a CrashLoopBackOff. We retry until Redis is
   * reachable; the HTTP server is already up, so the pod reports not-ready
   * (readiness) until the connection succeeds, and liveness only fails once
   * Redis has been unreachable for REDIS_UNREADY_LIVENESS_MS.
   */
  private async connectRedisWithRetry(): Promise<void> {
    let attempt = 0;
    while (true) {
      try {
        await this.redis.connect();
        return;
      } catch (error) {
        if (this.isShuttingDown) {
          throw error;
        }
        attempt++;
        const delayMs = Math.min(attempt * 500, REDIS_RECONNECT_MAX_DELAY_MS);
        logger.warn('Redis connection attempt failed, retrying', {
          attempt,
          retry_in_ms: delayMs,
          error: error instanceof Error ? error.message : String(error)
        });
        await new Promise<void>((resolve) => setTimeout(resolve, delayMs));
      }
    }
  }

  private startHttpServer(): void {
    this.httpServer = http.createServer((req, res) => {
      if (req.url === '/health/live' && req.method === 'GET') {
        if (this.redis.isReady) {
          this.redisUnreadySince = null;
        } else {
          this.redisUnreadySince ??= Date.now();
        }
        const unreadyMs = this.redisUnreadySince === null ? 0 : Date.now() - this.redisUnreadySince;
        const alive = unreadyMs < REDIS_UNREADY_LIVENESS_MS;
        if (!alive) {
          logger.error('Redis client not ready past liveness threshold, failing liveness', {
            unready_ms: unreadyMs,
            threshold_ms: REDIS_UNREADY_LIVENESS_MS
          });
        }
        res.writeHead(alive ? 200 : 503, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ status: alive ? 'ok' : 'redis unavailable', redis_unready_ms: unreadyMs }));
      } else if (req.url === '/health/ready' && req.method === 'GET') {
        // Readiness probe (TIKTOK-05)
        // Per CONTEXT.md: "Ready status: Pod reports ready AFTER successfully connecting to all assigned channels"
        let isReady = this.redis.isReady && !this.isShuttingDown;

        res.writeHead(isReady ? 200 : 503, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({
          status: isReady ? 'ready' : 'not ready',
          active_streams: this.activeStreams.size,
          leadership_leases: this.leadershipCoordinator?.getLeaseCount() ?? 0,
          coordination_enabled: !!this.leadershipCoordinator,
        }));
      } else if (req.url === '/status' && req.method === 'GET') {
        // Status endpoint
        const streams = Array.from(this.activeStreams.entries()).map(([key, stream]) => ({
          username: stream.username,
          overlay_id: stream.overlay_id,
          is_connected: stream.is_connected
        }));
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({
          active_streams_count: this.activeStreams.size,
          streams,
          deduplication: this.messageDeduplicator.getStats()
        }));
      } else if (req.url === '/metrics' && req.method === 'GET') {
        // Prometheus metrics endpoint
        if (this.pureNodeSigner) {
          this.metrics.setConnectBudgetStatus(this.pureNodeSigner.connectBudgetStatus());
        }
        this.metrics.getMetrics().then((metrics) => {
          res.writeHead(200, { 'Content-Type': this.metrics.getContentType() });
          res.end(metrics);
        }).catch((error) => {
          logger.error('Failed to generate metrics', { error });
          res.writeHead(500, { 'Content-Type': 'text/plain' });
          res.end('Error generating metrics');
        });
      } else if (req.url?.startsWith('/api/channel') && req.method === 'GET') {
        // Get channel state
        const url = new URL(req.url, `http://${req.headers.host}`);
        const username = url.searchParams.get('username');

        if (!username) {
          res.writeHead(400, { 'Content-Type': 'application/json' });
          res.end(JSON.stringify({ error: 'username parameter required' }));
          return;
        }

        const state = this.getChannelState(username);
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify(state));
      } else if (req.url === '/api/channels' && req.method === 'GET') {
        // List all channel states
        const states = this.getAllChannelStates();
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({
          channels: states,
          summary: {
            total: states.length,
            active: states.filter(s => s.hasActiveConnection).length,
            in_backoff: states.filter(s => s.backoffState && s.backoffState.currentBackoffMs > 0).length,
          }
        }));
      } else if (req.url === '/api/retry' && req.method === 'POST') {
        // Force retry for a username
        this.readJsonBody(req, res, (body) => {
          try {
            const data = JSON.parse(body);
            if (!data.username) {
              res.writeHead(400, { 'Content-Type': 'application/json' });
              res.end(JSON.stringify({ error: 'username required in request body' }));
              return;
            }

            this.forceRetry(data.username);
            res.writeHead(200, { 'Content-Type': 'application/json' });
            res.end(JSON.stringify({
              message: 'Retry triggered successfully',
              username: data.username,
              timestamp: new Date().toISOString()
            }));
          } catch (error) {
            res.writeHead(400, { 'Content-Type': 'application/json' });
            res.end(JSON.stringify({ error: 'Invalid JSON body' }));
          }
        });
      } else if (req.url === '/api/reset-backoff' && req.method === 'POST') {
        // Reset backoff for username or all
        this.readJsonBody(req, res, (body) => {
          try {
            const data = body ? JSON.parse(body) : {};

            if (data.username) {
              // Reset specific username
              this.resetBackoff(data.username);
              res.writeHead(200, { 'Content-Type': 'application/json' });
              res.end(JSON.stringify({
                message: 'Backoff reset successfully',
                username: data.username,
                timestamp: new Date().toISOString()
              }));
            } else {
              // Reset all
              const count = this.resetAllBackoff();
              res.writeHead(200, { 'Content-Type': 'application/json' });
              res.end(JSON.stringify({
                message: 'All backoff reset successfully',
                channels_reset: count,
                timestamp: new Date().toISOString()
              }));
            }
          } catch (error) {
            res.writeHead(400, { 'Content-Type': 'application/json' });
            res.end(JSON.stringify({ error: 'Invalid JSON body' }));
          }
        });
      } else {
        res.writeHead(404);
        res.end();
      }
    });

    this.httpServer.listen(HTTP_PORT, () => {
      logger.info('HTTP server listening', { port: HTTP_PORT });
    });
  }

  /**
   * Read a request body as a string with a hard size cap.
   *
   * Bodies larger than MAX_REQUEST_BODY_BYTES are rejected with 413 and the socket
   * is destroyed; onComplete only fires for requests that stay within the limit.
   * The `exceeded` guard ensures we send the 413 response exactly once even if more
   * 'data' chunks arrive before the socket finishes tearing down.
   *
   * @param req Incoming request
   * @param res Response (used to send 413 if the cap is exceeded)
   * @param onComplete Called with the full body once received within the limit
   */
  private readJsonBody(
    req: http.IncomingMessage,
    res: http.ServerResponse,
    onComplete: (body: string) => void
  ): void {
    let body = '';
    let exceeded = false;

    req.on('data', (chunk) => {
      if (exceeded) return;
      body += chunk.toString();
      if (body.length > MAX_REQUEST_BODY_BYTES) {
        exceeded = true;
        res.writeHead(413, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ error: 'Request body too large' }));
        req.destroy();
      }
    });

    req.on('end', () => {
      if (!exceeded) {
        onComplete(body);
      }
    });
  }

  /**
   * Handle a demand update from source-manager (Phase 5).
   * Called on every DemandUpdate received via Redis Pub/Sub "source:demand".
   * Full-replacement snapshot: connects new streams, disconnects removed ones.
   * Goes fully idle (stops LiveStreamPoller) when demand is empty.
   *
   * A stream on a live rebalanceHold (see rebalanceHolds) is skipped: this
   * pod shed it in ADR-0007 rebalancing and must not take it back while
   * another pod has the chance to claim it. The hold is consulted here —
   * not passed in by the caller — because demand snapshots arrive on two
   * paths (the 25s poll and Redis Pub/Sub republishes on every overlay
   * connect/disconnect), and the pod must not re-claim on either.
   */
  private async handleDemandUpdate(demanded: Map<string, DemandSource>): Promise<void> {
    if (this.isShuttingDown) return;

    logger.info('Demand update received', { demanded_count: demanded.size });
    const now = Date.now();

    // Record the authoritative demand snapshot first, so any connection attempt
    // already in flight (suspended on its async live-status pre-check) sees the
    // updated set when it resumes and aborts if it lost demand.
    this.demandedUsernames = new Set(demanded.keys());

    // Prune every tracked stream that lost demand. A stream can be tracked in
    // three places: active (connected), parked in the poller (offline, awaiting
    // re-check), or mid-connection in connectingStreams. The previous code only
    // iterated activeStreams, so a stream sitting in the poller — which may still
    // hold a leadership lease claimed before it was found offline — was never
    // released, and a stream mid-connection could go active with no demand at all.
    // Here we release leadership and drop poller/active state for active and
    // polled streams; connectingStreams entries abort themselves via the
    // demandedUsernames check in connectToStream().
    const trackedUsernames = new Set<string>([
      ...this.activeStreams.keys(),
      ...this.livePoller.getTargets().map(t => t.username),
    ]);
    for (const username of trackedUsernames) {
      if (this.demandedUsernames.has(username)) continue;

      if (this.leadershipCoordinator) {
        await this.leadershipCoordinator.release(username);
      }
      await this.disconnectFromStream(username);
      // Drop any silent-failure streak: a stale streak from a since-removed
      // overlay would give a re-added channel error backoff after one future
      // heartbeat timeout.
      this.heartbeatMonitor.clearSilentFailureStreak(username);
    }

    // Go fully idle when there is no demand: stop the poller entirely.
    if (demanded.size === 0) {
      if (this.livePollerRunning) {
        this.livePoller.stop();
        this.livePollerRunning = false;
        logger.info('LiveStreamPoller stopped (zero demand)');
      }
      return;
    }

    // Start livePoller if not running
    if (!this.livePollerRunning) {
      this.livePoller.start();
      this.livePollerRunning = true;
      logger.info('LiveStreamPoller started (demand present)');
    }

    // Claim leadership and connect new demanded streams. Prune expired
    // rebalance holds first so the map cannot grow without bound.
    for (const [username, heldUntil] of this.rebalanceHolds) {
      if (heldUntil <= now) this.rebalanceHolds.delete(username);
    }
    for (const [username, source] of demanded.entries()) {
      // Rebalancing shed this lease recently: skip while the hold is live so
      // another pod takes it. Re-claiming here would recreate the hoard
      // rebalancing just shed — this pod is the guaranteed first claimant,
      // because its release already landed.
      if (this.rebalanceHolds.has(username)) {
        logger.debug('Skipping stream (rebalanced away recently)', { username });
        continue;
      }
      // Skip if already active, connecting, or waiting in the poller for live status
      if (!this.activeStreams.has(username) && !this.connectingStreams.has(username) && !this.livePoller.isTargetActive(username)) {
        // Egress blocked and a healthy peer has room: leave unowned rooms to
        // it rather than take back what this pod just handed off.
        if (!this.handoffClaimNew && !this.leadershipCoordinator?.hasLeadership(username)) {
          logger.debug('Skipping stream (egress blocked, a peer has room)', { username });
          continue;
        }
        // Try to claim leadership — if another pod holds it, skip
        if (this.leadershipCoordinator) {
          const acquired = await this.leadershipCoordinator.ensureLeadership(
            username,
            () => {
              // Leadership lost callback — disconnect this stream
              logger.warn('Leadership lost, disconnecting stream', { username });
              this.disconnectFromStream(username).catch(err => {
                logger.error('Failed to disconnect after leadership loss', {
                  username, error: String(err),
                });
              });
            },
          );
          if (!acquired) {
            logger.debug('Skipping stream (another pod has leadership)', { username });
            continue;
          }
        }
        await this.connectToStream(username, source.overlay_id);
      }
    }
  }

  /**
   * Safety-net poll that queries source-manager GET /demand endpoint.
   * Restores correct state after Redis reconnect / missed Pub/Sub events.
   * Only runs when coordinator integration is enabled. Also drives ADR-0007 lease
   * rebalancing (see the rebalance call inside) — each poll re-registers this
   * pod as a peer, so the interval must stay under source-manager's 30s PeerTTL.
   */
  private async pollDemandFallback(): Promise<void> {
    if (this.isShuttingDown) return;
    if (!this.sourceManagerClient) return;

    try {
      const sources = await this.sourceManagerClient.getDemand('tiktok');
      const demanded = new Map<string, DemandSource>();
      for (const source of sources) {
        demanded.set(source.channel_id, source);
      }

      // ADR-0007: shed leases in excess of min(ceil(total/peers), ceiling) so a
      // pod that grabbed every lease at boot cannot hoard the fleet, and cannot
      // hold more leases than TIKTOK_MAX_STREAMS_PER_POD connections (the
      // 2026-09-14 incident: one pod held 43 of 48, overran the Euler proxy's
      // concurrent cap, and every channel on it went deaf). Runs before
      // handleDemandUpdate, which consults the rebalance holds this sets so
      // another pod can claim the released streams — without the hold this
      // pod would re-acquire everything it just shed, from the poll path or
      // from a Pub/Sub demand republish.
      if (this.leadershipCoordinator) {
        const egressBlocked = this.statusChecker.isEgressBlocked();
        this.metrics.setEgressBlocked(egressBlocked);
        const peers = await this.exchangeFleetState(egressBlocked);
        const released = await this.leadershipCoordinator.rebalance(
          demanded.size,
          TIKTOK_MAX_STREAMS_PER_POD,
          (username) => this.secondsSinceLastMessage(username),
          // A blocked pod counts everyone; the others leave the blocked out.
          egressBlocked ? 0 : peers.filter((peer) => peer.blocked).length
        );
        // Set every hold synchronously before any teardown awaits: a Pub/Sub
        // snapshot can arrive mid-teardown, and a lease released by rebalance()
        // but not yet held would be re-claimable in that window. A room parked
        // on this pod (sign budget or deaf room) is held until the park ends:
        // the teardown below drops its backoff state, and an earlier re-claim
        // would re-dial into the same refusal. Another pod, with its own
        // budget, may claim it.
        for (const username of released) {
          const holdMs = Math.max(REBALANCE_HOLD_MS, this.backoffManager.parkRemainingMs(username));
          this.rebalanceHolds.set(username, Date.now() + holdMs);
        }
        for (const username of released) {
          // Drops all local tracking, including the poller target of an
          // offline-but-demanded room; a later demand cycle re-adds it
          // under a fresh lease.
          await this.disconnectFromStream(username);
        }
        if (egressBlocked) {
          await this.handOffOfflineRooms(peers, demanded);
        } else {
          this.handoffClaimNew = true;
        }
      }

      await this.handleDemandUpdate(demanded);
    } catch (err) {
      logger.error('Demand fallback poll error', { error: String(err) });
    }
  }

  /**
   * How fresh a leased room is to the rebalancer, which sheds the stalest
   * first: a moved hot room pays a full re-handshake (and flap exposure) on
   * the receiving pod for nothing. Undefined is a room this pod has not
   * connected, the first to go.
   *
   * Read when the rebalancer ranks, not when the poll starts: the poll
   * awaits Redis and source-manager in between, and a snapshot from before
   * those made rooms that connected meanwhile look never-connected (prod
   * 2027-01-01: 9 of 17 just-connected rooms shed, each a second connect).
   * A room mid-handshake has already spent its connect token.
   */
  private secondsSinceLastMessage(username: string): number | undefined {
    if (this.connectingStreams.has(username)) return 0;
    return this.heartbeatMonitor.secondsSinceLastMessage(username);
  }

  /** Publish this pod's lease state and read its peers'; none when Redis fails. */
  private async exchangeFleetState(egressBlocked: boolean): Promise<FleetPeer[]> {
    if (!this.fleetRegistry || !this.leadershipCoordinator) return [];
    try {
      return await this.fleetRegistry.exchange({
        leases: this.leadershipCoordinator.getLeaseCount(),
        cap: TIKTOK_MAX_STREAMS_PER_POD,
        blocked: egressBlocked,
      });
    } catch (err) {
      // No fleet view means no hand-off: planHandoff with no peers keeps
      // every room, which is the behaviour before the hand-off existed.
      logger.warn('Fleet state exchange failed', { error: String(err) });
      return [];
    }
  }

  /**
   * This pod's egress is blocked: release offline rooms into the free
   * capacity of healthy peers (planHandoff), hold them so this pod does not
   * re-claim them, and probe the live-status routes now and then so the pod
   * notices when TikTok answers again. Connected rooms stay.
   */
  private async handOffOfflineRooms(peers: FleetPeer[], demanded: Map<string, DemandSource>): Promise<void> {
    if (!this.leadershipCoordinator) return;
    const releasable = this.leadershipCoordinator
      .getLeasedStreams()
      .filter((username) => !this.activeStreams.has(username) && !this.connectingStreams.has(username))
      .sort();
    const plan = planHandoff(true, peers, releasable);
    this.handoffClaimNew = plan.claimNew;

    if (plan.release.length > 0) {
      logger.warn('Egress blocked by TikTok; handing offline rooms to peers', {
        released: plan.release.length,
        offline_leases: releasable.length,
        healthy_peers: peers.filter((peer) => !peer.blocked).length,
      });
      this.metrics.recordEgressHandoff(plan.release.length);
      // Holds first, before any await: a demand snapshot arriving mid-release
      // must not find a released room unheld (same reasoning as rebalance).
      for (const username of plan.release) {
        this.rebalanceHolds.set(username, Date.now() + REBALANCE_HOLD_MS);
      }
      for (const username of plan.release) {
        await this.leadershipCoordinator.release(username);
        await this.disconnectFromStream(username);
      }
    }

    if (Date.now() - this.lastEgressProbeAt < EGRESS_PROBE_INTERVAL_MS) return;
    this.lastEgressProbeAt = Date.now();
    const probe = [...demanded.keys()].find((username) => validateTikTokUsername(username).valid);
    if (!probe) return;
    // The result only matters to the status checker's egress tracker.
    this.statusChecker.clearCache(probe);
    await this.statusChecker.checkLiveStatus(probe).catch(() => undefined);
  }

  /**
   * Handle migration event from coordinator (Phase 6).
   * Implements TIKTOK-03 (new pod) and TIKTOK-04 (old pod).
   *
   * Migration protocol:
   * - New pod (to_pod matches POD_NAME): Connect to channel, wait for first message (30s timeout), confirm
   * - Old pod (from_pod matches POD_NAME): Disconnect from channel after confirmation received
   *
   * Per CONTEXT.md: "Minimal state - just channel assignment list - New pod creates fresh connections"
   * Per CONTEXT.md: "TikTok connection state migration for unofficial library - Cannot transfer connection handles, must disconnect/reconnect"
   */
  async connectToStream(username: string, overlayId: string): Promise<void> {
    // Reject malformed usernames before any connection attempt (audit L24).
    const usernameCheck = validateTikTokUsername(username);
    if (!usernameCheck.valid) {
      if (!this.reportedInvalidUsernames.has(username)) {
        this.reportedInvalidUsernames.add(username);
        logger.warn('Rejecting connection to invalid TikTok username', {
          username,
          overlay_id: overlayId,
          reason: usernameCheck.reason,
        });
      }
      return;
    }

    // Both reasons not to dial (see connectDisposition). Checked before the
    // connectingStreams bookkeeping so the early return needs no cleanup, and
    // before the live-status pre-check so a deferred stream spends no Euler
    // budget on a connection it will not make.
    //
    // The park is the newer of the two. The poller tick, recoverStuckChannels
    // and the rebalance hold all consult it; this path was the one way in that
    // did not, so a demand snapshot that briefly dropped a parked room
    // re-dialled it inside its own window and spent a second of the pod's
    // twelve hourly slots on it (prod 2026-11-18, alfonsooc0304).
    const liveConnectionCount = this.activeStreams.size + this.connectingStreams.size;
    const parkRemainingMs = this.backoffManager.parkRemainingMs(username);
    const disposition = connectDisposition({
      parkRemainingMs,
      liveConnectionCount,
      ceiling: TIKTOK_MAX_STREAMS_PER_POD,
    });
    if (disposition !== 'dial') {
      // A full pod is an operational problem (rebalancing normally prevents
      // it) and warns; a park is the budget working as designed.
      if (disposition === 'pod-full') {
        logger.warn('Connection ceiling reached, re-parking stream', {
          username,
          overlay_id: overlayId,
          ceiling: TIKTOK_MAX_STREAMS_PER_POD,
          active: this.activeStreams.size,
          connecting: this.connectingStreams.size,
        });
      } else {
        logger.info('Stream parked by sign budget, deferring connect', {
          username,
          overlay_id: overlayId,
          park_remaining_ms: parkRemainingMs,
          park_remaining_minutes: Math.round(parkRemainingMs / 60000),
        });
      }
      // The lease must be released before re-parking: a leased-but-unconnected
      // stream is deaf everywhere, because no other pod may claim it (the
      // exact failure of the 2026-09-14 incident).
      if (this.leadershipCoordinator) {
        await this.leadershipCoordinator.release(username);
      }
      this.livePoller.addTarget(username, overlayId);
      return;
    }

    // Mark as connecting to prevent concurrent attempts
    if (this.connectingStreams.has(username)) {
      logger.debug('Already connecting to stream, skipping duplicate attempt', { username, overlay_id: overlayId });
      return;
    }

    this.connectingStreams.add(username);

    try {
      logger.info('Pre-checking live status before connection', { username, overlay_id: overlayId });

      // NEW: Pre-check if user is live before attempting connection
      const statusResult = await this.statusChecker.checkLiveStatus(username);

      // Demand may have been removed while we awaited the live-status check above
      // (handleDemandUpdate runs on the same event loop and updates demandedUsernames).
      // Abort before going active or re-parking in the poller so we don't leave an
      // orphaned connection behind. Release any leadership lease we hold (no-op if none).
      if (!this.demandedUsernames.has(username)) {
        logger.info('Demand removed during connection attempt, aborting', { username, overlay_id: overlayId });
        if (this.leadershipCoordinator) {
          await this.leadershipCoordinator.release(username);
        }
        return;
      }

      if (!statusResult.isLive) {
        // Distinguish between "user is offline" and "API/network error"
        if (statusResult.error) {
          logger.info('Live status check failed (API error), adding to poller with error backoff', {
            username,
            overlay_id: overlayId
          });
          // Record as connection error so error backoff is used (faster retry than offline backoff)
          this.backoffManager.recordConnectionError(username, statusResult.error);
        } else {
          logger.info('User not live, adding to poller and skipping connection', {
            username,
            overlay_id: overlayId
          });
          // Record offline check for backoff
          this.backoffManager.recordOfflineCheck(username);
        }

        // Add to polling targets for re-check
        this.livePoller.addTarget(username, overlayId);

        return;
      }

      logger.info('User is live, proceeding with connection', { username, overlay_id: overlayId });

      // Pre-sign to learn which proxy lane the signer's viewer captured this
      // room on. The signed session TikTok issues is bound to that egress IP,
      // so the WebSocket handshake must egress via the same proxy — the
      // 2026-09-16 "Unexpected server response: 200" failures were the
      // connector dialling the push server from the pod's datacenter IP
      // while the session was captured via residential.
      //
      // This is a real sign round trip; the connector's own sign call at
      // connect time hits the signer's pinned warm tab for this room and
      // returns in milliseconds. Skipped when self signing is off (Euler
      // signs in its own cloud and rides its own proxy already).
      let wsAgent: WsEgressAgent | undefined;
      // The lane-pin pre-sign keys on whichever mode-specific signer is
      // configured: SelfSigner's capture names the capture lane,
      // PureNodeSigner's lease names the session lane (a cache hit after
      // the first fetch). The proxyCredentials and noLaneCache conditions
      // are unchanged.
      const signClient = this.pureNodeSigner ?? this.selfSigner;
      if (signClient && this.proxyCredentials && !this.noLaneCache.skipActive()) {
        try {
          const preSignStartedAt = Date.now();
          const preSign = await signClient.sign({
            roomId: 'unused',
            username,
            userAgent: 'ws-pin'
          });
          if (preSign.fetchResultProxyHost) {
            // Lanes are back: re-arm pinning for every subsequent connect.
            this.noLaneCache.markLane();
            const { username: proxyUser, password: proxyPass } = this.proxyCredentials;
            wsAgent = createChromeTlsProxyAgent(
              `http://${proxyUser}:${proxyPass}@${preSign.fetchResultProxyHost}`
            );
            this.metrics.recordLanePinOutcome('pinned');
            logger.info('Pinning WebSocket egress to capture lane', {
              username,
              lane: preSign.fetchResultProxyHost,
              presign_ms: Date.now() - preSignStartedAt
            });
          } else {
            // The signer answered but named no lane (direct capture or an
            // older signer): the WS dial defaults to pod egress, which is
            // exactly the shape that produced the 2026-09-16 flaps. Under
            // direct egress the lane is never coming back per-connect, so
            // park the pre-sign for the cache TTL instead of paying its
            // ~50s capture round-trip on every retry.
            this.noLaneCache.markNoLane();
            this.metrics.recordLanePinOutcome('unpinned_no_lane');
            logger.warn('Pre-sign returned no proxy lane; connecting unpinned', { username });
          }
        } catch (error) {
          // Do not fail the connect on a pre-sign error: the connector's own
          // sign call will surface the same problem with a proper SignatureFailure.
          // A sign failure never touches the no-lane cache — it is an
          // availability problem, not a lane state.
          this.metrics.recordLanePinOutcome('failed');
          logger.warn('Pre-sign for WS lane pinning failed; connecting unpinned', {
            username,
            error: (error as Error).message
          });
        }
      } else {
        // Euler path, credentials not yet fetched, or the no-lane cache is
        // holding: pinning is off.
        this.metrics.recordLanePinOutcome('skipped');
      }


      const connection = new TikTokLiveConnection(username, {
        processInitialData: false, // Don't process historical messages
        // Pin the connection's device/screen presets to the signer's browser
        // identity when we sign for ourselves, so every request TikTok sees
        // from this connection describes the same browser as the signature.
        // Undefined keeps the connector's randomized defaults (Euler path).
        clientPresets: this.signerPresets,
        // Gift enrichment fetches the room's gift list. The library already asks TikTok directly
        // for it (`fetchRoomGiftsRoute` -> `webcast/gift/list/`), but that request is signed, and
        // signing an HTTP URL goes through Euler's `fetchWebcastSignatureFromProvider` — which is
        // the call Euler paywalls, not the gift data itself. So this only becomes viable once we
        // sign for ourselves, and loadSignConfiguration defaults it on exactly then.
        // See ADR-0052, "There are two Euler signing seams".
        enableExtendedGiftInfo: SIGN_CONFIG.enableExtendedGiftInfo,
        wsClientOptions: wsAgent ? { agent: wsAgent } : undefined
      });

      // The sign route bag carries the web client, not the connection, so the
      // streamer handle rides on the web client for the route handler to read
      // (viewer-mode signers open the room's live page by handle, not room ID).
      setConnectionUniqueId(connection, username);

      // Set up event handlers
      connection.on(WebcastEvent.CHAT, (data) => {
        this.handleChatMessage(username, overlayId, data);
      });

      connection.on(WebcastEvent.GIFT, (data) => {
        this.handleGift(username, overlayId, data);
      });

      connection.on(WebcastEvent.LIKE, (data) => {
        this.handleLike(username, overlayId, data);
      });

      connection.on(WebcastEvent.FOLLOW, (data) => {
        this.handleFollow(username, overlayId, data);
      });

      // SOCIAL is the connector's leftover bucket: it emits FOLLOW or SHARE for those
      // frames and SOCIAL only for everything else, so listening on SOCIAL dropped real
      // shares and published every other social frame (e.g. room entries) as a share.
      connection.on(WebcastEvent.SHARE, (data) => {
        this.handleShare(username, overlayId, data);
      });

      connection.on(WebcastEvent.ENVELOPE, (data) => {
        this.handleEnvelope(username, overlayId, data);
      });

      connection.on(WebcastEvent.SUB_NOTIFY, (data) => {
        this.handleSubscription(username, overlayId, data);
      });

      connection.on(WebcastEvent.SUPER_FAN_JOIN, (data) => {
        this.handleSuperFanJoin(username, overlayId, data);
      });

      connection.on(WebcastEvent.SUPER_FAN_BOX, (data) => {
        // The connector also falls through to ENVELOPE for this same frame;
        // routing the box here and letting the envelope handler's own
        // classification decide means one box publishes once, by dedup, not
        // by trusting which event arrived.
        this.handleEnvelope(username, overlayId, data);
      });

      connection.on(WebcastEvent.QUESTION_NEW, (data) => {
        this.handleQuestion(username, overlayId, data);
      });

      connection.on(WebcastEvent.EMOTE, (data) => {
        this.handleEmoteChatMessage(username, overlayId, data);
      });

      // Cast to EventEmitter for lifecycle events not in ClientEventMap
      const emitter = connection as unknown as EventEmitter;

      // Record every frame the connector managed to decode, keyed by its protobuf method name,
      // giving a baseline of what TikTok actually sends on a working connection.
      //
      // Note the limit, because it is easy to over-read this metric: `decodedData` fires only for
      // frames that decoded. deserializeMessage skips a method missing from its schema with a bare
      // `continue`, and a method that throws while decoding is dropped too (its decodeError is set,
      // then the caller skips anything without decodedData). So an absent method here means one of
      // three things — TikTok stopped sending it, TikTok renamed it, or it no longer decodes — and
      // this metric alone does not separate them. The only hook that does is the connector's
      // DEBUG_DESERIALIZE_XD env var, which console.logs unknown method names.
      //
      // What it does buy: if WebcastEnvelopeMessage never appears while chests are visibly dropped
      // in the room, the envelope is definitively not reaching us in decodable form, which is the
      // question that took a prod investigation to answer the first time.
      emitter.on('decodedData', (method: string) => {
        this.metrics.recordWireMessage(method);
        // Any decodable frame is room traffic, whatever its method: the
        // room clock must not wait for a chat/gift/social/member/envelope
        // message (prod-measured 2026-09-17: connect → silent → kill →
        // reconnect every ~2 min on low-traffic rooms).
        this.heartbeatMonitor.recordMessage(username);
        this.canaryConsumers.get(username)?.notePrimaryFrame(method);
      });

      // Every frame off the socket, decodable or not, is socket liveness.
      // TikTok answers the connector's 10 s heartbeat with an `hb` frame, so
      // a healthy socket is never silent here, while a quiet room can go
      // well past the heartbeat timeout between decodable frames (lab
      // 2026-12-31: an 84 s gap inside four minutes on a small room).
      emitter.on('websocketData', () => {
        this.heartbeatMonitor.recordWireFrame(username);
      });

      emitter.on('connected', (state: { roomId?: string }) => {
        logger.info('TikTok stream connected', {
          username,
          room_id: state.roomId,
          overlay_id: overlayId
        });
        const stream = this.activeStreams.get(username);
        if (stream) {
          stream.is_connected = true;
        }

        // SUCCESS: Reset backoff and remove from poller
        this.backoffManager.recordSuccessfulConnection(username);
        this.livePoller.removeTarget(username);

        // Start heartbeat monitoring
        this.heartbeatMonitor.start(username, connection);

        // Publish connected status for overlay status indicators
        this.publishPlatformStatus(username, 'connected');

        // Update database: stream is live and source is active
        this.updateStreamHistory(username, true);
        this.setSourceActive(username, true);

        // Canary (phase 2): mirror this room against the signer relay when
        // configured. Never load-bearing — divergence only logs + counts.
        this.startCanary(username);
      });
      emitter.on('disconnected', (closed?: { code?: number; reason?: string }) => {
        this.stopCanary(username);
        // The close code separates a socket TikTok closed under a live room
        // (each one costs a reconnect sign) from our own disconnect().
        logger.warn('TikTok stream disconnected', {
          username,
          close_code: closed?.code,
          close_reason: closed?.reason || undefined
        });
        const stream = this.activeStreams.get(username);
        if (stream) {
          stream.is_connected = false;
        }

        // Stop heartbeat monitoring
        this.heartbeatMonitor.stop(username);

        // Publish lifecycle:stream_end event for share expiry (EXPIRY-06)
        this.livePoller.publishStreamEnd(username);

        // A heartbeat-forced disconnect means the connection went silently deaf;
        // if reconnects keep landing in the same state (streak > 1), park the
        // room on a growing curve instead of resetting to the base re-check.
        // Every reconnect is a sign against this pod's hourly connect budget:
        // the instant loop re-entered ~43 rooms every 2 minutes (2026-09-14),
        // and one deaf room alone starved the budget for every other room
        // (2026-10-27). A genuinely-ended stream stays at streak 0 via
        // recordMessage having fired on its last real messages.
        const silentFailureStreak = this.heartbeatMonitor.getSilentFailureStreak(username);
        const silentParkMs = silentFailureParkMs(silentFailureStreak);
        if (silentParkMs > 0) {
          this.backoffManager.recordSilentFailurePark(username, silentParkMs, silentFailureStreak);
        } else {
          // Stream ended - reset to quick re-check
          this.backoffManager.recordDisconnection(username);
        }
        // Only re-park a stream this pod still leads. The disconnect may be the
        // asynchronous tail of a rebalance/leadership-loss teardown, and a
        // lease-less poller target is either another pod's job or nobody's —
        // its onLive callback would skip anyway, but the poller would keep
        // spending status checks on it forever.
        if (!this.leadershipCoordinator || this.leadershipCoordinator.hasLeadership(username)) {
          this.livePoller.addTarget(username, overlayId);
        }

        // Publish reconnecting status so overlay indicators show the retry state
        // From nextCheckTime, not currentBackoffMs: a park leaves the latter at
        // the 0 the successful connect reset it to.
        const nextRetryAt = new Date(Date.now() + this.backoffManager.getTimeUntilNextCheck(username));
        this.publishPlatformStatus(username, 'reconnecting', nextRetryAt);

        // Update database: stream went offline (but keep source active for other overlays)
        this.updateStreamHistory(username, false);
        // Don't deactivate source - multiple overlays may share this channel
      });

      emitter.on('error', (err: Error) => {
        logger.error('TikTok stream error', { username, error: err });

        // A budget refusal reaches this handler too, wrapped in the
        // connector's { info, exception } envelope (handleError emits
        // that before connect() rethrows the raw error): park it, never
        // escalate — the refusal is not the room's fault. Re-park only
        // if this pod still leads the stream: an 'error' can fire during
        // the teardown of a rebalanced or lost stream, and a lease-less
        // poller target only burns status checks (onLive would skip it
        // anyway). The catch in connectToStream handles the raw throw.
        if (isBudgetRefusalError(err)) {
          this.backoffManager.recordBudgetRefusal(username, budgetRefusalRetryAfterMs(err));
        } else {
          this.backoffManager.recordConnectionError(username, err);
        }
        if (!this.leadershipCoordinator || this.leadershipCoordinator.hasLeadership(username)) {
          this.livePoller.addTarget(username, overlayId);
        }
      });

      // Store before connecting
      this.activeStreams.set(username, {
        username,
        overlay_id: overlayId,
        connection,
        is_connected: false
      });

      // Connect. A WS flap ("Unexpected server response: 200") is retried
      // immediately and outside normal error backoff: lab-measured 2026-09-16
      // it clears by attempt 3, while the escalating backoff would park the
      // room for minutes over a transient. Prod 2026-09-17 saw walls clear on
      // attempt 4-8, so the budget and base delay are env-tunable
      // (TIKTOK_FLAP_MAX_FAST_RETRIES / TIKTOK_FLAP_RETRY_DELAY_MS). The
      // connector resets its state to DISCONNECTED on a failed connect, so
      // the same connection object can be re-dialled. Any other error
      // propagates to the catch below, which keeps the poller's backoff
      // semantics for real failures.
      for (let attempt = 1; ; attempt++) {
        try {
          // A room ID from the status check skips the connector's own lookup
          // by handle, which fails for handles only the US relay can resolve.
          await connection.connect(statusResult.roomId);
          break;
        } catch (error) {
          if (!isWsFlapError(error)) throw error;
          this.metrics.recordWsFlap(username);
          if (attempt > TIKTOK_FLAP_MAX_FAST_RETRIES) {
            this.metrics.recordWsFlapExhausted(username);
            logger.warn('WS flap did not clear after fast retries', {
              username,
              attempts: attempt
            });
            // TikTok is refusing handshakes on the leased session: slow
            // every room's connects down, not only this room's.
            void this.pureNodeSigner?.noteHandshakeRefused();
            // Premium fallback (phase 3): the primary tier failed its
            // retry budget; a premium room's delivery can switch to the
            // signer relay instead of parking in error backoff.
            if (await this.tryPromoteFallback(username, overlayId, connection)) {
              return; // delivery switched to the relay; skip normal error backoff
            }
            throw error;
          }
          this.metrics.recordWsFlapRetry(username);
          const retryDelayMs = nextFlapRetryDelayMs(attempt, TIKTOK_FLAP_RETRY_DELAY_MS);
          logger.info('WS connect flap; retrying immediately', {
            username,
            attempt,
            retry_in_ms: retryDelayMs
          });
          await new Promise<void>((resolve) => setTimeout(resolve, retryDelayMs));
        }
      }
    } catch (error) {
      logger.error('Failed to connect to TikTok stream', { username, error });

      // A self-imposed budget refusal is not an error: the sign cannot
      // succeed until the signer's bucket has a token for it, so the room is
      // parked for exactly that long. The escalating error curve would
      // re-sign every few seconds, get refused again, and spin the failure
      // counter that fired the budget-exhausted alert flap.
      if (isBudgetRefusalError(error)) {
        this.backoffManager.recordBudgetRefusal(username, budgetRefusalRetryAfterMs(error));
      } else {
        this.backoffManager.recordConnectionError(username, error as Error);
      }

      // Only schedule a retry if the stream is still demanded. If demand was pulled
      // while we were connecting, re-parking it in the poller would re-create the
      // orphan we are trying to avoid — release leadership instead.
      if (this.demandedUsernames.has(username)) {
        this.livePoller.addTarget(username, overlayId);
      } else if (this.leadershipCoordinator) {
        await this.leadershipCoordinator.release(username);
      }

      // Don't delete from activeStreams - keep it for tracking
    } finally {
      // Always remove from connecting set when done (success or failure)
      this.connectingStreams.delete(username);
    }
  }
  private async disconnectFromStream(username: string): Promise<void> {
    // Forget the poller target (and with it the backoff state and status
    // cache) even when there is no connection: a room that lost its lease
    // while offline lives only in the poller. Left there, it kept this pod
    // polling a room another pod owns and, because a polled room is never
    // re-claimed here, the owner released and re-took it every ~50s
    // (2026-11-01: 70 leases lost to a Redis failover, hibiscups bounced
    // all evening).
    this.livePoller.removeTarget(username);
    const stream = this.activeStreams.get(username);
    if (!stream) return;

    try {
      logger.info('Disconnecting from TikTok stream', { username });
      this.stopCanary(username);
      this.stopFallback(username);
      stream.connection.disconnect();
      this.activeStreams.delete(username);

      // Clear backoff state (the poller target went above); a live park survives.
      this.backoffManager.forgetConnectionState(username);
      this.statusChecker.clearCache(username);
      // The heartbeat-forced path does not come through here (it disconnects
      // directly and reads the streak in the disconnected handler), so clearing
      // here only affects deliberate teardown — leadership loss, rebalance
      // release, demand removal — where the stream gets a fresh start
      // wherever it reconnects next.
      this.heartbeatMonitor.clearSilentFailureStreak(username);

      // Publish offline status so overlay indicators reflect the disconnected state
      this.publishPlatformStatus(username, 'offline');
    } catch (error) {
      logger.error('Failed to disconnect from TikTok stream', { username, error });
    }
  }

  /**
   * Start the canary mirror for a room, if it is in the canary set and not
   * already running. The consumer decodes the signer relay's frames with
   * the connector's schemas and compares against this pod's own WS counts;
   * divergence is logged and counted, never acted on by the connect path.
   */
  private startCanary(username: string): void {
    if (!TIKTOK_CANARY_ROOMS.has(username.toLowerCase())) return;
    if (this.canaryConsumers.has(username)) return;
    const signerUrl = SIGN_CONFIG.signerBaseUrl;
    if (!signerUrl) {
      logger.warn('Canary room configured but signer URL unknown; canary off', { username });
      return;
    }
    // Pure-node mode: the leased session never creates a target-room tab,
    // so the relay would 409 forever. The consumer runs this warm at most
    // once per stint — each call is one signer-side capture against the
    // single-digit-per-hour budget. Self/euler/shadow keep no warm
    // callback: the connect-time pre-sign already holds the tab.
    const warm =
      SIGN_CONFIG.signerMode === 'pure-node'
        ? () => {
            this.metrics.recordCanaryWarm('attempted');
            return warmTargetTab({
              signerUrl,
              authToken: TIKTOK_SIGNER_AUTH_TOKEN || undefined,
              username
            }).then((result) => {
              if (result.ok) {
                this.metrics.recordCanaryWarm('warmed');
                return true;
              }
              this.metrics.recordCanaryWarm(result.reason);
              return false;
            });
          }
        : undefined;
    const consumer = new CanaryConsumer({
      username,
      signerUrl,
      signerAuthToken: TIKTOK_SIGNER_AUTH_TOKEN || undefined,
      warm,
      logger: {
        info: (msg, meta) => logger.info(msg, { ...meta }),
        warn: (msg, meta) => logger.warn(msg, { ...meta })
      }
    });
    consumer.on('divergence', (divergence) => {
      this.metrics.recordCanaryDivergence(divergence.kind);
      logger.warn('TikTok canary divergence', {
        username,
        kind: divergence.kind,
        detail: divergence.detail
      });
    });
    consumer.on('error', (error: Error) => {
      logger.warn('TikTok canary relay error', { username, error: error.message });
    });
    this.canaryConsumers.set(username, consumer);
    consumer.start();
    logger.info('Canary mirror started for room', { username });
  }

  private stopCanary(username: string): void {
    const consumer = this.canaryConsumers.get(username);
    if (!consumer) return;
    consumer.stop();
    this.canaryConsumers.delete(username);
    logger.info('Canary mirror stopped for room', { username });
  }

  /**
   * Premium fallback (phase 3): after the primary WS exhausted its flap
   * retry budget, try to switch this room's delivery to the signer's
   * viewer-tab relay. Promotion is premium-only (a tab is ~150MB in the
   * signer pod), gated by TIKTOK_PREMIUM_FALLBACK, and requires a signer
   * URL: self/euler/shadow modes get their target-room tab from the
   * connect-time pre-sign, and pure-node mode warms it here
   * (sign/warm-target-tab.ts) — one capture per promotion attempt.
   *
   * The connection handed in stays DISCONNECTED: its listeners were wired
   * in connectToStream before the primary attempt failed, and the fallback
   * replays relay frames through them via processProtoMessageFetchResult.
   * Keeping it disconnected also keeps the heartbeat monitor from timing
   * it out — recordMessage fires from the same listeners the replay
   * drives, which is the honest signal: frames delivered, connection live.
   *
   * Returns true when the room is now delivered by the relay.
   */
  private async tryPromoteFallback(
    username: string,
    overlayId: string,
    connection: TikTokLiveConnection
  ): Promise<boolean> {
    if (!TIKTOK_FALLBACK_ENABLED) return false;
    if (this.fallbackConsumers.has(username)) return true;
    const signerUrl = SIGN_CONFIG.signerBaseUrl;
    if (
      !fallbackPromotionAvailable(
        signerUrl,
        { selfSigner: this.selfSigner, pureNodeSigner: this.pureNodeSigner },
        SIGN_CONFIG.signerMode
      )
    ) {
      // No signer, no relay: nothing to promote to.
      this.metrics.recordFallbackPromotion(username, 'relay_unavailable');
      return false;
    }

    let premium: boolean;
    try {
      premium = await this.premiumChecker.isPremiumRoom(username);
    } catch {
      // isPremiumRoom already fails closed; this is its contract held at
      // the call site in case the shape ever changes.
      premium = false;
    }
    if (!premium) {
      this.metrics.recordFallbackPromotion(username, 'not_premium');
      logger.info('Flap exhausted but room is not premium; staying on primary tier', { username });
      return false;
    }
    // A warm tab must exist for the relay to attach (the signer answers
    // 409 otherwise). Self/euler/shadow: the pre-sign at the top of
    // connectToStream just ran one. Pure-node: warm it now — one capture,
    // premium-gated so non-premium rooms never pay it.
    if (SIGN_CONFIG.signerMode === 'pure-node') {
      const warm = await warmTargetTab({
        signerUrl,
        authToken: TIKTOK_SIGNER_AUTH_TOKEN || undefined,
        username
      });
      if (!warm.ok) {
        this.metrics.recordFallbackPromotion(username, 'relay_unavailable');
        logger.warn('Premium fallback warm failed; staying on primary tier', {
          username,
          reason: warm.reason
        });
        return false;
      }
    }

    const consumer = new FallbackConsumer({
      username,
      signerUrl,
      connection,
      signerAuthToken: TIKTOK_SIGNER_AUTH_TOKEN || undefined,
      maxDurationMs: TIKTOK_FALLBACK_MAX_DURATION_MS,
      logger: {
        info: (msg, meta) => logger.info(msg, { ...meta }),
        warn: (msg, meta) => logger.warn(msg, { ...meta })
      }
    });
    consumer.on('delivered', (outcome) => {
      this.metrics.recordFallbackDelivery(username, outcome);
    });
    consumer.on('error', (error: Error) => {
      logger.warn('TikTok fallback relay error', { username, error: error.message });
    });
    consumer.on('ended', (reason) => {
      this.demoteFallback(username, overlayId, reason);
    });

    this.fallbackConsumers.set(username, consumer);
    consumer.start();
    this.metrics.recordFallbackPromotion(username, 'promoted');
    logger.warn('Premium fallback: room delivery switched to signer relay', {
      username,
      overlay_id: overlayId
    });
    return true;
  }

  /**
   * End a fallback stint: hand the room back to the primary tier. The
   * stream ended (relay ws_closed), the tab died (tap_error), the signer
   * refuses the room (rejected), or the stint hit its ceiling. In every
   * case the poller re-evaluates liveness and connectToStream retries the
   * primary WS with a fresh flap budget; a still-demanded live room whose
   * primary also recovers simply stays there.
   */
  private demoteFallback(username: string, overlayId: string, reason: string): void {
    if (!this.fallbackConsumers.delete(username)) return;
    logger.info('Premium fallback stint ended; returning room to primary tier', {
      username,
      overlay_id: overlayId,
      reason
    });
    this.backoffManager.recordDisconnection(username);
    if (!this.leadershipCoordinator || this.leadershipCoordinator.hasLeadership(username)) {
      this.livePoller.addTarget(username, overlayId);
    }
    this.publishPlatformStatus(username, 'reconnecting');
  }

  private stopFallback(username: string): void {
    const consumer = this.fallbackConsumers.get(username);
    if (!consumer) return;
    consumer.stop();
    this.fallbackConsumers.delete(username);
    logger.info('Premium fallback stopped for room', { username });
  }

  private async updateStreamHistory(username: string, isLive: boolean): Promise<void> {
    try {
      await this.db.query(
        `SELECT update_stream_history_on_detection($1, $2, $3, $4)`,
        ['tiktok', username, username, isLive]
      );
      logger.debug('Updated stream history', { username, is_live: isLive });
    } catch (error) {
      logger.error('Failed to update stream history', { username, error });
    }
  }

  private async setSourceActive(username: string, isActive: boolean): Promise<void> {
    try {
      // OPTIMIZATION: Only update if status actually changed to prevent notification spam
      await this.db.query(
        `UPDATE overlay_chat_sources
         SET is_active = $1, updated_at = NOW()
         WHERE platform = 'tiktok' AND channel_id = $2 AND is_active != $1`,
        [isActive, username]
      );
      logger.debug('Updated source active status', { username, is_active: isActive });
    } catch (error) {
      logger.error('Failed to update source active status', { username, error });
    }
  }

  private async setSourceActiveByOverlay(overlayId: string, username: string, isActive: boolean): Promise<void> {
    try {
      // OPTIMIZATION: Only update if status actually changed to prevent notification spam
      await this.db.query(
        `UPDATE overlay_chat_sources
         SET is_active = $1, updated_at = NOW()
         WHERE platform = 'tiktok' AND overlay_id = $2 AND channel_id = $3 AND is_active != $1`,
        [isActive, overlayId, username]
      );
      logger.debug('Updated overlay-specific source active status', { overlay_id: overlayId, username, is_active: isActive });
    } catch (error) {
      logger.error('Failed to update overlay-specific source active status', { overlay_id: overlayId, username, error });
    }
  }

  /**
   * Publish platform connection status to Redis Pub/Sub for overlay status indicators.
   * The API Gateway subscribes to platform:status and forwards to connected WebSocket clients.
   */
  private async publishPlatformStatus(
    username: string,
    statusValue: 'connected' | 'reconnecting' | 'offline',
    nextRetryAt?: Date,
    errorMessage?: string
  ): Promise<void> {
    try {
      const msg: Record<string, string> = {
        platform: 'tiktok',
        channel_id: username,
        status: statusValue,
      };
      if (nextRetryAt) {
        msg.next_retry_at = nextRetryAt.toISOString();
      }
      if (errorMessage) {
        msg.error_message = errorMessage;
      }
      await this.redis.publish('platform:status', JSON.stringify(msg));
      logger.debug('Published platform status', { username, status: statusValue });
    } catch (error) {
      logger.warn('Failed to publish platform status', { username, status: statusValue, error: String(error) });
    }
  }

  private async handleChatMessage(username: string, overlayId: string, data: TikTokChatData): Promise<void> {
    try {
      // Record message for heartbeat monitoring
      this.heartbeatMonitor.recordMessage(username);

      // Extract TikTok's native message ID and timestamp
      const msgId = data.common?.msgId;
      const createTime = data.common?.createTime;
      
      // Convert TikTok timestamp (Unix timestamp in string format, in milliseconds)
      // to ISO 8601 format
      let timestamp: string;
      if (createTime) {
        // TikTok createTime is Unix timestamp in milliseconds (as string)
        const timestampMs = parseInt(createTime);
        timestamp = new Date(timestampMs).toISOString();
      } else {
        // Fallback to current time if no timestamp provided
        timestamp = new Date().toISOString();
        logger.warn('Message without createTime, using current time', {
          username,
          msg_id: msgId
        });
      }

      const text = data.content || '';

      // Check for duplicate messages (prevents replay on reconnect)
      if (this.messageDeduplicator.isDuplicate(msgId, username, text)) {
        logger.debug('Skipping duplicate message', {
          msg_id: msgId,
          username,
          text_preview: text.substring(0, 50)
        });
        return; // Skip publishing duplicate
      }

      // Delivered (not replay): the connection is provably receiving live
      // push, so any silent-failure streak for it is healed. CHAT is the only
      // dedup-gated handler, so it is the only one that needs the call: the
      // other event types publish unconditionally after recordMessage, which
      // already prevents the heartbeat timeout that grows a streak.
      this.heartbeatMonitor.noteSilentFailureHealing(username);

      // Create raw message in standardized format
      const rawMessage: RawChatMessage = {
        message_id: msgId || randomUUID(), // Use TikTok's msgId, fallback to UUID
        platform: 'tiktok',
        channel_id: username,
        stream_id: undefined, // TikTok doesn't provide stream ID via unofficial lib
        user_id: tiktokUserHandle(data.user),
        username: data.user?.nickname || data.user?.displayId || 'Anonymous',
        text,
        timestamp: timestamp, // Use TikTok's native timestamp
        tags: {
          overlay_id: overlayId,
          user_unique_id: data.user?.displayId || '',
          profile_picture_url: tiktokAvatarUrl(data.user),
          is_follower: (data.userIdentity?.isFollowerOfAnchor ?? false).toString(),
          is_subscriber: (data.userIdentity?.isSubscriberOfAnchor ?? false).toString(),
          badge_level: '0', // No per-user badge level in the v3 chat payload
          native_msg_id: msgId || '', // Store native ID for reference
          native_create_time: createTime || '', // Store native timestamp for reference
          ...emotes.emote_dataTag(text, data.emotes)
        }
      };

      // Publish to Redis Stream (MAXLEN ~100000 keeps stream bounded)
      await this.redis.xAdd('chat:raw', '*', {
        data: JSON.stringify(rawMessage)
      }, { TRIM: { strategy: 'MAXLEN', strategyModifier: '~', threshold: 100000 } });

      logger.debug('Published TikTok chat message', {
        username,
        overlay_id: overlayId,
        user: rawMessage.username,
        message_id: rawMessage.message_id,
        native_timestamp: timestamp
      });
    } catch (error) {
      logger.error('Failed to handle chat message', { username, error });
    }
  }

  private async handleGift(username: string, overlayId: string, data: TikTokGiftData): Promise<void> {
    try {
      this.heartbeatMonitor.recordMessage(username);

      // Streakable gifts (gift.type === 1) fire GIFT repeatedly while the combo
      // is in progress; only the final frame (repeatEnd) carries the complete
      // repeatCount. Publishing the intermediate frames would show the same gift
      // multiple times (e.g. a single Rose renders twice). Skip until the streak ends.
      if (data.gift?.type === 1 && !data.repeatEnd) {
        return;
      }

      const msgId = data.common?.msgId || randomUUID();
      const createTime = data.common?.createTime;
      const timestamp = createTime ? new Date(parseInt(createTime)).toISOString() : new Date().toISOString();

      const rawMessage: RawChatMessage = {
        message_id: msgId,
        platform: 'tiktok',
        channel_id: username,
        user_id: tiktokUserHandle(data.user),
        username: data.user?.nickname || 'Anonymous',
        text: `Sent ${data.gift?.name || 'a gift'}`,
        timestamp: timestamp,
        tags: {
          overlay_id: overlayId,
          user_unique_id: data.user?.displayId || '',
          profile_picture_url: tiktokAvatarUrl(data.user)
        },
        event_type: 'gift',
        event_data: {
          gift_id: data.giftId,
          gift_name: data.gift?.name,
          gift_type: data.gift?.type, // 1 = normal, 2 = streakable
          gift_count: data.repeatCount || 1,
          diamond_count: (data.gift?.diamondCount || 0) * (data.repeatCount || 1)
        }
      };

      await this.redis.xAdd('chat:raw', '*', { data: JSON.stringify(rawMessage) }, { TRIM: { strategy: 'MAXLEN', strategyModifier: '~', threshold: 100000 } });
      logger.debug('Published TikTok gift event', { username, overlay_id: overlayId, gift: data.gift?.name });
    } catch (error) {
      logger.error('Failed to handle gift event', { username, error });
    }
  }

  private async handleLike(username: string, overlayId: string, data: TikTokLikeData): Promise<void> {
    try {
      this.heartbeatMonitor.recordMessage(username);

      const userId = tiktokUserHandle(data.user);
      const userNickname = data.user?.nickname || 'Anonymous';
      const likeCount = data.count || 1;
      const aggregationKey = `${username}:${userId}`;

      let aggregation = this.likeAggregations.get(aggregationKey);

      if (!aggregation) {
        // Start new 30-second aggregation window
        const aggregationId = randomUUID();
        const windowStart = new Date();

        aggregation = {
          aggregation_id: aggregationId,
          username,
          overlay_id: overlayId,
          user_id: userId,
          user_nickname: userNickname,
          like_count: likeCount,
          window_start: windowStart,
          last_published: new Date(0) // Never published yet
        };

        this.likeAggregations.set(aggregationKey, aggregation);

        logger.debug('Started like aggregation window', {
          username,
          user: userNickname,
          aggregation_id: aggregationId
        });
      } else {
        // Update existing window
        aggregation.like_count += likeCount;
      }
    } catch (error) {
      logger.error('Failed to handle like event', { username, error });
    }
  }

  private async handleFollow(username: string, overlayId: string, data: TikTokSocialData): Promise<void> {
    try {
      this.heartbeatMonitor.recordMessage(username);

      const msgId = data.common?.msgId || randomUUID();
      const createTime = data.common?.createTime;
      const timestamp = createTime ? new Date(parseInt(createTime)).toISOString() : new Date().toISOString();

      const rawMessage: RawChatMessage = {
        message_id: msgId,
        platform: 'tiktok',
        channel_id: username,
        user_id: tiktokUserHandle(data.user),
        username: data.user?.nickname || 'Anonymous',
        text: 'Followed',
        timestamp: timestamp,
        tags: {
          overlay_id: overlayId,
          user_unique_id: data.user?.displayId || '',
          profile_picture_url: tiktokAvatarUrl(data.user)
        },
        event_type: 'follow',
        event_data: {}
      };

      await this.redis.xAdd('chat:raw', '*', { data: JSON.stringify(rawMessage) }, { TRIM: { strategy: 'MAXLEN', strategyModifier: '~', threshold: 100000 } });
      logger.debug('Published TikTok follow event', { username, overlay_id: overlayId });
    } catch (error) {
      logger.error('Failed to handle follow event', { username, error });
    }
  }

  private async handleShare(username: string, overlayId: string, data: TikTokSocialData): Promise<void> {
    try {
      this.heartbeatMonitor.recordMessage(username);

      const msgId = data.common?.msgId || randomUUID();
      const createTime = data.common?.createTime;
      const timestamp = createTime ? new Date(parseInt(createTime)).toISOString() : new Date().toISOString();

      const rawMessage: RawChatMessage = {
        message_id: msgId,
        platform: 'tiktok',
        channel_id: username,
        user_id: tiktokUserHandle(data.user),
        username: data.user?.nickname || 'Anonymous',
        text: 'Shared the stream',
        timestamp: timestamp,
        tags: {
          overlay_id: overlayId,
          user_unique_id: data.user?.displayId || '',
          profile_picture_url: tiktokAvatarUrl(data.user)
        },
        event_type: 'share',
        event_data: {}
      };

      await this.redis.xAdd('chat:raw', '*', { data: JSON.stringify(rawMessage) }, { TRIM: { strategy: 'MAXLEN', strategyModifier: '~', threshold: 100000 } });
      logger.debug('Published TikTok share event', { username, overlay_id: overlayId });
    } catch (error) {
      logger.error('Failed to handle share event', { username, error });
    }
  }

  private async handleEnvelope(username: string, overlayId: string, data: TikTokEnvelopeData): Promise<void> {
    try {
      this.heartbeatMonitor.recordMessage(username);

      // Logged at info, unlike the other handlers' per-message debug lines. ENVELOPE frames are
      // rare (a handful per stream at most, against thousands of chats), and a streamer reporting
      // "my chest never appeared" is otherwise unanswerable: every branch below is a silent
      // return, so at the INFO level prod runs at, the whole feature leaves no trace either way.
      logger.info('Received ENVELOPE frame', {
        username,
        overlay_id: overlayId,
        business_type: data.envelopeInfo?.businessType,
        display: data.display,
        has_envelope_info: !!data.envelopeInfo,
        coins: data.envelopeInfo?.diamondCount
      });

      // The connector emits SUPER_FAN_BOX and then falls through to ENVELOPE for
      // the same frame, and both registrations land in this one handler, so the
      // classification decides the route — never which event name arrived. A
      // Super Fan chest must yield exactly one super_fan_box and no treasure_chest.
      if (isTikTokSuperFanBox(data)) {
        await this.publishSuperFanBox(username, overlayId, data);
        return;
      }

      // Every other non-chest envelope product (portals, merch drops, shells,
      // fan-club boxes) shows the streamer a coin chest nobody sent.
      if (!isTikTokCoinChest(data)) {
        this.metrics.recordEnvelopeFrame('other_product');
        logger.debug('Skipping non-chest ENVELOPE event', {
          username,
          business_type: data.envelopeInfo?.businessType
        });
        return;
      }

      await this.publishTreasureChest(username, overlayId, data);
    } catch (error) {
      this.metrics.recordEnvelopeFrame('error');
      logger.error('Failed to handle envelope event', { username, error });
    }
  }

  private async publishSuperFanBox(username: string, overlayId: string, data: TikTokEnvelopeData): Promise<void> {
    try {
      // Sharing isTikTokEnvelopeDrop with the coin chest: the box also comes
      // back as a HIDE frame when it expires, and republishing that would
      // render the chest twice in the activity panel.
      if (!isTikTokEnvelopeDrop(data)) {
        this.metrics.recordEnvelopeFrame('not_a_drop');
        logger.debug('Skipping non-drop Super Fan Box event', {
          username,
          display: data.display
        });
        return;
      }

      // A frame with no envelopeInfo carries no box; publishing one would render
      // a phantom chest. Coins default to 0 rather than gating here, so a
      // zero-value box still surfaces — the contract field is present either way.
      if (!data.envelopeInfo) {
        this.metrics.recordEnvelopeFrame('no_chest_payload');
        logger.debug('Skipping Super Fan Box event with no envelope payload', { username });
        return;
      }
      const envelope: TikTokSuperFanBoxFrame['envelopeInfo'] = data.envelopeInfo;

      const msgId = data.common?.msgId;
      const text = 'Sent a Super Fan chest';

      // Same envelope-id dedup as the coin chest: every frame TikTok emits for
      // one box — including the ENVELOPE fall-through this superFanBox handler
      // shares the room with — collapses into a single publish.
      const dedupKey = envelope.envelopeId ? `envelope:${envelope.envelopeId}` : msgId;
      if (this.messageDeduplicator.isDuplicate(dedupKey, username, text)) {
        this.metrics.recordEnvelopeFrame('duplicate');
        logger.debug('Skipping duplicate Super Fan Box event', { msg_id: msgId, username });
        return;
      }

      const rawMessage: RawChatMessage = {
        ...buildSuperFanBoxEvent(username, overlayId, {
          msgId,
          createTime: data.common?.createTime,
          coins: envelope.diamondCount,
          canOpen: envelope.peopleCount,
          senderId: envelope.sendUserId,
          senderName: envelope.sendUserName,
          senderAvatar: envelope.sendUserAvatar,
          fallbackNowIso: new Date().toISOString()
        }),
        message_id: msgId || randomUUID()
      };

      await this.redis.xAdd('chat:raw', '*', { data: JSON.stringify(rawMessage) }, { TRIM: { strategy: 'MAXLEN', strategyModifier: '~', threshold: 100000 } });
      this.metrics.recordEnvelopeFrame('published_super_fan_box');
      logger.info('Published TikTok Super Fan Box event', {
        username,
        overlay_id: overlayId,
        sender: envelope.sendUserId || 'unknown',
        coins: envelope.diamondCount,
        can_open: envelope.peopleCount
      });
    } catch (error) {
      this.metrics.recordEnvelopeFrame('error');
      logger.error('Failed to handle Super Fan Box event', { username, error });
    }
  }

  private async publishTreasureChest(username: string, overlayId: string, data: TikTokEnvelopeData): Promise<void> {
    try {
      // The same chest comes back as a HIDE frame when it expires or is fully
      // claimed; republishing that would render the drop twice in the activity
      // panel and the overlay.
      if (!isTikTokEnvelopeDrop(data)) {
        this.metrics.recordEnvelopeFrame('not_a_drop');
        logger.debug('Skipping non-drop ENVELOPE event', {
          username,
          display: data.display
        });
        return;
      }

      // An ENVELOPE frame can announce no chest at all; publishing that would render a phantom
      // "Sent a coin chest" worth 0 coins from Anonymous. See hasTikTokChestPayload.
      if (!hasTikTokChestPayload(data)) {
        this.metrics.recordEnvelopeFrame('no_chest_payload');
        logger.debug('Skipping ENVELOPE event with no chest payload', {
          username,
          has_envelope_info: !!data.envelopeInfo,
          coins: data.envelopeInfo?.diamondCount
        });
        return;
      }

      const envelope = data.envelopeInfo;
      const coins = envelope.diamondCount;
      // The sender may be absent entirely on some frames; a chest without an
      // identifiable sender must still publish (as Anonymous) rather than throw.
      const senderId = envelope.sendUserId || 'unknown';
      const canOpen = envelope.peopleCount || 0;
      const text = 'Sent a coin chest';

      const msgId = data.common?.msgId;
      const createTime = data.common?.createTime;
      const timestamp = timestampFromCreateTime(createTime, { fallbackNowIso: new Date().toISOString() });

      // Key dedup on the envelope's own id rather than the per-frame msgId, so
      // every frame TikTok emits for one chest — a replay after a reconnect, or
      // the same room seen twice across pooled connections — collapses into a
      // single event. The prefix keeps envelope ids out of the msgId namespace
      // the other handlers share. Falls back to msgId, as the chat handler does,
      // when TikTok omits the envelope id.
      const dedupKey = envelope.envelopeId ? `envelope:${envelope.envelopeId}` : msgId;
      if (this.messageDeduplicator.isDuplicate(dedupKey, username, text)) {
        this.metrics.recordEnvelopeFrame('duplicate');
        logger.debug('Skipping duplicate treasure chest event', { msg_id: msgId, username });
        return;
      }

      const rawMessage: RawChatMessage = {
        message_id: msgId || randomUUID(),
        platform: 'tiktok',
        channel_id: username,
        user_id: senderId,
        username: envelope.sendUserName || 'Anonymous',
        text,
        timestamp: timestamp,
        tags: {
          overlay_id: overlayId,
          user_unique_id: '', // no @handle in the envelope payload; the normalizer falls back to user_id
          profile_picture_url: pickAvatarUrl(envelope.sendUserAvatar)
        },
        event_type: 'treasure_chest',
        event_data: {
          coins,
          can_open: canOpen
        }
      };

      await this.redis.xAdd('chat:raw', '*', { data: JSON.stringify(rawMessage) }, { TRIM: { strategy: 'MAXLEN', strategyModifier: '~', threshold: 100000 } });
      // Logs the decoded fields, not just the outcome: `tiktok-live-proto/v3` is a
      // package subpath this tsconfig cannot resolve, so a wire-format rename here
      // compiles clean and only shows up as zeroed values at runtime.
      this.metrics.recordEnvelopeFrame('published');
      logger.info('Published TikTok treasure chest event', {
        username,
        overlay_id: overlayId,
        business_type: envelope.businessType,
        sender: senderId,
        coins,
        can_open: canOpen
      });
    } catch (error) {
      this.metrics.recordEnvelopeFrame('error');
      logger.error('Failed to handle treasure chest event', { username, error });
    }
  }

  private async handleSubscription(username: string, overlayId: string, data: TikTokSubNotifyData): Promise<void> {
    try {
      this.heartbeatMonitor.recordMessage(username);

      const user = data.user;
      const rawMessage: RawChatMessage = {
        ...buildSubscriptionEvent(username, overlayId, tiktokUserHandle(user), user?.nickname || 'Anonymous', {
          msgId: data.common?.msgId,
          createTime: data.common?.createTime,
          monthText: data.subMonth,
          isSend: data.isSend,
          giftSource: data.giftSource,
          userAvatarUrl: tiktokAvatarUrl(user),
          fallbackNowIso: new Date().toISOString()
        }),
        message_id: data.common?.msgId || randomUUID()
      };

      await this.redis.xAdd('chat:raw', '*', { data: JSON.stringify(rawMessage) }, { TRIM: { strategy: 'MAXLEN', strategyModifier: '~', threshold: 100000 } });
      logger.debug('Published TikTok subscription event', {
        username,
        overlay_id: overlayId,
        sub_month: rawMessage.event_data?.sub_month
      });
    } catch (error) {
      logger.error('Failed to handle subscription event', { username, error });
    }
  }

  private async handleSuperFanJoin(username: string, overlayId: string, data: TikTokBarrageData): Promise<void> {
    try {
      this.heartbeatMonitor.recordMessage(username);

      const user = data.user;
      const rawMessage: RawChatMessage = {
        ...buildSuperFanJoinEvent(username, overlayId, tiktokUserHandle(user), user?.nickname || 'Anonymous', {
          msgId: data.common?.msgId,
          createTime: data.common?.createTime,
          avatarUrl: tiktokAvatarUrl(user),
          fallbackNowIso: new Date().toISOString()
        }),
        message_id: data.common?.msgId || randomUUID()
      };

      await this.redis.xAdd('chat:raw', '*', { data: JSON.stringify(rawMessage) }, { TRIM: { strategy: 'MAXLEN', strategyModifier: '~', threshold: 100000 } });
      logger.debug('Published TikTok super fan join event', { username, overlay_id: overlayId });
    } catch (error) {
      logger.error('Failed to handle super fan join event', { username, error });
    }
  }

  private async handleQuestion(username: string, overlayId: string, data: TikTokQuestionData): Promise<void> {
    try {
      this.heartbeatMonitor.recordMessage(username);

      const question = data.data;
      // A question frame can arrive with an empty question block; publishing
      // that would render an empty card the asker never sent.
      if (!question?.questionId && !question?.content) {
        logger.debug('Skipping empty question event', { username, overlay_id: overlayId });
        return;
      }

      const rawMessage: RawChatMessage = {
        ...buildQuestionEvent(username, overlayId, {
          msgId: data.common?.msgId,
          createTime: question.createTime,
          questionId: question.questionId,
          questionText: question.content,
          askerHandle: tiktokUserHandle(question.user),
          askerName: question.user?.nickname,
          askerAvatarUrl: tiktokAvatarUrl(question.user),
          fallbackNowIso: new Date().toISOString()
        }),
        message_id: data.common?.msgId || randomUUID()
      };

      await this.redis.xAdd('chat:raw', '*', { data: JSON.stringify(rawMessage) }, { TRIM: { strategy: 'MAXLEN', strategyModifier: '~', threshold: 100000 } });
      logger.debug('Published TikTok question event', { username, overlay_id: overlayId });
    } catch (error) {
      logger.error('Failed to handle question event', { username, error });
    }
  }

  private async handleEmoteChatMessage(username: string, overlayId: string, data: TikTokEmoteChatData): Promise<void> {
    try {
      this.heartbeatMonitor.recordMessage(username);

      const list = data.emoteList ?? [];
      if (list.length === 0) {
        return;
      }

      // Reuse the CHAT emote pipeline rather than inventing one: the text is
      // rebuilt as "[emoteId]" tokens and each token's emote serialized to the
      // emote_data tag through emote_dataTag, exactly as a native chat message
      // with embedded emotes would carry them. The normalizer then extracts
      // them from the tag into unified Emote entries with matcher positions.
      const tokens = list.map((emote) => `[${emote.emoteId || 'emote'}]`);
      const text = tokens.join(' ');
      const views: TikTokChatEmoteView[] = list.map((emote, i) => ({
        index: text.indexOf(tokens[i]),
        emote: { emoteId: emote.emoteId, image: emote.image }
      }));
      const emoteTag = emotes.emote_dataTag(text, views);

      const msgId = data.common?.msgId;
      if (this.messageDeduplicator.isDuplicate(msgId, username, text)) {
        logger.debug('Skipping duplicate emote message', { msg_id: msgId, username });
        return;
      }
      this.heartbeatMonitor.noteSilentFailureHealing(username);

      const rawMessage: RawChatMessage = {
        message_id: msgId || randomUUID(),
        platform: 'tiktok',
        channel_id: username,
        stream_id: undefined,
        user_id: tiktokUserHandle(data.user),
        username: data.user?.nickname || data.user?.displayId || 'Anonymous',
        text,
        timestamp: timestampFromCreateTime(data.common?.createTime, { fallbackNowIso: new Date().toISOString() }),
        tags: {
          overlay_id: overlayId,
          user_unique_id: data.user?.displayId || '',
          profile_picture_url: tiktokAvatarUrl(data.user),
          is_follower: (data.userIdentity?.isFollowerOfAnchor ?? false).toString(),
          is_subscriber: (data.userIdentity?.isSubscriberOfAnchor ?? false).toString(),
          badge_level: '0',
          native_msg_id: msgId || '',
          native_create_time: data.common?.createTime || '',
          ...emoteTag
        }
      };

      await this.redis.xAdd('chat:raw', '*', {
        data: JSON.stringify(rawMessage)
      }, { TRIM: { strategy: 'MAXLEN', strategyModifier: '~', threshold: 100000 } });

      logger.debug('Published TikTok emote chat message', {
        username,
        overlay_id: overlayId,
        emote_count: list.length
      });
    } catch (error) {
      logger.error('Failed to handle emote chat message', { username, error });
    }
  }

  private startLikeAggregationPublisher(): void {
    this.likeAggregationTimer = setInterval(async () => {
      const now = new Date();
      const expiredKeys: string[] = [];

      for (const [key, agg] of this.likeAggregations.entries()) {
        const windowAge = now.getTime() - agg.window_start.getTime();
        const timeSinceLastPublish = now.getTime() - agg.last_published.getTime();

        const shouldPublish =
          windowAge >= this.LIKE_AGGREGATION_WINDOW_MS || // 30s window closed
          (timeSinceLastPublish >= this.LIKE_PUBLISH_INTERVAL_MS && agg.like_count > 0); // 5s update interval

        if (shouldPublish) {
          const isWindowClosed = windowAge >= this.LIKE_AGGREGATION_WINDOW_MS;
          const isUpdate = agg.last_published.getTime() > 0; // true if not first publish

          const rawMessage: RawChatMessage = {
            message_id: agg.aggregation_id, // Keep same ID for updates
            platform: 'tiktok',
            channel_id: agg.username,
            user_id: agg.user_id,
            username: agg.user_nickname,
            text: `Sent ${agg.like_count} like${agg.like_count !== 1 ? 's' : ''}`,
            timestamp: agg.window_start.toISOString(),
            tags: {
              overlay_id: agg.overlay_id
            },
            event_type: 'like_aggregate',
            event_data: {
              aggregation_id: agg.aggregation_id,
              like_count: agg.like_count,
              window_start: agg.window_start.toISOString(),
              window_end: isWindowClosed ? now.toISOString() : null,
              is_update: isUpdate
            }
          };

          try {
            await this.redis.xAdd('chat:raw', '*', { data: JSON.stringify(rawMessage) }, { TRIM: { strategy: 'MAXLEN', strategyModifier: '~', threshold: 100000 } });

            logger.debug('Published like aggregation', {
              username: agg.username,
              user: agg.user_nickname,
              like_count: agg.like_count,
              is_update: isUpdate,
              window_closed: isWindowClosed
            });

            agg.last_published = now;

            // Remove from map if window closed
            if (isWindowClosed) {
              expiredKeys.push(key);
            }
          } catch (error) {
            logger.error('Failed to publish like aggregation', { error });
          }
        }
      }

      // Cleanup expired windows
      for (const key of expiredKeys) {
        this.likeAggregations.delete(key);
      }
    }, this.LIKE_PUBLISH_INTERVAL_MS); // Run every 5 seconds

    logger.info('Like aggregation publisher started');
  }

  private stopLikeAggregationPublisher(): void {
    if (this.likeAggregationTimer) {
      clearInterval(this.likeAggregationTimer);
      this.likeAggregationTimer = undefined;
      logger.info('Like aggregation publisher stopped');
    }
  }
  /**
   * Get channel state for a username
   */
  private getChannelState(username: string) {
    const backoffState = this.backoffManager.getState(username);
    const activeStream = this.activeStreams.get(username);
    const isConnecting = this.connectingStreams.has(username);
    const pollerTargets = this.livePoller.getTargets();
    const isInPoller = pollerTargets.some(t => t.username === username);

    let riskLevel = "low";
    let recommendedAction = "";

    if (backoffState && backoffState.currentBackoffMs > 180000) {
      // Backoff > 3 minutes
      riskLevel = "high";
      recommendedAction = "Consider reset-backoff or force retry";
    } else if (backoffState && backoffState.currentBackoffMs > 60000) {
      // Backoff > 1 minute
      riskLevel = "medium";
      recommendedAction = "Monitor for automatic recovery";
    }

    return {
      username,
      backoffState: backoffState ? {
        consecutiveOfflineChecks: backoffState.consecutiveOfflineChecks,
        consecutiveErrors: backoffState.consecutiveErrors,
        currentBackoffMs: backoffState.currentBackoffMs,
        currentBackoffMinutes: Math.round(backoffState.currentBackoffMs / 60000),
        nextCheckTime: new Date(backoffState.nextCheckTime).toISOString(),
        lastCheckTime: new Date(backoffState.lastCheckTime).toISOString(),
        lastSeenLive: backoffState.lastSeenLive ? new Date(backoffState.lastSeenLive).toISOString() : null,
      } : null,
      hasActiveConnection: activeStream?.is_connected || false,
      isConnecting,
      isInPoller,
      riskLevel,
      recommendedAction,
    };
  }

  /**
   * Get all channel states
   */
  private getAllChannelStates() {
    const usernames = new Set<string>();

    // Collect from all sources
    for (const username of this.activeStreams.keys()) {
      usernames.add(username);
    }
    for (const username of this.backoffManager.getAllUsernames()) {
      usernames.add(username);
    }
    for (const target of this.livePoller.getTargets()) {
      usernames.add(target.username);
    }

    return Array.from(usernames).map(username => this.getChannelState(username));
  }

  /**
   * Force retry for a username (reset backoff and trigger immediate check)
   */
  private forceRetry(username: string): void {
    logger.info("Manual force retry requested", { username, action: "admin_force_retry" });

    // Reset backoff
    this.backoffManager.removeState(username);

    // Add to poller if not already there
    const pollerTargets = this.livePoller.getTargets();
    const inPoller = pollerTargets.some(t => t.username === username);
    if (!inPoller) {
      // Get overlay ID from active streams or use placeholder
      const activeStream = this.activeStreams.get(username);
      const overlayId = activeStream?.overlay_id || "admin-force-retry";
      this.livePoller.addTarget(username, overlayId);
    }

    // Trigger a demand fallback poll to restore state
    this.pollDemandFallback().catch(err => {
      logger.error('Force retry demand poll failed', { error: String(err) });
    });
  }

  /**
   * Reset backoff for a specific username
   */
  private resetBackoff(username: string): void {
    logger.info("Manual backoff reset requested", { username, action: "admin_reset_backoff" });
    this.backoffManager.removeState(username);
  }

  /**
   * Reset backoff for all usernames
   */
  private resetAllBackoff(): number {
    const usernames = this.backoffManager.getAllUsernames();
    logger.warn("Manual reset ALL backoff requested", {
      action: "admin_reset_all_backoff",
      count: usernames.length,
    });

    for (const username of usernames) {
      this.backoffManager.removeState(username);
    }

    // Trigger a demand fallback poll to restore state
    this.pollDemandFallback().catch(err => {
      logger.error('Reset all backoff demand poll failed', { error: String(err) });
    });

    return usernames.length;
  }

  async stop(): Promise<void> {
    this.isShuttingDown = true;
    logger.info('Shutting down TikTok Listener Service...');

    // Stop demand safety-net interval (Phase 5)
    if (this.demandSafetyInterval) {
      clearInterval(this.demandSafetyInterval);
      this.demandSafetyInterval = null;
    }

    // Unsubscribe demand subscriber (Phase 5)
    if (this.demandSubscriber) {
      await this.demandSubscriber.unsubscribe();
      logger.info('Demand subscriber stopped');
    }

    // Release all leadership leases
    if (this.leadershipCoordinator) {
      await this.leadershipCoordinator.stop();
      logger.info('Leadership leases released');
    }

    // Stop live stream poller (only if running)
    if (this.livePollerRunning) {
      this.livePoller.stop();
      this.livePollerRunning = false;
      logger.info('Live stream poller stopped');
    }

    // Stop all heartbeat monitoring
    this.heartbeatMonitor.stopAll();
    logger.info('Heartbeat monitoring stopped');

    // Stop message deduplicator cleanup
    this.messageDeduplicator.stop();
    logger.info('Message deduplicator stopped');

    // Stop like aggregation publisher
    this.stopLikeAggregationPublisher();

    // Disconnect all streams
    for (const [username, _] of this.activeStreams.entries()) {
      await this.disconnectFromStream(username);
    }

    // Close HTTP server
    if (this.httpServer) {
      await new Promise<void>((resolve) => {
        this.httpServer!.close(() => {
          logger.info('HTTP server closed');
          resolve();
        });
      });
    }

    // Close Redis connection
    await this.redis.quit();
    logger.info('Redis connection closed');

    // Close database pool
    await this.db.end();
    logger.info('Database connection closed');

    // Shutdown OpenTelemetry tracing
    await shutdownTracing();

    logger.info('Service shutdown complete');
  }

  /**
   * Update backoff and detection metrics periodically
   * Runs every minute to emit current backoff states to Prometheus
   */
  private updateBackoffMetrics(): void {
    let stuckCount = 0;

    for (const username of this.backoffManager.getAllUsernames()) {
      const backoffState = this.backoffManager.getState(username);

      if (backoffState) {
        this.metrics.recordBackoffInterval(
          username,
          backoffState.currentBackoffMs
        );

        if (backoffState.currentBackoffMs > 180000) {
          stuckCount++;
        }
      }
    }

    this.metrics.setBackoffUsernamesStuck(stuckCount);
  }
}

// Main
export const service = new TikTokListenerService();

void service.start().catch((error) => {
  logger.error('Failed to start service', { error });
  process.exit(1);
});

// Graceful shutdown
process.on('SIGINT', async () => {
  logger.info('Received SIGINT signal');
  await service.stop();
  process.exit(0);
});

process.on('SIGTERM', async () => {
  logger.info('Received SIGTERM signal');
  await service.stop();
  process.exit(0);
});
