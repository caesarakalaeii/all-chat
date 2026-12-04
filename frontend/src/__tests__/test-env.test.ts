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
 * The runner's own NODE_ENV, which decides which React build gets loaded.
 *
 * React picks its development or production build by reading
 * `process.env.NODE_ENV` at import time, and the production build omits
 * `React.act`. @testing-library/react calls `act` on every render and cleanup,
 * so under NODE_ENV=production every component test in this repo dies on
 * "React.act is not a function" — not on anything the test asserts.
 *
 * The acceptance gates and the nix devShell both export NODE_ENV=production
 * (see frontend/.npmrc, which exists so `npm ci` survives the same thing), so
 * this is not hypothetical. Vitest's `test.env` pins the value for the run
 * regardless of what the surrounding shell exports.
 */

import { describe, expect, it } from 'vitest'

describe('vitest runner environment', () => {
  it('runs with NODE_ENV=test so React exposes act to the testing library', () => {
    expect(process.env.NODE_ENV).toBe('test')
  })
})
