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
import { render, screen, cleanup, fireEvent } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ChatPanel } from '@/components/overlay/ChatPanel'
import { DEFAULT_VIEW_PREFS } from '@/app/overlay/[id]/view/viewPrefs'
import type { ModEntryData, ViewItem } from '@/lib/utils/overlayViewModel'

// jsdom may lack window.matchMedia; useReducedMotion (mounted via
// MessageAttachments in every row) calls it. Static non-matching stub.
if (typeof window.matchMedia !== 'function') {
  window.matchMedia = (query: string) =>
    ({
      matches: false,
      media: query,
      addEventListener: () => {},
      removeEventListener: () => {},
    }) as unknown as MediaQueryList
}

afterEach(() => cleanup())

function item(
  id: string,
  text: string,
  mod?: ViewItem['_moderated'],
  user?: { id: string; username: string }
): ViewItem {
  return {
    id,
    overlay_id: 'o1',
    platform: 'twitch',
    channel_id: 'c1',
    channel_name: 'chan',
    user: user
      ? { ...user, display_name: user.username, badges: [] }
      : { id: `u-${id}`, username: text + 'er', display_name: text + 'er', badges: [] },
    message: { text, emotes: [] },
    timestamp: '2026-05-31T10:00:00.000Z',
    metadata: {},
    _moderated: mod,
  }
}

/** Make the panel's scroll container report a viewport at `scrollTop`, then scroll. */
function scrollTo(container: HTMLElement, scrollTop: number) {
  const el = container.querySelector('.overflow-y-auto') as HTMLElement
  Object.defineProperty(el, 'scrollHeight', { value: 1000, configurable: true })
  Object.defineProperty(el, 'clientHeight', { value: 100, configurable: true })
  el.scrollTop = scrollTop
  fireEvent.scroll(el)
}

/** Scroll to the top: away from the live edge in the default newest-last order. */
function scrollUp(container: HTMLElement) {
  scrollTo(container, 0)
}

/** The rendered row elements, in DOM order. */
function rowElements(container: HTMLElement): Element[] {
  return [...(container.querySelector('.overflow-y-auto') as HTMLElement).children]
}

/** The rendered message texts, in DOM order. */
function renderedTexts(container: HTMLElement, texts: string[]): string[] {
  const found = [...container.querySelectorAll('.overflow-y-auto *')].flatMap((el) =>
    texts.includes(el.textContent ?? '') && el.children.length === 0
      ? [el.textContent as string]
      : []
  )
  return found
}

describe('ChatPanel', () => {
  it('shows an empty state when there are no messages', () => {
    render(<ChatPanel items={[]} />)
    expect(screen.getByText('No chat messages yet.')).toBeInTheDocument()
  })

  it('renders each message and a count', () => {
    render(<ChatPanel items={[item('1', 'hello'), item('2', 'world')]} />)
    expect(screen.getByText('hello')).toBeInTheDocument()
    expect(screen.getByText('world')).toBeInTheDocument()
    expect(screen.getByText('2')).toBeInTheDocument()
  })

  it('marks a moderated message with a tag (kept visible)', () => {
    render(<ChatPanel items={[item('1', 'spam', { kind: 'timeout', banDuration: 600 })]} />)
    expect(screen.getByText('spam')).toBeInTheDocument() // still visible
    expect(screen.getByText(/timed out/i)).toBeInTheDocument()
  })
})

