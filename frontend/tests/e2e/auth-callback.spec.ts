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

import { expect, test } from '@playwright/test'

// auth-service refuses a first login whose handle is another account's username
// and redirects to the callback page (#1162). The OAuth legs before that need
// live Twitch and Kick, so this covers the part a browser reaches without them:
// the page turning that redirect into the explanation, without asking the
// backend for a session.
test('the callback page explains a taken username', async ({ page }) => {
  const apiCalls: string[] = []
  await page.route('**/api/v1/**', (route) => {
    apiCalls.push(route.request().url())
    return route.fulfill({ status: 404, contentType: 'application/json', body: '{}' })
  })

  await page.goto(
    '/auth/callback?error=username_taken&existing_username=nikocarlov&platform=twitch'
  )

  // Next's route announcer is an alert too, so pick the one carrying the copy.
  const alert = page.getByRole('alert').filter({ hasText: 'nikocarlov' })
  await expect(alert).toContainText('An All-Chat account already uses the username "nikocarlov"')
  await expect(alert).toContainText('connect Twitch')
  await expect(alert.getByRole('link', { name: 'Return to Home' })).toBeVisible()
  expect(apiCalls.filter((url) => url.includes('/auth/exchange'))).toEqual([])
})
