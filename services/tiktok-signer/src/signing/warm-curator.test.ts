/**
 * This file is part of All-Chat.
 * Copyright (C) 2026 caesarakalaeii
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU Affero General Public License as published
 * by the Free Software Foundation, either version 3 of the License, or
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
import { WarmCurator, type Discover, type IsLive } from './warm-curator.js';
import type { ViewerPool } from './viewer.js';

/** Pool double: tab registry plus capture results per room. */
function stubbedViewer(config: {
  tabs?: string[];
  canary?: string[];
  captures?: Record<string, { wsUrl: string } | { error: string }>;
}) {
  const calls = { captures: [] as string[] };
  const tabs = new Set(config.tabs ?? []);
  return {
    calls,
    viewer: {
      hasTab: (room: string) => tabs.has(room),
      async captureRoom(room: string) {
        calls.captures.push(room);
        const outcome = config.captures?.[room];
        if (!outcome) throw new Error(`no capture configured for ${room}`);
        if ('error' in outcome) throw new Error(outcome.error);
        tabs.add(room);
        return {
          roomId: '42',
          protoBase64: 'x',
          cookieHeader: '',
          userAgent: 'u',
          proxyHost: '',
          elapsedMs: 1,
          wsUrl: outcome.wsUrl
        };
      }
    } as unknown as ViewerPool
  };
}

function curatorWith(config: {
  seed?: string[];
  canary?: string[];
  live: Record<string, boolean>;
  discovered?: string[];
  viewer: ReturnType<typeof stubbedViewer>['viewer'];
  minCover?: number;
}) {
  const isLive: IsLive = async (room) => config.live[room] ?? false;
  const discover: Discover = async () => config.discovered;
  const warmRooms = new Set(config.seed ?? []);
  const curator = new WarmCurator({
    warmRooms,
    canaryRooms: new Set(config.canary ?? []),
    viewer: config.viewer,
    isLive,
    discover,
    minCover: config.minCover
  });
  return { curator, warmRooms };
}

