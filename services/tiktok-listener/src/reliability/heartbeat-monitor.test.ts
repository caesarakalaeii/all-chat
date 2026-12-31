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
 * MERCHANTABILITY or FITNESS FOR A particular purpose. See the
 * GNU Affero General Public License for more details.
 *
 * You should have received a copy of the GNU Affero General Public License
 * along with this program. If not, see <https://www.gnu.org/licenses/>.
 */

/**
 * Silent-failure contract of the heartbeat monitor.
 *
 * The monitor is the ONLY component that recovers a zombie WebSocket: a connection the
 * library still reports as CONNECTED but that has stopped delivering frames. When its
 * state probe throws — as it did for two months after the 2.4.0 connector upgrade, where
 * the old `getState()` call was gone — the catch branch returns and the zombie is never
 * reconnected. That regression is the reason this suite exists.
 *
 * The connection is replaced with a fake shaped like the connector's real 2.4.0 API
 * (`state` getter, `disconnect()`), so the suite runs offline and deterministically.
 * The `state` getter is HARDCODED in the fakes rather than discovered from the connector:
 * a future connector API change must fail these tests loudly, not silently change what
 * "connected" means.
 */

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { HeartbeatMonitor, ROOM_SILENCE_PROBE_MS } from './heartbeat-monitor.js';
import type { Logger } from '../types/logger.js';
import type { PrometheusMetrics } from '../metrics/prometheus.js';

/** Timer values chosen so one interval tick lands past the timeout. */
const INTERVAL_MS = 30_000;
const TIMEOUT_MS = 90_000;

interface FakeConnectionOptions {
  isConnected: boolean;
}

/**
 * Fake connector connection exposing the 2.4.0 surface the monitor reads.
 * `state` throws if the getter itself is misconfigured, mirroring the real class.
 */
function fakeConnection({ isConnected }: FakeConnectionOptions) {
  return {
    get state() {
      return {
        isConnected,
        isConnecting: false,
        roomId: '123',
        roomInfo: null,
        availableGifts: null
      };
    },
    disconnect: vi.fn()
  };
}

function fakeLogger() {
  const logger = {
    info: vi.fn(),
    warn: vi.fn(),
    error: vi.fn(),
    debug: vi.fn()
  } as unknown as Logger;
  return logger;
}

function fakeMetrics() {
  return {
    recordHeartbeatMessage: vi.fn(),
    recordHeartbeatTimeout: vi.fn(),
    clearMetricsForUsername: vi.fn()
  } as unknown as PrometheusMetrics;
}

