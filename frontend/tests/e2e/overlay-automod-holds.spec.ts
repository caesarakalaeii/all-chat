import { test, expect, type Page } from '@playwright/test'

/**
 * Twitch AutoMod holds inline on the OBS overlay (display_settings.show_automod_holds).
 *
 * The gateway only ever sends mod_action frames to sockets that proved overlay
 * ownership; this test drives the socket directly, so it checks the overlay's
 * own half of the contract: a hold renders only when the overlay's toggle is
 * on, the green check approves it through the moderation API, and the
 * resolution frame removes it.
 */

const OVERLAY_ID = 'automod-holds-e2e'
const HELD_ID = 'twitch-held-1'

const modFrame = (metadata: Record<string, unknown>) =>
  JSON.stringify({
    type: 'chat_message',
    data: {
      id: crypto.randomUUID(),
      overlay_id: OVERLAY_ID,
      platform: 'twitch',
      channel_id: 'streamer',
      channel_name: 'streamer',
      user: { id: '', username: '', display_name: '', badges: [] },
      message: { text: '', emotes: [] },
      timestamp: '2026-12-14T12:00:00.000Z',
      metadata: {},
      event: { type: 'mod_action', metadata },
    },
  })

const holdFrame = modFrame({
  action: 'automod_hold',
  target_login: 'viewer42',
  target_user_id: '42',
  held_message_id: HELD_ID,
  held_text: 'a message waiting for review',
  automod_category: 'swearing',
})

async function boot(page: Page, showHolds: boolean) {
  const sockets: Array<{ send: (s: string) => void }> = []
  await page.routeWebSocket('**/ws/overlay/**', (ws) => {
    sockets.push(ws)
    ws.send(JSON.stringify({ type: 'connected', data: { overlay_id: OVERLAY_ID } }))
  })
  await page.route(`**/api/v1/overlays/public/${OVERLAY_ID}/config`, (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        display_settings: { show_automod_holds: showHolds, disable_message_fade: true },
        visual_settings: {},
        custom_css: '',
      }),
    })
  )
  await page.route(`**/api/v1/moderation/overlays/${OVERLAY_ID}/capabilities`, (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        role: 'owner',
        is_owner: true,
        enabled: true,
        can_moderate: true,
        mod_log_granted: true,
        sources: [],
      }),
    })
  )
  const resolves: unknown[] = []
  await page.route(`**/api/v1/moderation/overlays/${OVERLAY_ID}/automod`, (route) => {
    resolves.push(route.request().postDataJSON())
    return route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: '{"status":"ok"}',
    })
  })
  await page.setViewportSize({ width: 600, height: 400 })
  await page.goto(`/overlay/${OVERLAY_ID}`)
  await expect.poll(() => sockets.length, { timeout: 15_000 }).toBeGreaterThan(0)
  return { send: (frame: string) => sockets[sockets.length - 1].send(frame), resolves }
}

test('with the toggle on, a hold shows inline and one click approves it', async ({ page }) => {
  const { send, resolves } = await boot(page, true)
  send(holdFrame)

  const row = page.locator(`[data-automod-hold="${HELD_ID}"]`)
  await expect(row).toContainText('a message waiting for review')
  await row.getByRole('button', { name: /approve/i }).click()
  await expect
    .poll(() => resolves)
    .toEqual([
      { platform: 'twitch', channel_id: 'streamer', held_message_id: HELD_ID, decision: 'approve' },
    ])

  send(
    modFrame({
      action: 'automod_resolved',
      held_message_id: HELD_ID,
      resolution: 'approved',
      resolved_by: 'streamer',
    })
  )
  await expect(row).toHaveCount(0)
})

test('with the toggle off, a hold never renders', async ({ page }) => {
  const { send } = await boot(page, false)
  send(holdFrame)
  // A chat message sent after the hold proves the frame was processed.
  send(
    JSON.stringify({
      type: 'chat_message',
      data: {
        id: 'after',
        overlay_id: OVERLAY_ID,
        platform: 'twitch',
        channel_id: 'streamer',
        channel_name: 'streamer',
        user: { id: 'u1', username: 'tester', display_name: 'Tester', badges: [] },
        message: { text: 'later message', emotes: [] },
        timestamp: '2026-12-14T12:00:01.000Z',
        metadata: {},
      },
    })
  )
  await expect(page.locator('[data-message-id="after"]')).toBeVisible()
  await expect(page.locator('[data-automod-hold]')).toHaveCount(0)
})
