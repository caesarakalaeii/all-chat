import { test, expect, type Page } from '@playwright/test'

/**
 * Overall size (`visual_settings.overlayScale`) on the REAL live overlay.
 *
 * The setting zooms the whole feed, so text, avatars, badges and spacing grow
 * together. What a streamer needs from it on a large browser source: the text
 * really is bigger, and the feed still sits on the edge it is anchored to, with
 * the newest message on screen rather than pushed past the viewport.
 */

const OVERLAY_ID = 'overlay-scale-e2e'
const VIEWPORT = { width: 600, height: 400 }

const chatFrame = (id: string, text: string) =>
  JSON.stringify({
    type: 'chat_message',
    data: {
      id,
      overlay_id: OVERLAY_ID,
      platform: 'kick',
      channel_id: 'c1',
      channel_name: 'chan',
      user: { id: 'u1', username: 'tester', display_name: 'Tester', badges: [] },
      message: { text, emotes: [] },
      timestamp: '2026-08-19T12:00:00.000Z',
      metadata: {},
    },
  })

async function boot(page: Page, anchor: 'top' | 'bottom', overlayScale?: string) {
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
        display_settings: { feed_anchor: anchor, disable_message_fade: true, max_messages: 50 },
        visual_settings: { messageAnimation: 'none', ...(overlayScale && { overlayScale }) },
        custom_css: '',
      }),
    })
  )
  await page.setViewportSize(VIEWPORT)
  await page.goto(`/overlay/${OVERLAY_ID}`)
  await expect.poll(() => sockets.length, { timeout: 15_000 }).toBeGreaterThan(0)
  await expect(page.locator('[data-feed-anchor]')).toHaveAttribute('data-feed-anchor', anchor)

  return async (id: string, text: string) => {
    sockets[sockets.length - 1].send(chatFrame(id, text))
    await expect(page.locator(`[data-message-id="${id}"]`)).toBeVisible()
  }
}

/** Rendered height of one line of message text, zoom included. */
const textHeight = (page: Page, id: string) =>
  page
    .locator(`[data-message-id="${id}"] .break-words`)
    .evaluate((el) => el.getBoundingClientRect().height)

/** Where the newest row sits in the viewport. */
const rowBox = (page: Page, id: string) =>
  page
    .locator(`[data-message-id="${id}"]`)
    .evaluate((el) => {
      const { top, bottom } = el.getBoundingClientRect()
      return { top, bottom }
    })

test('overall size makes the message text proportionally larger', async ({ page }) => {
  const sendPlain = await boot(page, 'top')
  await sendPlain('m1', 'hello')
  const plain = await textHeight(page, 'm1')

  const sendScaled = await boot(page, 'top', '2')
  await sendScaled('m1', 'hello')
  const scaled = await textHeight(page, 'm1')

  expect(scaled / plain).toBeCloseTo(2, 1)
})

for (const anchor of ['top', 'bottom'] as const) {
  test(`a scaled ${anchor}-anchored feed keeps the newest message on screen`, async ({ page }) => {
    const send = await boot(page, anchor, '2')
    // Enough rows at 2x to overflow a 400px-tall source several times over.
    for (let i = 1; i <= 12; i++) await send(`m${i}`, `message number ${i}`)

    await expect
      .poll(async () => (await rowBox(page, 'm12')).bottom, { timeout: 5000 })
      .toBeLessThanOrEqual(VIEWPORT.height)
    const newest = await rowBox(page, 'm12')
    expect(newest.top).toBeGreaterThanOrEqual(0)
    // Anchored to the bottom edge (less the wrapper's 16px padding), not floating.
    expect(newest.bottom).toBeGreaterThan(VIEWPORT.height - 40)
  })
}