describe('HeartbeatMonitor silent-failure recovery', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it('forces a disconnect when the library reports connected but no message arrived within the timeout', () => {
    const logger = fakeLogger();
    const metrics = fakeMetrics();
    const monitor = new HeartbeatMonitor(logger, metrics, INTERVAL_MS, TIMEOUT_MS);
    const connection = fakeConnection({ isConnected: true });

    monitor.start('lejoe_tiktok', connection as never);
    // No recordMessage: the stream is silent.
    vi.advanceTimersByTime(TIMEOUT_MS + INTERVAL_MS);

    expect(connection.disconnect).toHaveBeenCalledTimes(1);
    expect(metrics.recordHeartbeatTimeout).toHaveBeenCalledWith('lejoe_tiktok');
    expect(monitor.getStats().total_monitored).toBe(0);
  });

  it('does not disconnect while messages keep arriving', () => {
    const logger = fakeLogger();
    const metrics = fakeMetrics();
    const monitor = new HeartbeatMonitor(logger, metrics, INTERVAL_MS, TIMEOUT_MS);
    const connection = fakeConnection({ isConnected: true });

    monitor.start('lejoe_tiktok', connection as never);
    // Simulate a healthy stream: a message just before every check.
    vi.advanceTimersByTime(INTERVAL_MS);
    monitor.recordMessage('lejoe_tiktok');
    vi.advanceTimersByTime(INTERVAL_MS);
    monitor.recordMessage('lejoe_tiktok');
    vi.advanceTimersByTime(INTERVAL_MS);

    expect(connection.disconnect).not.toHaveBeenCalled();
    expect(monitor.getStats().total_monitored).toBe(1);
  });

  it('skips forced reconnection when the library already reports disconnected', () => {
    const logger = fakeLogger();
    const metrics = fakeMetrics();
    const monitor = new HeartbeatMonitor(logger, metrics, INTERVAL_MS, TIMEOUT_MS);
    const connection = fakeConnection({ isConnected: false });

    monitor.start('lejoe_tiktok', connection as never);
    vi.advanceTimersByTime(TIMEOUT_MS + INTERVAL_MS);

    expect(connection.disconnect).not.toHaveBeenCalled();
    expect(metrics.recordHeartbeatTimeout).not.toHaveBeenCalled();
  });

  it('treats a throwing state getter as healthy and does not disconnect', () => {
    const logger = fakeLogger();
    const metrics = fakeMetrics();
    const monitor = new HeartbeatMonitor(logger, metrics, INTERVAL_MS, TIMEOUT_MS);
    const disconnect = vi.fn();
    const connection = {
      get state() {
        throw new Error('state getter unavailable');
      },
      disconnect
    };

    monitor.start('lejoe_tiktok', connection as never);
    vi.advanceTimersByTime(TIMEOUT_MS + INTERVAL_MS);

    expect(disconnect).not.toHaveBeenCalled();
    expect(logger.warn).toHaveBeenCalledWith(
      'Failed to get connection state from library',
      expect.objectContaining({ username: 'lejoe_tiktok' })
    );
  });

  it('counts consecutive silent failures so the reconnect loop can back off', () => {
    const logger = fakeLogger();
    const metrics = fakeMetrics();
    const monitor = new HeartbeatMonitor(logger, metrics, INTERVAL_MS, TIMEOUT_MS);

    // First deaf cycle: connect, silence, forced disconnect.
    monitor.start('lejoe_tiktok', fakeConnection({ isConnected: true }) as never);
    vi.advanceTimersByTime(TIMEOUT_MS + INTERVAL_MS);
    expect(monitor.getSilentFailureStreak('lejoe_tiktok')).toBe(1);

    // Reconnect lands deaf again — streak grows.
    monitor.start('lejoe_tiktok', fakeConnection({ isConnected: true }) as never);
    vi.advanceTimersByTime(TIMEOUT_MS + INTERVAL_MS);
    expect(monitor.getSilentFailureStreak('lejoe_tiktok')).toBe(2);
  });

  it('heals the streak only on delivered messages, not on replay frames', () => {
    const logger = fakeLogger();
    const metrics = fakeMetrics();
    const monitor = new HeartbeatMonitor(logger, metrics, INTERVAL_MS, TIMEOUT_MS);

    monitor.start('lejoe_tiktok', fakeConnection({ isConnected: true }) as never);
    vi.advanceTimersByTime(TIMEOUT_MS + INTERVAL_MS);
    expect(monitor.getSilentFailureStreak('lejoe_tiktok')).toBe(1);

    // A reconnect replay burst arrives: recordMessage fires (heartbeat stays
    // alive) but nothing is delivered, so the streak must survive it.
    monitor.start('lejoe_tiktok', fakeConnection({ isConnected: true }) as never);
    monitor.recordMessage('lejoe_tiktok');
    expect(monitor.getSilentFailureStreak('lejoe_tiktok')).toBe(1);

    // One real delivered message heals it.
    monitor.noteSilentFailureHealing('lejoe_tiktok');
    expect(monitor.getSilentFailureStreak('lejoe_tiktok')).toBe(0);
  });

  it('keeps a live-but-quiet stream connected on RoomUserSeq traffic alone', () => {
    const logger = fakeLogger();
    const metrics = fakeMetrics();
    const monitor = new HeartbeatMonitor(logger, metrics, INTERVAL_MS, TIMEOUT_MS);
    const connection = fakeConnection({ isConnected: true });

    monitor.start('lejoe_tiktok', connection as never);
    // Quiet stream: no chat/gift/social/member/envelope, only periodic
    // sequence frames. Each decodedData-driven recordMessage lands just
    // before a check, as on a real low-traffic room.
    for (let i = 0; i < 5; i++) {
      vi.advanceTimersByTime(INTERVAL_MS);
      monitor.recordMessage('lejoe_tiktok');
    }

    // 5 intervals of wire liveness with zero delivered messages: alive.
    expect(connection.disconnect).not.toHaveBeenCalled();
    expect(metrics.recordHeartbeatTimeout).not.toHaveBeenCalled();
    expect(monitor.getSilentFailureStreak('lejoe_tiktok')).toBe(0);
  });

  it('still kills a connection that never decodes a frame while heartbeat replies flow', () => {
    const logger = fakeLogger();
    const metrics = fakeMetrics();
    const monitor = new HeartbeatMonitor(logger, metrics, INTERVAL_MS, TIMEOUT_MS);
    const connection = fakeConnection({ isConnected: true });

    monitor.start('lejoe_tiktok', connection as never);
    // The socket answers every heartbeat, but not even the frames TikTok
    // pushes on entering a room arrive: the deaf state (prod 2026-10-27).
    for (let i = 0; i < 5; i++) {
      vi.advanceTimersByTime(INTERVAL_MS);
      monitor.recordWireFrame('lejoe_tiktok');
    }

    expect(connection.disconnect).toHaveBeenCalledTimes(1);
    expect(metrics.recordHeartbeatTimeout).toHaveBeenCalledWith('lejoe_tiktok');
  });

  it('keeps a quiet room connected while the socket still answers heartbeats', () => {
    const logger = fakeLogger();
    const metrics = fakeMetrics();
    const monitor = new HeartbeatMonitor(logger, metrics, INTERVAL_MS, TIMEOUT_MS);
    const connection = fakeConnection({ isConnected: true });

    monitor.start('lejoe_tiktok', connection as never);
    monitor.recordMessage('lejoe_tiktok');
    // Nobody chats, joins or likes for four minutes (prod 2026-12-31: gaps
    // past 90 s are ordinary in a small room), yet TikTok answers the
    // connector's heartbeat every 10 s.
    for (let i = 0; i < 8; i++) {
      vi.advanceTimersByTime(INTERVAL_MS);
      monitor.recordWireFrame('lejoe_tiktok');
    }

    expect(connection.disconnect).not.toHaveBeenCalled();
    expect(metrics.recordHeartbeatTimeout).not.toHaveBeenCalled();
    expect(monitor.getSilentFailureStreak('lejoe_tiktok')).toBe(0);
  });

  it('kills a connection that heard its room and then lost the socket', () => {
    const logger = fakeLogger();
    const metrics = fakeMetrics();
    const monitor = new HeartbeatMonitor(logger, metrics, INTERVAL_MS, TIMEOUT_MS);
    const connection = fakeConnection({ isConnected: true });

    monitor.start('lejoe_tiktok', connection as never);
    monitor.recordMessage('lejoe_tiktok');
    // No frame of any kind, heartbeat replies included.
    vi.advanceTimersByTime(TIMEOUT_MS + INTERVAL_MS);

    expect(connection.disconnect).toHaveBeenCalledTimes(1);
    expect(monitor.getSilentFailureStreak('lejoe_tiktok')).toBe(1);
  });

  it('says how long ago a connected room last pushed a frame, and nothing for a room it does not watch', () => {
    const monitor = new HeartbeatMonitor(fakeLogger(), fakeMetrics(), INTERVAL_MS, TIMEOUT_MS);
    monitor.start('lejoe_tiktok', fakeConnection({ isConnected: true }) as never);
    // A room counts from its connect, before it has pushed anything.
    expect(monitor.secondsSinceLastMessage('lejoe_tiktok')).toBe(0);
    vi.advanceTimersByTime(20_000);
    expect(monitor.secondsSinceLastMessage('lejoe_tiktok')).toBe(20);
    monitor.recordMessage('lejoe_tiktok');
    expect(monitor.secondsSinceLastMessage('lejoe_tiktok')).toBe(0);
    expect(monitor.secondsSinceLastMessage('never_connected')).toBeUndefined();
  });
});

