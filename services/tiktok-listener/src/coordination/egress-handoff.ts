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
 * Hand-off of offline rooms away from a pod whose egress TikTok blocks.
 *
 * TikTok answers the live-status routes (/api-live/user/room/, the SIGI_STATE
 * page) with 403 from some node IPs for hours at a time: the pod on caesar3
 * saw 600 to 2,000 of them an hour every evening from 2026-12-12 on, while
 * the pod on caesar2 saw almost none. A blocked pod cannot tell when its
 * offline rooms go live, so it gives them to a peer that can. Connected
 * rooms stay: their WebSocket rides the signer's session, not this IP.
 *
 * The decision is pure (planHandoff); the fleet view behind it is each
 * pod's lease count, cap and blocked flag, published to Redis (FleetRegistry).
 */

import type { RedisClientType } from 'redis';

/** What one live-status check said about this pod's egress. */
export type EgressOutcome = 'ok' | 'blocked' | 'other';

/**
 * Classify a failed live-status check by its per-route errors. Blocked only
 * when every route failed with a 403 or TikTok's "you might be blocked"
 * page: a route that answered at all (user_not_found, a timeout) shows the
 * egress still reaches TikTok.
 */
export function classifyStatusFailure(routeErrors: string[]): EgressOutcome {
  if (routeErrors.length === 0) return 'other';
  const blocked = routeErrors.every((message) => /\b403\b|Forbidden|might be blocked/i.test(message));
  return blocked ? 'blocked' : 'other';
}

/** Consecutive all-routes-blocked checks before the pod counts as blocked. */
export const BLOCKED_AFTER_CONSECUTIVE = 5;

/**
 * How long a block outlasts its last all-routes-blocked check. Two of the
 * blocked pod's 5-minute probes, so a block ends on a clean stretch and not
 * on one lucky answer.
 */
export const BLOCK_HOLD_MS = 10 * 60_000;

/**
 * Whether TikTok blocks this pod's egress. A block starts after
 * BLOCKED_AFTER_CONSECUTIVE blocked checks in a row and lasts until no
 * check has been blocked for BLOCK_HOLD_MS.
 *
 * A block is rarely total: the caesar3 pod got an answer every few checks
 * for hours (week to 2026-12-31: 1,216 blocks, half of them over within a
 * minute). Ending the block on the first answer flipped the fleet's peer
 * count each time, so the healthy pods took the offline rooms, shed them
 * again a minute later and took them back, a few hundred lease handovers an
 * hour.
 */
export class EgressBlockTracker {
  private consecutive = 0;
  private blockedUntil = 0;

  record(outcome: EgressOutcome, now: number = Date.now()): void {
    this.consecutive = outcome === 'blocked' ? this.consecutive + 1 : 0;
    if (this.consecutive >= BLOCKED_AFTER_CONSECUTIVE || (outcome === 'blocked' && this.isBlocked(now))) {
      this.blockedUntil = now + BLOCK_HOLD_MS;
    }
  }

  isBlocked(now: number = Date.now()): boolean {
    return now < this.blockedUntil;
  }
}

/** One peer's state as it published it. */
export interface FleetPeer {
  leases: number;
  cap: number;
  blocked: boolean;
}

export interface HandoffPlan {
  /** Leases to release now, most releasable first. */
  release: string[];
  /** Whether this pod may claim rooms nobody holds. */
  claimNew: boolean;
}

/**
 * What a pod should give away, given its own state and its peers'.
 *
 * A blocked pod releases offline rooms only into free capacity: healthy
 * peers' cap minus their leases. A released room no healthy peer can take
 * would have no owner at all, which is worse than a pod whose checks mostly
 * 403. For the same reason a blocked pod keeps claiming unowned rooms while
 * the healthy peers are full, and claims nothing new while they have room,
 * so it does not take back what it just gave away.
 *
 * `releasable` is the caller's ranking of its offline leases.
 */
export function planHandoff(selfBlocked: boolean, peers: FleetPeer[], releasable: string[]): HandoffPlan {
  if (!selfBlocked) return { release: [], claimNew: true };
  const healthy = peers.filter((peer) => !peer.blocked);
  const headroom = healthy.reduce((sum, peer) => sum + Math.max(0, peer.cap - peer.leases), 0);
  if (headroom === 0) return { release: [], claimNew: true };
  return { release: releasable.slice(0, headroom), claimNew: false };
}

const KEY = 'tiktok:listener:fleet';
/** Outlives two 25s demand polls, so one missed publish does not drop a pod. */
const ENTRY_TTL_MS = 60_000;

/**
 * Each pod's FleetPeer as a field of one Redis hash, keyed by its pod name
 * and stamped with when it was published. A pod that stops publishing
 * (crash, shutdown, rollout) is left out once its entry is older than
 * ENTRY_TTL_MS, and the next pod to read the hash removes it.
 *
 * One hash, not a key per pod: finding per-pod keys took a SCAN of the
 * whole keyspace on every demand poll, 2,600 round trips through 259,000
 * keys (prod 2027-01-01). Each poll then registered the pod as a peer and
 * ranked its leases at least 46 s late, and a rebalance shed rooms that had
 * connected since the poll began.
 */
export class FleetRegistry {
  constructor(
    private readonly redis: RedisClientType,
    private readonly selfID: string
  ) {}

  /** Publish this pod's state and return every other live pod's. */
  async exchange(self: FleetPeer, now: number = Date.now()): Promise<FleetPeer[]> {
    await this.redis.hSet(KEY, this.selfID, JSON.stringify({ ...self, at: now }));
    const peers: FleetPeer[] = [];
    const gone: string[] = [];
    for (const [pod, value] of Object.entries(await this.redis.hGetAll(KEY))) {
      if (pod === this.selfID) continue;
      let parsed: unknown;
      try {
        parsed = JSON.parse(value);
      } catch {
        parsed = undefined; // one unreadable entry must not cost the demand poll
      }
      if (isFleetPeer(parsed) && now - parsed.at <= ENTRY_TTL_MS) {
        peers.push({ leases: parsed.leases, cap: parsed.cap, blocked: parsed.blocked });
      } else {
        gone.push(pod);
      }
    }
    if (gone.length > 0) await this.redis.hDel(KEY, gone);
    return peers;
  }
}

function isFleetPeer(value: unknown): value is FleetPeer & { at: number } {

  return (
    typeof value === 'object' &&
    value !== null &&
    'leases' in value &&
    typeof value.leases === 'number' &&
    'cap' in value &&
    typeof value.cap === 'number' &&
    'blocked' in value &&
    typeof value.blocked === 'boolean' &&
    'at' in value &&
    typeof value.at === 'number'
  );
}
