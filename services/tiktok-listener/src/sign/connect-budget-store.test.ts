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

import { describe, expect, it, vi } from 'vitest';
import type { RedisClientType } from 'redis';
import { RedisConnectBudgetStore } from './connect-budget-store.js';
import type { ConnectBudgetState } from './pure-node.js';

const state = (tokens: number): ConnectBudgetState => ({ tokens, at: 1_000, throttledUntil: 0, queue: [] });

/** One key of Redis: GET, and the compare-and-set the store sends through EVAL. */
function fakeRedis(initial?: string) {
  const redis = {
    value: initial,
    get: vi.fn(async () => redis.value ?? null),
    eval: vi.fn(async (_script: string, options: { arguments: string[] }) => {
      const [expected, next] = options.arguments;
      if ((redis.value ?? '') !== expected) return 0;
      redis.value = next;
      return 1;
    })
  };
  return redis;
}

function storeOn(redis: ReturnType<typeof fakeRedis>) {
  const logger = { error: vi.fn(), warn: vi.fn(), info: vi.fn(), debug: vi.fn() };
  return { store: new RedisConnectBudgetStore(redis as unknown as RedisClientType, logger), logger };
}

describe('RedisConnectBudgetStore', () => {
  it('starts from nothing and stores what the pod leaves', async () => {
    const redis = fakeRedis();
    const { store } = storeOn(redis);
    const seen: unknown[] = [];
    await store.update((shared) => {
      seen.push(shared);
      return state(7);
    });
    expect(seen).toEqual([undefined]);
    expect(JSON.parse(redis.value!)).toEqual(state(7));
  });

  it("hands the next pod the state the last one left", async () => {
    const redis = fakeRedis(JSON.stringify(state(3)));
    const { store } = storeOn(redis);
    await store.update((shared) => state(shared!.tokens - 1));
    expect(JSON.parse(redis.value!)).toEqual(state(2));
  });

  it('applies again on the fresh state when another pod wrote in between', async () => {
    const redis = fakeRedis(JSON.stringify(state(3)));
    const { store } = storeOn(redis);
    redis.get.mockImplementationOnce(async () => {
      const read = redis.value!;
      redis.value = JSON.stringify(state(1)); // another pod took two tokens after our read
      return read;
    });
    const seen: number[] = [];
    await store.update((shared) => {
      seen.push(shared!.tokens);
      return state(shared!.tokens - 1);
    });
    expect(seen).toEqual([3, 1]);
    expect(JSON.parse(redis.value!)).toEqual(state(0));
  });

  it("runs one pod's updates one after another", async () => {
    // TikTok cuts every socket at once and a pod re-dials ten rooms in the
    // same instant. Racing each other, most of those updates would lose the
    // compare-and-set until they gave up, and the burst would not be charged.
    const redis = fakeRedis(JSON.stringify(state(10)));
    const { store, logger } = storeOn(redis);
    const apply = vi.fn((shared: ConnectBudgetState | undefined) => state(shared!.tokens - 1));
    await Promise.all(Array.from({ length: 10 }, () => store.update(apply)));
    expect(apply).toHaveBeenCalledTimes(10);
    expect(JSON.parse(redis.value!)).toEqual(state(0));
    expect(logger.warn).not.toHaveBeenCalled();
  });

  it('lets the pod pace on its own copy when Redis is unreachable', async () => {
    const redis = fakeRedis();
    redis.get.mockRejectedValue(new Error('The client is closed'));
    const { store, logger } = storeOn(redis);
    const apply = vi.fn(() => state(5));
    await expect(store.update(apply)).resolves.toBeUndefined();
    expect(apply.mock.calls).toEqual([[undefined]]);
    expect(logger.warn).toHaveBeenCalledTimes(1);
  });

  it('does not apply a second time when only the write failed', async () => {
    // The pod already took its token on its own copy: taking it again
    // would charge one connect twice.
    const redis = fakeRedis(JSON.stringify(state(3)));
    redis.eval.mockRejectedValue(new Error('READONLY You can\'t write against a read only replica.'));
    const { store, logger } = storeOn(redis);
    const apply = vi.fn((shared: ConnectBudgetState | undefined) => state(shared!.tokens - 1));
    await store.update(apply);
    expect(apply).toHaveBeenCalledTimes(1);
    expect(logger.warn).toHaveBeenCalledTimes(1);
  });

  it.each([
    ['not JSON', '{'],
    ['a bucket without a token count', JSON.stringify({ at: 1, throttledUntil: 0, queue: [] })],
    ['a queue that is not a list', JSON.stringify({ tokens: 1, at: 1, throttledUntil: 0, queue: {} })],
    ['a queue entry that is not a room', JSON.stringify({ tokens: 1, at: 1, throttledUntil: 0, queue: ['room_a'] })]
  ])('starts over from the pod\'s copy when the stored state is %s', async (_label, stored) => {
    // A token count that is not a number would refuse every room on every pod.
    const redis = fakeRedis(stored);
    const { store } = storeOn(redis);
    const seen: unknown[] = [];
    await store.update((shared) => {
      seen.push(shared);
      return state(4);
    });
    expect(seen).toEqual([undefined]);
    expect(JSON.parse(redis.value!)).toEqual(state(4));
  });
});
