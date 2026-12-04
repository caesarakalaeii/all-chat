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
 * What the editor's rename control does with the text a streamer typed.
 *
 * Kept out of the page component so it can run in the `unit` vitest project,
 * which uses `environment: 'node'` and cannot render React at all.
 */

/**
 * Trim an overlay name typed by a user.
 *
 * @param input raw field value
 * @returns the trimmed name, or `null` when there is nothing left to save —
 *   the caller should then leave the overlay's current name in place. The
 *   overlay-manager refuses a blank name with 400, so this only saves the
 *   round trip; it is not the only guard.
 */
export function normalizeOverlayName(input: string): string | null {
  const trimmed = input.trim()
  return trimmed === '' ? null : trimmed
}
