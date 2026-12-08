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
});
