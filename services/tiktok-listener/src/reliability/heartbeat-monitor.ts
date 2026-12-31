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
 * Heartbeat Monitor
 *
 * Watches each TikTok WebSocket connection with two clocks:
 *
 * - the wire clock, reset by every frame, including the reply TikTok sends
 *   to the connector's 10 s heartbeat. It says the socket is alive.
 * - the room clock, reset by every frame that decodes. It says the room
 *   pushed something.
 *
 * A connection is forced to reconnect only when the library reports it
 * connected and either the wire clock passes the timeout (dead socket) or
 * nothing has decoded on it since it connected (deaf). A room that was
 * heard and then pushes nothing is a quiet room, not a failure: small rooms
 * routinely go past 90 s without a frame, and each reconnect is a sign
 * against the pod's connect budget (prod 2026-12-31: 73 such reconnects in
 * three hours refused every other room). The one thing silence on a live
 * socket can hide is a stream that ended without a close, so past
 * ROOM_SILENCE_PROBE_MS the monitor asks whether the stream is still live.
 */

import { Logger } from '../types/logger.js';
import { TikTokLiveConnection, TikTokLiveConnectionState } from 'tiktok-live-connector';
import { PrometheusMetrics } from '../metrics/prometheus.js';

/**
 * How long a heard room may push nothing over a live socket before the
 * monitor asks whether its stream has ended. The answer costs one live-status
 * request and no sign, so the only price of a short value is request volume.
 */
export const ROOM_SILENCE_PROBE_MS = 5 * 60_000;

/** True = live, false = ended, undefined = the check could not tell. */
export type StreamLiveProbe = (username: string) => Promise<boolean | undefined>;

interface MonitorState {
  username: string;
  connection: TikTokLiveConnection;
  /** Last decoded frame: the room pushed something. */
  lastMessageTime: number;
  /** Last frame of any kind, heartbeat replies included: the socket is alive. */
  lastWireTime: number;
  /** A frame has decoded on this connection, so it is not deaf. */
  heardRoom: boolean;
  /** Last time a silent room was asked whether its stream is still live. */
  lastRoomProbe: number;
  monitorInterval?: NodeJS.Timeout;
}

export class HeartbeatMonitor {
  private logger: Logger;
  private metrics: PrometheusMetrics;
  private monitors: Map<string, MonitorState> = new Map();
  // Consecutive heartbeat-forced disconnects without a delivered message in
  // between (noteSilentFailureHealing resets it). >1 means reconnecting did
  // not fix the silence, so the reconnect loop must back off instead of
  // hammering Euler every ~2 minutes per channel — the churn that kept the
  // 2026-09-14 incident wedged for a day.
  private silentFailureStreaks = new Map<string, number>();

  private readonly HEARTBEAT_INTERVAL: number;
  private readonly HEARTBEAT_TIMEOUT: number;
  private readonly isStillLive?: StreamLiveProbe;

  /**
   * @param logger Winston logger instance
   * @param metrics Prometheus metrics instance
   * @param heartbeatIntervalMs How often to check for heartbeat (default: 30s)
   * @param heartbeatTimeoutMs How long to wait before considering connection dead (default: 90s)
   * @param isStillLive Asked about a room that stays silent on a live socket; without it such a room is never dropped
   */
  constructor(
    logger: Logger,
    metrics: PrometheusMetrics,
    heartbeatIntervalMs: number = 30000,
    heartbeatTimeoutMs: number = 90000,
    isStillLive?: StreamLiveProbe
  ) {
    this.logger = logger;
    this.metrics = metrics;
    this.HEARTBEAT_INTERVAL = heartbeatIntervalMs;
    this.HEARTBEAT_TIMEOUT = heartbeatTimeoutMs;
    this.isStillLive = isStillLive;

    this.logger.info('HeartbeatMonitor initialized', {
      check_interval_ms: this.HEARTBEAT_INTERVAL,
      timeout_ms: this.HEARTBEAT_TIMEOUT
    });
  }

