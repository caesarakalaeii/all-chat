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

import { describe, expect, it, vi } from 'vitest';
import { buildListenerService, parkRoom, type ListenerHarness } from './harness.js';

/**
 * Wiring tests for the connect guard in index.ts.
 *
 * connectDisposition (its pure decision, unit-tested in
 * reliability/connection-decisions.test.ts) is only a claim until the call
 * site honours it. These tests run connectToStream on the real
 * TikTokListenerService — the class is constructed without start(), and its
 * network side is mocked — so deleting the guard, inlining the condition or
 * dropping the lease release fails here instead of silently re-dialling
 * parked rooms into the signer's budget (prod 2026-11-18, alfonsooc0304).
 */

vi.mock('redis', () => {
  const client = {
    connect: vi.fn(async () => undefined),
    on: vi.fn(() => undefined),
    isReady: true,
    xAdd: vi.fn(async () => undefined),
    publish: vi.fn(async () => 0),
    duplicate: vi.fn(() => client),
    quit: vi.fn(async () => undefined)
  };
  return { createClient: vi.fn(() => client) };
});

vi.mock('./demand/subscriber.js', () => ({
  DemandSubscriber: class {
    constructor(
      _redis: unknown,
      _onDemand: unknown,
      _logger: unknown
    ) {}
    subscribe = vi.fn(async () => undefined);
  }
}));

vi.mock('pg', () => ({
  Pool: class {
    query = vi.fn(async () => ({ rows: [] }));
    end = vi.fn(async () => undefined);
  }
}));

vi.mock('undici', () => ({
  request: vi.fn(async () => ({
    statusCode: 200,
    headers: {},
    body: { text: async () => JSON.stringify({}) }
  }))
}));

vi.mock('axios', () => {
  const inst = {
    get: vi.fn(async () => ({ data: {}, status: 200 })),
    post: vi.fn(async () => ({ data: {}, status: 200 })),
    put: vi.fn(async () => ({ data: {}, status: 200 })),
    interceptors: { request: { use: vi.fn() }, response: { use: vi.fn() } }
  };
  const axios = Object.assign(vi.fn(() => inst), {
    create: vi.fn(() => inst),
    get: inst.get,
    post: inst.post,
    isAxiosError: (e: unknown) => e instanceof Error
  });
  return { default: axios };
});

vi.mock('tiktok-live-connector', () => ({
  RouteConfig: {},
  RoomIdRouteConfig: {},
  IsLiveRouteConfig: {},
  SignConfig: { fetchSignedWebSocketFromProvider: vi.fn() },
  TikTokLiveConnection: class {
    on = vi.fn();
    connect = vi.fn(async () => undefined);
  },
  WebcastEvent: new Proxy({}, { get: (_t, p) => p }),
  userAgentToDevicePreset: vi.fn(() => ({}))
}));

describe('connectToStream guard wiring', () => {
  it('a parked room is not dialled: no live status check, no connector', async () => {
    const h = await buildListenerService();
    parkRoom(h, 'parked_room');
    await h.service.connectToStream('parked_room', 'overlay-1');
    expect(h.statusChecker.checkLiveStatus).not.toHaveBeenCalled();
  });

  it('a parked room keeps its lease released and is re-parked in the poller', async () => {
    const h: ListenerHarness = await buildListenerService();
    parkRoom(h, 'parked_room');
    await h.service.connectToStream('parked_room', 'overlay-1');
    expect(h.leader.released).toEqual(['parked_room']);
    expect(h.livePoller.isTargetActive('parked_room')).toBe(true);
    expect(h.service['activeStreams'].has('parked_room')).toBe(false);
    expect(h.service['connectingStreams'].has('parked_room')).toBe(false);
  });

  it('an unparked demanded room is dialled: live status runs and the connector opens', async () => {
    const h = await buildListenerService();
    h.service['demandedUsernames'].add('fresh_room');
    await h.service.connectToStream('fresh_room', 'overlay-1');
    expect(h.statusChecker.checkLiveStatus).toHaveBeenCalledWith('fresh_room');
    expect(h.service['activeStreams'].has('fresh_room')).toBe(true);
  });

  it('every socket frame, heartbeat replies included, counts as wire liveness for its room', async () => {
    const h = await buildListenerService();
    h.service['demandedUsernames'].add('fresh_room');
    await h.service.connectToStream('fresh_room', 'overlay-1');

    const monitor = h.service['heartbeatMonitor'];
    const recordWireFrame = vi.spyOn(monitor, 'recordWireFrame');
    const connection = h.service['activeStreams'].get('fresh_room')!.connection as unknown as {
      on: { mock: { calls: [string, () => void][] } };
    };
    const onFrame = connection.on.mock.calls.find(([event]) => event === 'websocketData');
    onFrame![1]();

    expect(recordWireFrame).toHaveBeenCalledWith('fresh_room');
  });
});

describe('rebalance ranking wiring', () => {
  it('ranks a room by its state when the rebalancer asks, not by its state when the poll began', async () => {
    // Prod 2027-01-01: the first pod of a rollout connected 17 rooms, and
    // its next rebalance shed 9 of them seconds later as "never connected".
    // The ranking read a snapshot taken before the poll's slow awaits.
    const h = await buildListenerService();
    h.service['demandedUsernames'].add('fresh_room');
    h.service['sourceManagerClient'] = {
      getDemand: vi.fn(async () => [
        { source_id: 's1', channel_id: 'fresh_room', platform: 'tiktok', overlay_id: 'overlay-1' }
      ])
    } as never;
    // The room connects while the poll is still exchanging fleet state.
    h.service['fleetRegistry'] = {
      exchange: vi.fn(async () => {
        await h.service.connectToStream('fresh_room', 'overlay-1');
        const connection = h.service['activeStreams'].get('fresh_room')!.connection as unknown as {
          on: { mock: { calls: [string, (state: object) => void][] } };
        };
        connection.on.mock.calls.find(([event]) => event === 'connected')![1]({ roomId: '1' });
        return [];
      })
    } as never;
    let ranked: number | undefined;
    Object.assign(h.leader, {
      getLeaseCount: () => 1,
      rebalance: vi.fn(async (_total: number, _cap: number, secondsSinceLastMessage: (room: string) => number | undefined) => {
        ranked = secondsSinceLastMessage('fresh_room');
        return [];
      })
    });

    await h.service['pollDemandFallback']();

    expect(h.service['activeStreams'].has('fresh_room')).toBe(true);
    expect(ranked).toBeTypeOf('number');
  });

  it('ranks a room that is mid-handshake as fresh: its connect token is already spent', async () => {
    const h = await buildListenerService();
    h.service['connectingStreams'].add('dialling_room');
    expect(h.service['secondsSinceLastMessage']('dialling_room')).toBe(0);
    expect(h.service['secondsSinceLastMessage']('offline_room')).toBeUndefined();
  });
});

describe('silent-room live probe wiring', () => {
  it('reports offline only on a definite answer: a failed check is "cannot tell"', async () => {
    const h = await buildListenerService();
    const isStillLive = h.service['heartbeatMonitor']['isStillLive']!;
    const check = vi.mocked(h.statusChecker.checkLiveStatus);

    check.mockResolvedValueOnce({ isLive: true });
    expect(await isStillLive('quiet_room')).toBe(true);

    check.mockResolvedValueOnce({ isLive: false });
    expect(await isStillLive('quiet_room')).toBe(false);

    // A blocked egress or a TikTok API error must never drop a live room.
    check.mockResolvedValueOnce({ isLive: false, error: new Error('status API 403') });
    expect(await isStillLive('quiet_room')).toBeUndefined();
  });
});
