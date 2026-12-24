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

import { normalizeOverlayName } from '../overlayName'

describe('normalizeOverlayName', () => {
  it('keeps a name that needs no cleaning', () => {
    expect(normalizeOverlayName('Main overlay')).toBe('Main overlay')
  })

  it('trims the whitespace around a name', () => {
    expect(normalizeOverlayName('  New name  ')).toBe('New name')
  })

  it('leaves the spaces inside a name alone', () => {
    expect(normalizeOverlayName(' Stream   starting ')).toBe('Stream   starting')
  })

  it('rejects an empty name', () => {
    expect(normalizeOverlayName('')).toBeNull()
  })

  it('rejects a name that is only whitespace', () => {
    // The case the backend used to store: it passes a plain `!== ''` check but
    // renders as nothing wherever the overlay is listed.
    expect(normalizeOverlayName('   ')).toBeNull()
    expect(normalizeOverlayName('\t\n ')).toBeNull()
  })
})