  /**
   * Start monitoring a connection
   *
   * @param username TikTok username
   * @param connection TikTokLiveConnection instance
   */
  start(username: string, connection: TikTokLiveConnection): void {
    // Stop any existing monitor for this username
    this.stop(username);

    const now = Date.now();

    const state: MonitorState = {
      username,
      connection,
      lastMessageTime: now,
      lastWireTime: now,
      heardRoom: false,
      lastRoomProbe: now
    };

    // Start periodic heartbeat check
    const monitorInterval = setInterval(() => {
      this.checkHeartbeat(username);
    }, this.HEARTBEAT_INTERVAL);

    state.monitorInterval = monitorInterval;
    this.monitors.set(username, state);

    // Record initial timestamp in metrics
    this.metrics.recordHeartbeatMessage(username, now);

    this.logger.info('Heartbeat monitoring started', {
      username,
      check_interval_ms: this.HEARTBEAT_INTERVAL,
      timeout_ms: this.HEARTBEAT_TIMEOUT
    });
  }

  /**
   * Record socket liveness: a frame of any kind arrived. Fed from the
   * connector's websocketData hook, which also sees TikTok's reply to each
   * 10 s heartbeat, so a healthy socket is never silent for long however
   * quiet its room is.
   */
  recordWireFrame(username: string): void {
    const state = this.monitors.get(username);
    if (state) state.lastWireTime = Date.now();
  }

  /**
   * Record room traffic: a decodable frame arrived. Fed from the
   * decodedData hook (any method), not only the five delivery handlers.
   * Also counts as socket liveness, which is all the relay fallback has:
   * its frames are replayed decoded and carry no heartbeat replies.
   * Streak healing stays stricter — it requires a delivered message.
   *
   * @param username TikTok username
   */
  recordMessage(username: string): void {
    const state = this.monitors.get(username);
    if (!state) {
      // Not monitoring this username (yet), ignore
      return;
    }

    const now = Date.now();
    state.lastMessageTime = now;
    state.lastWireTime = now;
    state.heardRoom = true;

    // Update metrics
    this.metrics.recordHeartbeatMessage(username, now);

    this.logger.debug('Heartbeat message recorded', {
      username,
      timestamp: new Date(now).toISOString()
    });
  }

  /**
   * Mark a username's silent-failure streak as healed. Called only when a
   * message is actually delivered downstream — not from recordMessage, which
   * fires on every inbound frame including reconnect replay bursts that are
   * then dropped as duplicates. A replay that never delivers must not reset
   * the streak, or a permanently deaf connection reconnects at full speed
   * forever.
   */
  noteSilentFailureHealing(username: string): void {
    this.silentFailureStreaks.delete(username);
  }

  /**
   * Stop monitoring a connection
   *
   * @param username TikTok username
   */
  stop(username: string): void {
    const state = this.monitors.get(username);
    if (!state) {
      return;
    }

    // Clear the interval
    if (state.monitorInterval) {
      clearInterval(state.monitorInterval);
    }

    // Remove from monitors
    this.monitors.delete(username);

    // Clear metrics for this username
    this.metrics.clearMetricsForUsername(username);

    this.logger.info('Heartbeat monitoring stopped', { username });
  }

  /**
   * Check heartbeat for a specific username
   *
   * @private
   */
  private checkHeartbeat(username: string): void {
    const state = this.monitors.get(username);
    if (!state) {
      this.logger.warn('Heartbeat check called for unknown username', { username });
      return;
    }

    const now = Date.now();
    const silenceDuration = now - state.lastMessageTime;
    const wireSilence = now - state.lastWireTime;

    // Dead socket, or a connection that never heard its room at all. A room
    // that was heard and went quiet on a live socket is neither.
    if (wireSilence > this.HEARTBEAT_TIMEOUT || (!state.heardRoom && silenceDuration > this.HEARTBEAT_TIMEOUT)) {
      // Check library's internal connection state before forcing reconnection
      let libraryState: TikTokLiveConnectionState;
      try {
        libraryState = state.connection.state;
      } catch (error) {
        this.logger.warn('Failed to get connection state from library', {
          username,
          error: error instanceof Error ? error.message : String(error)
        });
        // If we can't get state, assume connection is healthy and skip forced reconnection
        return;
      }

      // Only force reconnection if library thinks it's connected but we know it's not receiving data
      // This prevents unnecessary reconnections during normal disconnections or connection attempts
      if (!libraryState.isConnected) {
        this.logger.debug('Heartbeat timeout but library reports connection not established - skipping forced reconnection', {
          username,
          silence_duration_ms: silenceDuration,
          library_is_connected: libraryState.isConnected
        });
        return;
      }

      // Library thinks connection is healthy, but no messages received = silent failure
      this.logger.warn('Silent connection failure detected - forcing reconnection', {
        username,
        silence_duration_ms: silenceDuration,
        silence_duration_seconds: Math.round(silenceDuration / 1000),
        wire_silence_ms: wireSilence,
        heard_room: state.heardRoom,
        last_message_time: new Date(state.lastMessageTime).toISOString(),
        timeout_threshold_ms: this.HEARTBEAT_TIMEOUT,
        library_state: {
          is_connected: libraryState.isConnected,
          room_id: libraryState.roomId
        }
      });

      // Record timeout in metrics
      this.metrics.recordHeartbeatTimeout(username);
      this.silentFailureStreaks.set(username, (this.silentFailureStreaks.get(username) ?? 0) + 1);

      // Force disconnection to trigger reconnection flow
      try {
        state.connection.disconnect();
        this.logger.info('Connection disconnected due to silent failure', { username });
      } catch (error) {
        this.logger.error('Failed to disconnect connection on heartbeat timeout', {
          username,
          error: error instanceof Error ? error.message : String(error)
        });
      }

      // Stop monitoring (will be restarted when connection re-establishes)
      this.stop(username);
    } else if (this.isStillLive && now - Math.max(state.lastMessageTime, state.lastRoomProbe) > ROOM_SILENCE_PROBE_MS) {
      state.lastRoomProbe = now;
      void this.dropIfStreamEnded(state, this.isStillLive);
    } else {
      this.logger.debug('Heartbeat check passed', {
        username,
        silence_duration_ms: silenceDuration,
        last_message_time: new Date(state.lastMessageTime).toISOString()
      });
    }
  }