describe('HeartbeatMonitor room silence on a live socket', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  /** A room that was heard once and then only answers heartbeats for `ms`. */
  async function stayQuiet(monitor: HeartbeatMonitor, ms: number) {
    for (let elapsed = 0; elapsed < ms; elapsed += INTERVAL_MS) {
      await vi.advanceTimersByTimeAsync(INTERVAL_MS);
      monitor.recordWireFrame('lejoe_tiktok');
    }
  }

  it('drops a silent room whose stream has ended, without a silent-failure streak', async () => {
    const metrics = fakeMetrics();
    const isStillLive = vi.fn().mockResolvedValue(false);
    const monitor = new HeartbeatMonitor(fakeLogger(), metrics, INTERVAL_MS, TIMEOUT_MS, isStillLive);
    const connection = fakeConnection({ isConnected: true });

    monitor.start('lejoe_tiktok', connection as never);
    monitor.recordMessage('lejoe_tiktok');
    await stayQuiet(monitor, ROOM_SILENCE_PROBE_MS + INTERVAL_MS);

    expect(isStillLive).toHaveBeenCalledWith('lejoe_tiktok');
    expect(connection.disconnect).toHaveBeenCalledTimes(1);
    // An ended stream is not a failed connection: no streak, so the room
    // reconnects at once when the streamer goes live again.
    expect(monitor.getSilentFailureStreak('lejoe_tiktok')).toBe(0);
    expect(metrics.recordHeartbeatTimeout).not.toHaveBeenCalled();
  });

  it('keeps a silent room whose stream is still live and asks again one quiet stretch later', async () => {
    const isStillLive = vi.fn().mockResolvedValue(true);
    const monitor = new HeartbeatMonitor(fakeLogger(), fakeMetrics(), INTERVAL_MS, TIMEOUT_MS, isStillLive);
    const connection = fakeConnection({ isConnected: true });

    monitor.start('lejoe_tiktok', connection as never);
    monitor.recordMessage('lejoe_tiktok');
    await stayQuiet(monitor, ROOM_SILENCE_PROBE_MS + INTERVAL_MS);
    expect(isStillLive).toHaveBeenCalledTimes(1);

    await stayQuiet(monitor, ROOM_SILENCE_PROBE_MS + INTERVAL_MS);
    expect(isStillLive).toHaveBeenCalledTimes(2);
    expect(connection.disconnect).not.toHaveBeenCalled();
  });

  it('keeps the connection when the live check cannot tell', async () => {
    const isStillLive = vi.fn().mockResolvedValueOnce(undefined).mockRejectedValue(new Error('status API down'));
    const monitor = new HeartbeatMonitor(fakeLogger(), fakeMetrics(), INTERVAL_MS, TIMEOUT_MS, isStillLive);
    const connection = fakeConnection({ isConnected: true });

    monitor.start('lejoe_tiktok', connection as never);
    monitor.recordMessage('lejoe_tiktok');
    await stayQuiet(monitor, 2 * (ROOM_SILENCE_PROBE_MS + INTERVAL_MS));

    expect(isStillLive).toHaveBeenCalledTimes(2);
    expect(connection.disconnect).not.toHaveBeenCalled();
  });
});
