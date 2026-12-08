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

import { vi } from 'vitest';
import { BackoffManager } from './livestream/backoff-manager.js';
import { LiveStreamPoller } from './livestream/poller.js';
import { TikTokStatusChecker } from './livestream/status-checker.js';
import { LeadershipCoordinator } from './coordination/leadership.js';
import type { TikTokListenerService } from './index.js';

export const noopLogger = {
  info: () => undefined,
  warn: () => undefined,
  error: () => undefined,
  debug: () => undefined
};

/**
 * A claim/release/hasLeadership stand-in mirroring the FakeClient in
 * coordination/leadership.test.ts: records releases so a test can assert the
 * guard handed the lease back before re-parking.
 */
export class FakeLeader {
  released: string[] = [];
  leases = new Set<string>();

  ensureLeadership(streamID: string): Promise<boolean> {
    this.leases.add(streamID);
    return Promise.resolve(true);
  }

  release(streamID: string): Promise<void> {
    this.leases.delete(streamID);
    this.released.push(streamID);
    return Promise.resolve();
  }

  hasLeadership(streamID: string): boolean {
    return this.leases.has(streamID);
  }
}

export interface ListenerHarness {
  service: TikTokListenerService;
  statusChecker: TikTokStatusChecker;
  backoffManager: BackoffManager;
  livePoller: LiveStreamPoller;
  leader: FakeLeader;
}

/**
 * Build a TikTokListenerService without start(), with the pieces
 * connectToStream reaches replaced by fakes.
 *
 * The dynamic import of ./index.js is the point of this helper: the module's
 * top level starts the pod (module-scope `service.start()`), and the vi.mock
 * calls in the importing test must already be registered when that module is
 * first evaluated. A static import would hoist the evaluation above the mocks.
 */
// index.ts exits at module load without these; the pod's own env supplies
// them in production and a test that never starts the pod needs only the
// ones the module scope reads.
process.env.DATABASE_PASSWORD ??= 'test';
process.env.OTEL_ENABLED ??= 'false';
// The module-scope service.start() at the bottom of index.ts runs on import;
// keep its HTTP server off the pod's real port so parallel test files do not
// collide. Its startup failure path (Redis unreachable) exits the process, so
// the Redis mock has to answer ready (below, in the test file).
process.env.PORT ??= '0';

export async function buildListenerService(): Promise<ListenerHarness> {
  const { TikTokListenerService } = await import('./index.js');
  const service = new TikTokListenerService();

  const statusChecker = service['statusChecker'] as TikTokStatusChecker;
  vi.spyOn(statusChecker, 'checkLiveStatus').mockResolvedValue({ isLive: true });

  const backoffManager = service['backoffManager'] as BackoffManager;
  const livePoller = service['livePoller'] as LiveStreamPoller;
  vi.spyOn(livePoller, 'start').mockImplementation(() => undefined);

  const leader = new FakeLeader();
  service['leadershipCoordinator'] = leader as unknown as LeadershipCoordinator;

  return { service, statusChecker, backoffManager, livePoller, leader };
}

/** Park a room far in the future, as recordBudgetRefusal would. */
export function parkRoom(h: ListenerHarness, username: string, ms = 47 * 60_000): void {
  h.backoffManager.recordBudgetRefusal(username, ms);
}