  /**
   * A heard room has pushed nothing for ROOM_SILENCE_PROBE_MS while its
   * socket stayed alive. Usually nobody is in the room; rarely the stream
   * ended and TikTok never closed the socket (5 of 362 forced disconnects in
   * the week to 2026-12-31), which would hold the connection and one of the
   * pod's stream slots forever. Only a definite "offline" drops it, and with
   * no silent-failure streak: an ended stream is not a failed connection.
   *
   * ponytail: a connection that goes deaf after hearing its room, while the
   * stream stays live, is kept. Reconnecting never healed the deaf rooms on
   * record; if that state shows up, reconnect here once the silence outlasts
   * a viewer count worth distrusting.
   */
  private async dropIfStreamEnded(state: MonitorState, isStillLive: StreamLiveProbe): Promise<void> {
    const live = await isStillLive(state.username).catch(() => undefined);
    // The connection may have ended or been replaced while the check ran.
    if (live !== false || this.monitors.get(state.username) !== state) {
      return;
    }

    this.logger.info('Stream ended without a close - disconnecting silent room', {
      username: state.username,
      silence_duration_seconds: Math.round((Date.now() - state.lastMessageTime) / 1000)
    });
    try {
      state.connection.disconnect();
    } catch (error) {
      this.logger.error('Failed to disconnect ended stream', {
        username: state.username,
        error: error instanceof Error ? error.message : String(error)
      });
    }
    this.stop(state.username);
  }

  /**
   * Seconds since this room last pushed a frame, counted from its connect
   * until it has; undefined when the room is not connected here. Read live:
   * the rebalancer ranks leases with it, and a room that connected a moment
   * ago must not look like one that never did.
   */
  secondsSinceLastMessage(username: string): number | undefined {
    const state = this.monitors.get(username);
    return state && Math.round((Date.now() - state.lastMessageTime) / 1000);
  }

  /**
   * How many silent-failure disconnects in a row this username has had without
   * a delivered message in between. 0 = last connection was healthy.
   */
  getSilentFailureStreak(username: string): number {
    return this.silentFailureStreaks.get(username) ?? 0;
  }

  /**
   * Drop a username's silent-failure streak (e.g. when its demand is removed).
   */
  clearSilentFailureStreak(username: string): void {
    this.silentFailureStreaks.delete(username);
  }

  /**
   * Get current monitor statistics
   */
  getStats() {
    const monitors = Array.from(this.monitors.values());
    const now = Date.now();

    return {
      total_monitored: monitors.length,
      usernames: monitors.map(m => ({
        username: m.username,
        last_message_seconds_ago: Math.round((now - m.lastMessageTime) / 1000),
        is_healthy: (now - m.lastMessageTime) < this.HEARTBEAT_TIMEOUT
      }))
    };
  }

  /**
   * Stop all monitors (for graceful shutdown)
   */
  stopAll(): void {
    this.logger.info('Stopping all heartbeat monitors', {
      count: this.monitors.size
    });

    for (const username of Array.from(this.monitors.keys())) {
      this.stop(username);
    }
  }
}
