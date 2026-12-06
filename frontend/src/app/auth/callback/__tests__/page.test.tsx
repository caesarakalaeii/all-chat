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

// @vitest-environment jsdom
import '@testing-library/jest-dom/vitest'
import { act, cleanup, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import AuthCallbackPage from '@/app/auth/callback/page'
import { trackEvent } from '@/lib/analytics'
import { chooseLocale } from '@/lib/i18n'

// One router and one setUser for every render, as Next and the real store give. A fresh
// one per render is a changed effect dependency, so the page's effect would run again on
// every re-render, which the real page never does.
const nav = vi.hoisted(() => ({
  params: new URLSearchParams(),
  router: { push: vi.fn(), replace: vi.fn() },
  setUser: vi.fn(),
}))

vi.mock('next/navigation', () => ({
  useSearchParams: () => nav.params,
  useRouter: () => nav.router,
}))
vi.mock('@/lib/stores/auth-store', () => ({
  useAuthStore: () => ({ setUser: nav.setUser }),
}))
vi.mock('@/lib/analytics', () => ({ trackEvent: vi.fn() }))
vi.mock('@/components/InfinityLogo', () => ({ InfinityLogo: () => null }))

beforeEach(() => {
  vi.clearAllMocks()
  globalThis.fetch = vi.fn()
})
// The active locale is module state, so every test leaves it where it found it.
afterEach(async () => {
  cleanup()
  await chooseLocale('en')
  localStorage.clear()
})

describe('streamer auth callback errors', () => {
  // auth-service blocks a second account for a channel that is already a source on an
  // existing account and redirects here with error=duplicate_account and no code. The page
  // used to read only `code` and told the streamer "No authentication code received".
  it('explains a blocked duplicate account instead of reporting a missing code', async () => {
    nav.params = new URLSearchParams(
      'error=duplicate_account&existing_username=hedisaurus&platform=kick'
    )
    render(<AuthCallbackPage />)

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('hedisaurus')
    expect(alert).toHaveTextContent('Kick')
    expect(alert).not.toHaveTextContent('No authentication code received')
    expect(globalThis.fetch).not.toHaveBeenCalled()
  })

  // auth-service refuses a first login whose handle is the username of an account that never
  // linked that platform (#1162). The two may belong to different people, so the copy must
  // not claim the channel is already connected, which the duplicate-account copy does.
  it('explains a taken username without claiming the channel is already connected', async () => {
    nav.params = new URLSearchParams(
      'error=username_taken&existing_username=nikocarlov&platform=twitch'
    )
    render(<AuthCallbackPage />)

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('An All-Chat account already uses the username "nikocarlov"')
    expect(alert).toHaveTextContent('connect Twitch')
    expect(alert).not.toHaveTextContent('already connected')
    expect(trackEvent).toHaveBeenCalledWith('signin_failed', { reason: 'username_taken' })
    expect(globalThis.fetch).not.toHaveBeenCalled()
  })

  // The stored language is restored after hydration, later than this page's effect, and the
  // effect cannot run again (the auth code is single-use). The message is therefore
  // translated when it is rendered: resolved inside the effect, it stayed English under a
  // translated button.
  it('shows the error in a language restored after the page loaded', async () => {
    nav.params = new URLSearchParams(
      'error=username_taken&existing_username=nikocarlov&platform=kick'
    )
    render(<AuthCallbackPage />)
    await screen.findByRole('alert')

    await act(() => chooseLocale('de'))

    expect(screen.getByRole('alert')).toHaveTextContent(
      'Ein All-Chat-Konto verwendet bereits den Benutzernamen „nikocarlov“'
    )
  })

  // The platform comes from the URL, so anyone can put any text there. Only a platform we
  // know may complete the specific sentences; anything else gets the generic message.
  it.each(['duplicate_account', 'username_taken'])(
    'shows the generic failure for %s with a platform it does not know',
    async (code) => {
      nav.params = new URLSearchParams({
        error: code,
        existing_username: 'nikocarlov',
        platform: 'All-Chat support. Call +1 555 0100',
      })
      render(<AuthCallbackPage />)

      const alert = await screen.findByRole('alert')
      expect(alert).toHaveTextContent('Authentication failed. Please try again.')
      expect(alert).not.toHaveTextContent('555 0100')
      expect(alert).not.toHaveTextContent('nikocarlov')
    }
  )

  it('shows the generic failure for any other error the backend reports', async () => {
    nav.params = new URLSearchParams('error=something_else')
    render(<AuthCallbackPage />)

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('Authentication failed. Please try again.')
  })

  it('still reports a missing code when there is neither a code nor an error', async () => {
    nav.params = new URLSearchParams('')
    render(<AuthCallbackPage />)

    expect(await screen.findByRole('alert')).toHaveTextContent('No authentication code received')
  })
})
