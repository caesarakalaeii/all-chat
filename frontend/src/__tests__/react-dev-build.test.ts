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

import { describe, expect, it } from 'vitest'
import * as React from 'react'

/**
 * react/index.js picks its build from process.env.NODE_ENV, and React only
 * ships `act` in the development build. If the unit project inherits
 * NODE_ENV=production from the ambient environment — which the container image
 * this repo is developed in does set, and which frontend/.npmrc already works
 * around for installs — then every test that renders a component dies with
 * "React.act is not a function", a message that points at @testing-library
 * rather than at the environment.
 *
 * This asserts the precondition directly, so that failure is one obvious test
 * instead of ninety mystifying files.
 */
describe('the React build the unit tests load', () => {
  it('is the development build, which is the only one with act', () => {
    expect(process.env.NODE_ENV).not.toBe('production')
    expect(typeof React.act).toBe('function')
  })
})