describe('ChatPanel inline AutoMod holds', () => {
  // jsdom doesn't implement SVG geometry (same stub as ChatRow.test.tsx).
  ;(SVGElement.prototype as unknown as { getTotalLength: () => number }).getTotalLength = () => 0

  function hold(heldMessageId: string, at = 100): ModEntryData {
    return {
      kind: 'automod',
      action: 'automod_hold',
      heldMessageId,
      heldText: 'something rude',
      channelId: 'c1',
      username: 'chatter',
      source: 'live',
      at,
    }
  }

  const automod = {
    canResolve: true,
    isBusy: () => false,
    onDecision: vi.fn(),
  }

  it('renders a pending hold inline with approve and deny buttons that call the API wiring', () => {
    render(<ChatPanel items={[item('1', 'hello')]} automodHolds={[hold('h1')]} automod={automod} />)
    expect(screen.getByText(/something rude/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Approve held message' }))
    expect(automod.onDecision).toHaveBeenCalledWith(
      expect.objectContaining({ heldMessageId: 'h1' }),
      'approve'
    )
    fireEvent.click(screen.getByRole('button', { name: 'Deny held message' }))
    expect(automod.onDecision).toHaveBeenCalledWith(
      expect.objectContaining({ heldMessageId: 'h1' }),
      'deny'
    )
  })

  it('renders no buttons when canResolve is false', () => {
    render(
      <ChatPanel
        items={[item('1', 'hello')]}
        automodHolds={[hold('h1')]}
        automod={{ ...automod, canResolve: false }}
      />
    )
    expect(screen.queryByRole('button', { name: 'Approve held message' })).not.toBeInTheDocument()
  })
})

describe('ChatPanel 1:1 user filter', () => {
  const alice = { id: 'ua', username: 'alice' }
  const bob = { id: 'ub', username: 'bob' }

  it('clicking a username shows only that chatter, with a filter bar and count', () => {
    render(
      <ChatPanel
        items={[
          item('1', 'hi there', undefined, alice),
          item('2', 'spam spam', undefined, bob),
          item('3', 'question?', undefined, alice),
        ]}
      />
    )
    fireEvent.click(screen.getAllByRole('button', { name: 'alice' })[0])

    expect(screen.getByText('hi there')).toBeInTheDocument()
    expect(screen.getByText('question?')).toBeInTheDocument()
    expect(screen.queryByText('spam spam')).not.toBeInTheDocument()
    expect(screen.getByText(/Showing only messages from/)).toBeInTheDocument()
    expect(screen.getByText('2 of 3')).toBeInTheDocument()
  })

  it('keeps following new messages from the filtered chatter', () => {
    const { rerender } = render(<ChatPanel items={[item('1', 'hi there', undefined, alice)]} />)
    fireEvent.click(screen.getByRole('button', { name: 'alice' }))
    rerender(
      <ChatPanel
        items={[
          item('1', 'hi there', undefined, alice),
          item('2', 'noise', undefined, bob),
          item('3', 'follow-up', undefined, alice),
        ]}
      />
    )
    expect(screen.getByText('follow-up')).toBeInTheDocument()
    expect(screen.queryByText('noise')).not.toBeInTheDocument()
  })

  it('"Show all chat" clears the filter; clicking the same name again also clears it', () => {
    render(
      <ChatPanel
        items={[item('1', 'hi there', undefined, alice), item('2', 'spam spam', undefined, bob)]}
      />
    )
    fireEvent.click(screen.getByRole('button', { name: 'alice' }))
    expect(screen.queryByText('spam spam')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /Show all chat/ }))
    expect(screen.getByText('spam spam')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'alice' }))
    expect(screen.queryByText('spam spam')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'alice' }))
    expect(screen.getByText('spam spam')).toBeInTheDocument()
  })

  it('shows a filter-specific empty state when the chatter has no messages left', () => {
    const { rerender } = render(<ChatPanel items={[item('1', 'hi there', undefined, alice)]} />)
    fireEvent.click(screen.getByRole('button', { name: 'alice' }))
    rerender(<ChatPanel items={[item('2', 'other', undefined, bob)]} />)
    expect(screen.getByText('No messages from alice yet.')).toBeInTheDocument()
  })
})

const newestFirstPrefs = { ...DEFAULT_VIEW_PREFS, newestFirst: true }

