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

import { describe, expect, it } from 'vitest';
import type { RedisClientType } from 'redis';
import {
  BLOCK_HOLD_MS,
  BLOCKED_AFTER_CONSECUTIVE,
  classifyStatusFailure,
  EgressBlockTracker,
  FleetRegistry,
  planHandoff
} from './egress-handoff.js';

// Route errors as the caesar3 pod logged them on 2026-12-15 (URLs trimmed).
const HTML_BLOCKED = '[fetchRoomInfoHtmlRoute] Failed to extract the SIGI_STATE HTML tag, you might be blocked by TikTok.';
const API_403 = 'Request failed with status code 403 (Forbidden): GET https://www.tiktok.com/api-live/user/room/?aid=1988';
const API_NOT_FOUND = '[fetchRoomInfoApiLiveRoute] API Error 19881007 (user_not_found)';

describe('classifyStatusFailure', () => {
  it('reads every route refusing this egress as blocked', () => {
    expect(classifyStatusFailure([HTML_BLOCKED, API_403])).toBe('blocked');
  });

  it('does not read a route that answered as blocked', () => {
    // The API route reached TikTok and said the handle does not exist.
    expect(classifyStatusFailure([HTML_BLOCKED, API_NOT_FOUND])).toBe('other');
    expect(classifyStatusFailure([])).toBe('other');
  });
});

describe('EgressBlockTracker', () => {
  const enterBlock = (tracker: EgressBlockTracker, now: number) => {
    for (let i = 0; i < BLOCKED_AFTER_CONSECUTIVE; i++) tracker.record('blocked', now);
  };

  it('blocks only after consecutive blocked checks', () => {
    const tracker = new EgressBlockTracker();
    for (let i = 0; i < BLOCKED_AFTER_CONSECUTIVE - 1; i++) tracker.record('blocked', 0);
    expect(tracker.isBlocked(0)).toBe(false);
    tracker.record('blocked', 0);
    expect(tracker.isBlocked(0)).toBe(true);
  });

  it('does not block on 403s interleaved with answers', () => {
    const tracker = new EgressBlockTracker();
    for (let i = 0; i < 3 * BLOCKED_AFTER_CONSECUTIVE; i++) tracker.record(i % 2 === 0 ? 'blocked' : 'ok', 0);
    expect(tracker.isBlocked(0)).toBe(false);
  });

  it('stays blocked through checks that reach TikTok in between blocked ones', () => {
    const tracker = new EgressBlockTracker();
    enterBlock(tracker, 0);
    // The caesar3 pattern: an answer, then a 403, never five 403s in a row.
    for (let minute = 1; minute <= 60; minute++) {
      tracker.record(minute % 2 === 0 ? 'blocked' : 'ok', minute * 60_000);
      expect(tracker.isBlocked(minute * 60_000)).toBe(true);
    }
  });

  it('clears once no check has been blocked for the hold period', () => {
    const tracker = new EgressBlockTracker();
    enterBlock(tracker, 0);
    tracker.record('ok', BLOCK_HOLD_MS - 1);
    expect(tracker.isBlocked(BLOCK_HOLD_MS - 1)).toBe(true);
    expect(tracker.isBlocked(BLOCK_HOLD_MS)).toBe(false);
  });

  it('needs the full streak again after it cleared', () => {
    const tracker = new EgressBlockTracker();
    enterBlock(tracker, 0);
    tracker.record('ok', BLOCK_HOLD_MS);
    tracker.record('blocked', BLOCK_HOLD_MS + 1);
    expect(tracker.isBlocked(BLOCK_HOLD_MS + 1)).toBe(false);
  });
});

describe('planHandoff', () => {
  const offline = ['a', 'b', 'c', 'd'];

  it('keeps everything and claims normally while not blocked', () => {
    expect(planHandoff(false, [{ leases: 0, cap: 40, blocked: false }], offline)).toEqual({ release: [], claimNew: true });
  });

  it('releases only into the free capacity of healthy peers', () => {
    const plan = planHandoff(
      true,
      [
        { leases: 38, cap: 40, blocked: false },
        { leases: 39, cap: 40, blocked: false },
        { leases: 0, cap: 40, blocked: true }
      ],
      offline
    );
    // 2 + 1 free slots: a fourth room would have no owner at all.
    expect(plan).toEqual({ release: ['a', 'b', 'c'], claimNew: false });
  });

  it('keeps its rooms and keeps claiming when every healthy peer is full', () => {
    // 2026-12-15: 113 rooms against 2 x 40 leases. Handing off then orphans
    // rooms that a mostly-403ing pod still catches some of the time.
    expect(planHandoff(true, [{ leases: 40, cap: 40, blocked: false }], offline)).toEqual({ release: [], claimNew: true });
  });

  it('keeps its rooms when every peer is blocked too', () => {
    expect(planHandoff(true, [{ leases: 0, cap: 40, blocked: true }], offline)).toEqual({ release: [], claimNew: true });
    expect(planHandoff(true, [], offline)).toEqual({ release: [], claimNew: true });
  });
});

describe('FleetRegistry', () => {
  function fakeRedis(entries: Record<string, string>) {
    const writes: Array<{ key: string; value: string; ttl: number | undefined }> = [];
    const redis = {
      async set(key: string, value: string, options?: { EX?: number }) {
        writes.push({ key, value, ttl: options?.EX });
        entries[key] = value;
        return 'OK';
      },
      async *scanIterator() {
        yield* Object.keys(entries);
      },
      async mGet(keys: string[]) {
        return keys.map((key) => entries[key] ?? null);
      }
    };
    return { redis: redis as unknown as RedisClientType, writes };
  }

  it('publishes its own state with a TTL and returns only the other pods', async () => {
    const { redis, writes } = fakeRedis({
      'tiktok:listener:fleet:peer': JSON.stringify({ leases: 40, cap: 40, blocked: false })
    });
    const peers = await new FleetRegistry(redis, 'self').exchange({ leases: 12, cap: 40, blocked: true });
    expect(writes).toEqual([
      { key: 'tiktok:listener:fleet:self', value: JSON.stringify({ leases: 12, cap: 40, blocked: true }), ttl: 60 }
    ]);
    expect(peers).toEqual([{ leases: 40, cap: 40, blocked: false }]);
  });

  it('skips unreadable entries instead of failing the exchange', async () => {
    const { redis } = fakeRedis({
      'tiktok:listener:fleet:garbled': '{not json',
      'tiktok:listener:fleet:old-shape': JSON.stringify({ leases: '3' }),
      'tiktok:listener:fleet:peer': JSON.stringify({ leases: 1, cap: 40, blocked: false })
    });
    expect(await new FleetRegistry(redis, 'self').exchange({ leases: 0, cap: 40, blocked: false })).toEqual([
      { leases: 1, cap: 40, blocked: false }
    ]);
  });
});
