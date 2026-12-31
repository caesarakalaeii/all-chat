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
 * The fleet's connect bucket in Redis (ADR-0097): one JSON value, changed
 * by read, apply, compare-and-set.
 *
 * The bucket's arithmetic stays in PureNodeSigner, where it is unit-tested
 * against a clock; Redis only has to make "nobody wrote in between" true.
 * The fleet connects a few dozen times an hour, so a lost race is rare
 * outside the moments TikTok cuts every socket at once, and a retry is two
 * round trips.
 */

import type { RedisClientType } from 'redis';
import type { Logger } from '../types/logger.js';
import type { ConnectBudgetState, ConnectBudgetStore } from './pure-node.js';

const KEY = 'tiktok:listener:connect-budget';
/** A bucket nobody touched for a day is full again; let Redis forget it. */
const TTL_SECONDS = 86_400;
/**
 * A pod's own updates run one at a time, so only other pods can win the
 * race: with three of them re-dialling at once an update loses about two
 * rounds in three, and twenty in a row is a 1-in-3,000 event.
 */
const MAX_ATTEMPTS = 20;
/** Store ARGV[2] only if the value is still ARGV[1] ('' = no value). */
const COMPARE_AND_SET =
  "if (redis.call('GET', KEYS[1]) or '') == ARGV[1] then redis.call('SET', KEYS[1], ARGV[2], 'EX', ARGV[3]) return 1 end return 0";

/**
 * Stored state is another process's output: anything but a well-formed
 * bucket is treated as no state. A token count that is not a number would
 * compare false forever and refuse every room on every pod.
 */
function parseState(raw: string): ConnectBudgetState | undefined {
  let parsed: Partial<ConnectBudgetState>;
  try {
    parsed = JSON.parse(raw) as Partial<ConnectBudgetState>;
  } catch {
    return undefined;
  }
  const wellFormed =
    typeof parsed === 'object' &&
    parsed !== null &&
    Number.isFinite(parsed.tokens) &&
    Number.isFinite(parsed.at) &&
    Number.isFinite(parsed.throttledUntil) &&
    Array.isArray(parsed.queue) &&
    parsed.queue.every(
      (entry) => Array.isArray(entry) && typeof entry[0] === 'string' && Number.isFinite(entry[1]?.readyAt)
    );
  return wellFormed ? (parsed as ConnectBudgetState) : undefined;
}

export class RedisConnectBudgetStore implements ConnectBudgetStore {
  /** The pod's updates, in the order they were asked for. */
  private last: Promise<void> = Promise.resolve();

  constructor(
    private readonly redis: RedisClientType,
    private readonly logger: Logger
  ) {}

  /**
   * Never rejects. When Redis answers with an error, or the value keeps
   * changing under us, the pod paces on its own copy of the bucket: a pod
   * that stopped connecting would turn a Redis fault into a TikTok outage.
   * That copy is charged with this pod's connects only, so until Redis
   * answers again the fleet can dial faster than the configured rate.
   *
   * While the client is reconnecting it queues commands, so during a Redis
   * outage a connect waits here, like every other Redis call in the pod.
   */
  update(apply: (shared: ConnectBudgetState | undefined) => ConnectBudgetState): Promise<void> {
    this.last = this.last.then(() => this.updateInTurn(apply));
    return this.last;
  }

  private async updateInTurn(apply: (shared: ConnectBudgetState | undefined) => ConnectBudgetState): Promise<void> {
    let applied = false;
    try {
      for (let attempt = 0; attempt < MAX_ATTEMPTS; attempt++) {
        const raw = (await this.redis.get(KEY)) ?? '';
        const next = apply(raw ? parseState(raw) : undefined);
        applied = true;
        const stored = await this.redis.eval(COMPARE_AND_SET, {
          keys: [KEY],
          arguments: [raw, JSON.stringify(next), String(TTL_SECONDS)]
        });
        if (stored === 1) return;
      }
      throw new Error(`lost the compare-and-set ${MAX_ATTEMPTS} times`);
    } catch (error) {
      this.logger.warn('Connect budget fleet state unavailable, pacing on this pod only', {
        error: error instanceof Error ? error.message : String(error)
      });
      if (!applied) apply(undefined);
    }
  }
}