describe('ChatPanel chat order', () => {
  const items = [item('1', 'oldest'), item('2', 'newest')]

  it('renders newest last by default', () => {
    const { container } = render(<ChatPanel items={items} />)
    expect(renderedTexts(container, ['oldest', 'newest'])).toEqual(['oldest', 'newest'])
  })

  it('renders newest first when the pref is on', () => {
    const { container } = render(<ChatPanel items={items} prefs={newestFirstPrefs} />)
    expect(renderedTexts(container, ['oldest', 'newest'])).toEqual(['newest', 'oldest'])
  })

  it('keeps the 1:1 username filter working in newest-first mode', () => {
    const alice = { id: 'ua', username: 'alice' }
    const bob = { id: 'ub', username: 'bob' }
    render(
      <ChatPanel
        items={[
          item('1', 'hi there', undefined, alice),
          item('2', 'spam spam', undefined, bob),
          item('3', 'question?', undefined, alice),
        ]}
        prefs={newestFirstPrefs}
      />
    )
    fireEvent.click(screen.getAllByRole('button', { name: 'alice' })[0])
    expect(screen.getByText('hi there')).toBeInTheDocument()
    expect(screen.getByText('question?')).toBeInTheDocument()
    expect(screen.queryByText('spam spam')).not.toBeInTheDocument()
    expect(screen.getByText('2 of 3')).toBeInTheDocument()
  })

  it('still tags a moderated message in newest-first mode', () => {
    render(
      <ChatPanel
        items={[item('1', 'spam', { kind: 'timeout', banDuration: 600 })]}
        prefs={newestFirstPrefs}
      />
    )
    expect(screen.getByText('spam')).toBeInTheDocument()
    expect(screen.getByText(/timed out/i)).toBeInTheDocument()
  })
})

describe('ChatPanel pause-on-scroll', () => {
  it('freezes the feed while scrolled up and resumes via the paused pill', () => {
    const first = [item('1', 'hello'), item('2', 'world')]
    const { container, rerender } = render(<ChatPanel items={first} />)

    scrollUp(container)
    expect(screen.getByRole('button', { name: /Chat paused/ })).toBeInTheDocument()

    rerender(<ChatPanel items={[...first, item('3', 'newest')]} />)
    // Frozen: the new message is buffered, not rendered, and the pill counts it.
    expect(screen.queryByText('newest')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Chat paused · 1 new/ })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /Chat paused/ }))
    expect(screen.getByText('newest')).toBeInTheDocument()
    expect(screen.queryByText(/Chat paused/)).not.toBeInTheDocument()
  })

  it('newest-first: pauses when scrolled DOWN away from the top edge and resumes', () => {
    const first = [item('1', 'hello'), item('2', 'world')]
    const { container, rerender } = render(<ChatPanel items={first} prefs={newestFirstPrefs} />)

    // The live edge is the TOP in this mode, so scrolling down is scrolling away.
    scrollTo(container, 900)
    expect(screen.getByRole('button', { name: /Chat paused/ })).toBeInTheDocument()

    rerender(<ChatPanel items={[...first, item('3', 'incoming')]} prefs={newestFirstPrefs} />)
    expect(screen.queryByText('incoming')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Chat paused · 1 new/ })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /Chat paused/ }))
    expect(screen.getByText('incoming')).toBeInTheDocument()
    expect(screen.queryByText(/Chat paused/)).not.toBeInTheDocument()
  })

  it('newest-first: staying at the top edge does not pause', () => {
    const { container } = render(
      <ChatPanel items={[item('1', 'hello')]} prefs={newestFirstPrefs} />
    )
    scrollTo(container, 0)
    expect(screen.queryByText(/Chat paused/)).not.toBeInTheDocument()
  })

  it('resumes live when the order pref is toggled while scrolled away', () => {
    const items = [item('1', 'hello'), item('2', 'world')]
    const { container, rerender } = render(<ChatPanel items={items} />)

    scrollUp(container)
    expect(screen.getByRole('button', { name: /Chat paused/ })).toBeInTheDocument()

    rerender(<ChatPanel items={items} prefs={newestFirstPrefs} />)
    expect(screen.queryByText(/Chat paused/)).not.toBeInTheDocument()
  })

  it('stays live when the order pref is toggled back to the paused order', () => {
    const first = [item('1', 'hello'), item('2', 'world')]
    const { container, rerender } = render(<ChatPanel items={first} />)

    scrollUp(container)
    expect(screen.getByRole('button', { name: /Chat paused/ })).toBeInTheDocument()

    rerender(<ChatPanel items={first} prefs={newestFirstPrefs} />)
    const grown = [...first, item('3', 'incoming')]
    rerender(<ChatPanel items={grown} prefs={newestFirstPrefs} />)
    // Back to the order the discarded snapshot was taken under: the reader never
    // scrolled away again, so chat must still be live.
    rerender(<ChatPanel items={grown} />)

    expect(screen.queryByText(/Chat paused/)).not.toBeInTheDocument()
    expect(screen.getByText('incoming')).toBeInTheDocument()
  })

  it('puts the paused pill at the bottom with a down arrow in newest-last mode', () => {
    const { container } = render(<ChatPanel items={[item('1', 'hello')]} />)
    scrollUp(container)

    const pill = screen.getByRole('button', { name: /Chat paused/ })
    expect(pill.className).toContain('bottom-3')
    expect(pill.className).not.toContain('top-3')
    expect(pill.querySelector('.lucide-arrow-down')).not.toBeNull()
  })

  it('puts the paused pill at the top with an up arrow in newest-first mode', () => {
    const { container } = render(
      <ChatPanel items={[item('1', 'hello')]} prefs={newestFirstPrefs} />
    )
    scrollTo(container, 900)

    const pill = screen.getByRole('button', { name: /Chat paused/ })
    expect(pill.className).toContain('top-3')
    expect(pill.className).not.toContain('bottom-3')
    expect(pill.querySelector('.lucide-arrow-up')).not.toBeNull()
  })
})