describe('WarmCurator', () => {
  it('nudge runs an acquisition tick now, at most once per interval', async () => {
    const { viewer, calls } = stubbedViewer({ captures: { live1: { wsUrl: 'wss://x' } } });
    const { curator, warmRooms } = curatorWith({
      seed: ['offline'],
      live: { offline: false, live1: true },
      discovered: ['live1'],
      viewer
    });
    await curator.nudge();
    expect(warmRooms.has('live1')).toBe(true);
    await curator.nudge();
    expect(calls.captures).toEqual(['live1']);
  });

  it('logs when discovery yields no eligible candidate', async () => {
    const { viewer } = stubbedViewer({});
    const lines: string[] = [];
    const curator = new WarmCurator({
      warmRooms: new Set(['offline']),
      canaryRooms: new Set(),
      viewer,
      isLive: async () => false,
      discover: async () => ['offlinecandidate'],
      logger: { info: (m) => lines.push(m), warn: (m) => lines.push(m) }
    });
    await curator.tick();
    expect(lines).toContain('warm curator found no eligible candidate');
  });

  it('does not acquire when coverage meets the floor', async () => {
    const { viewer, calls } = stubbedViewer({ tabs: ['seeda'] });
    const { curator } = curatorWith({
      seed: ['seeda'],
      live: {},
      viewer: viewer
    });
    await curator.tick();
    expect(calls.captures).toEqual([]);
  });

  it('does not count an unknown liveness answer as coverage', async () => {
    // 2026-12-15: every tab gone, a deleted seed room read as live, and the
    // curator never looked for new rooms while no warm room was live.
    const { viewer, calls } = stubbedViewer({ captures: { fresh: { wsUrl: 'wss://webcast.example/ws' } } });
    const warmRooms = new Set(['blinda', 'blindb']);
    const curator = new WarmCurator({
      warmRooms,
      canaryRooms: new Set(),
      viewer,
      isLive: async (room) => (room === 'fresh' ? true : undefined),
      discover: async () => ['fresh']
    });
    await curator.tick();
    expect(calls.captures).toEqual(['fresh']);
    expect(warmRooms.has('fresh')).toBe(true);
  });

  it('does not count a live room whose captures the breaker refuses as coverage', async () => {
    // An age-gated warm room is live per TikTok but never yields a
    // session: counted as coverage it held the floor on 2026-12-15.
    const { viewer, calls } = stubbedViewer({ captures: { fresh: { wsUrl: 'wss://webcast.example/ws' } } });
    const warmRooms = new Set(['agegateda', 'agegatedb']);
    const curator = new WarmCurator({
      warmRooms,
      canaryRooms: new Set(),
      viewer,
      isLive: async () => true,
      isRefused: (room) => room.startsWith('agegated'),
      discover: async () => ['fresh']
    });
    await curator.tick();
    expect(calls.captures).toEqual(['fresh']);
  });

  it('acquires a discovered live room via a classic capture', async () => {
    const { viewer, calls } = stubbedViewer({
      captures: { newroom: { wsUrl: 'wss://webcast.example/ws' } }
    });
    const { curator, warmRooms } = curatorWith({
      seed: ['seeda'],
      live: { seeda: false, newroom: true },
      discovered: ['newroom'],
      viewer: viewer
    });
    await curator.tick();
    expect(calls.captures).toEqual(['newroom']);
    expect(warmRooms.has('newroom')).toBe(true);
    expect(warmRooms.has('seeda')).toBe(true);
  });

  it('skips offline and canary candidates without spending captures', async () => {
    const { viewer, calls } = stubbedViewer({
      captures: { goodroom: { wsUrl: 'wss://webcast.example/ws' } }
    });
    const { curator, warmRooms } = curatorWith({
      seed: ['seeda', 'listedroom'],
      canary: ['canaryroom'],
      live: { seeda: false, listedroom: false, offroom: false, canaryroom: true, goodroom: true },
      discovered: ['offroom', 'canaryroom', 'listedroom', 'goodroom'],
      viewer: viewer
    });
    await curator.tick();
    // offroom not live, canaryroom excluded, listedroom already listed;
    // only goodroom earns a capture.
    expect(calls.captures).toEqual(['goodroom']);
    expect(warmRooms.has('goodroom')).toBe(true);
  });


  it('cooldowns a non-classic capture failure instead of retrying every cycle', async () => {
    const { viewer, calls } = stubbedViewer({
      captures: { newroom: { wsUrl: '' } }
    });
    const { curator, warmRooms } = curatorWith({
      seed: ['seeda'],
      live: { seeda: false, newroom: true },
      discovered: ['newroom'],
      viewer: viewer
    });
    await curator.tick();
    expect(warmRooms.has('newroom')).toBe(false);
    const firstCycleCaptures = calls.captures.length;
    await curator.tick();
    expect(calls.captures.length).toBe(firstCycleCaptures);
  });

  it('benches all acquisition for an hour after a capture refusal', async () => {
    const { viewer, calls } = stubbedViewer({
      captures: {
        rooma: { error: '403 Forbidden' },
        roomb: { wsUrl: 'wss://webcast.example/ws' }
      }
    });
    const { curator, warmRooms } = curatorWith({
      seed: ['seed'],
      live: { seed: false, rooma: true, roomb: true },
      discovered: ['rooma', 'roomb'],
      viewer: viewer
    });
    await curator.tick();
    // rooma refused -> bench; roomb must NOT be attempted even though it
    // is live and classic: the surface sleeps for the hour.
    expect(calls.captures).toEqual(['rooma']);
    expect(warmRooms.has('roomb')).toBe(false);
    await curator.tick();
    expect(calls.captures.length).toBe(1);
  });

  it('benches after a discovery refusal without any capture attempts', async () => {
    const { viewer, calls } = stubbedViewer({ captures: {} });
    const warmRooms = new Set(['seeda']);
    const curator = new WarmCurator({
      warmRooms,
      canaryRooms: new Set<string>(),
      viewer,
      isLive: async () => true,
      discover: async () => {
        throw new Error('HTTP 403 blocked');
      }
    });
    await curator.tick();
    expect(calls.captures).toEqual([]);
    // Benched: a later cycle must not even reach discovery's candidates.
    await curator.runAcquisitionCycle();
    expect(calls.captures).toEqual([]);
  });
});
