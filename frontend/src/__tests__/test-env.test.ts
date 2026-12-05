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

// Guards the `env: { NODE_ENV: 'test' }` pin in vitest.config.ts, which has the
// reasoning: a production NODE_ENV loads a React build with no `React.act` and
// fails every component test in the repo before it asserts anything.

import { describe, expect, it } from 'vitest'

describe('vitest runner environment', () => {
  it('runs with NODE_ENV=test so React exposes act to the testing library', () => {
    expect(process.env.NODE_ENV).toBe('test')
  })
})