describe('ChatPanel row identity', () => {
  it('keeps the same DOM nodes for existing rows when a message arrives newest-first', () => {
    const first = [item('1', 'oldest'), item('2', 'middle')]
    const { container, rerender } = render(<ChatPanel items={first} prefs={newestFirstPrefs} />)
    const before = rowElements(container)
    expect(before).toHaveLength(2)

    // On screen this is a prepend, so index-based keys would shift for every row
    // and React would remount the whole buffer.
    rerender(<ChatPanel items={[...first, item('3', 'newest')]} prefs={newestFirstPrefs} />)
    const after = rowElements(container)

    expect(after).toHaveLength(3)
    expect(after[1]).toBe(before[0])
    expect(after[2]).toBe(before[1])
  })
})

describe('ChatPanel late-loading attachments', () => {
  /** Record writes to the scroll container's scrollTop (jsdom does no layout). */
  function trackScrollTop(container: HTMLElement): { el: HTMLElement; writes: number[] } {
    const el = container.querySelector('.overflow-y-auto') as HTMLElement
    const writes: number[] = []
    let top = 0
    Object.defineProperty(el, 'scrollTop', {
      configurable: true,
      get: () => top,
      set: (value: number) => {
        top = value
        writes.push(value)
      },
    })
    return { el, writes }
  }

  function withAttachment(id: string, type: 'image' | 'video', url: string): ViewItem {
    const base = item(id, 'look')
    return { ...base, message: { ...base.message, attachments: [{ type, url }] } }
  }

  it('re-pins to the live edge when an image finishes loading and grows the feed', () => {
    const { container } = render(
      <ChatPanel
        items={[item('1', 'hello'), withAttachment('2', 'image', 'https://cdn.example/a.png')]}
      />
    )
    const { el, writes } = trackScrollTop(container)
    // The image loaded and made the content taller than at arrival.
    Object.defineProperty(el, 'scrollHeight', { value: 1400, configurable: true })

    fireEvent.load(container.querySelector('img') as HTMLImageElement)

    expect(writes).toEqual([1400])
  })

  it('re-pins when a video learns its size (loadedmetadata)', () => {
    const { container } = render(
      <ChatPanel
        items={[item('1', 'hello'), withAttachment('2', 'video', 'https://cdn.example/a.mp4')]}
      />
    )
    const { el, writes } = trackScrollTop(container)
    Object.defineProperty(el, 'scrollHeight', { value: 1400, configurable: true })

    fireEvent.loadedMetadata(container.querySelector('video') as HTMLVideoElement)

    expect(writes).toEqual([1400])
  })

  it('leaves the scroll position alone while paused', () => {
    const { container } = render(
      <ChatPanel
        items={[item('1', 'hello'), withAttachment('2', 'image', 'https://cdn.example/a.png')]}
      />
    )
    scrollUp(container)
    const { el, writes } = trackScrollTop(container)
    Object.defineProperty(el, 'scrollHeight', { value: 1400, configurable: true })

    fireEvent.load(container.querySelector('img') as HTMLImageElement)

    expect(writes).toEqual([])
  })
})
