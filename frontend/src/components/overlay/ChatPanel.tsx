'use client'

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

import clsx from 'clsx'
import { Button } from '@/components/ui/button'
import { ArrowDown, ArrowUp, Filter, X } from 'lucide-react'

import { Fragment, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'

import { ChatRow, type ChatRowModeration } from '@/components/overlay/ChatRow'
import { AutoModHoldRow } from '@/components/overlay/AutoModHoldRow'
import { DEFAULT_VIEW_PREFS, type MonitorViewPrefs } from '@/app/overlay/[id]/view/viewPrefs'
import { useTranslations } from '@/lib/i18n'
import { emphasise } from '@/lib/i18n/emphasise'
import type { SourceCapability } from '@/lib/types/moderation'
import { orderMessages } from '@/lib/utils/feedAnchor'
import {
  chatRowKeys,
  countNewItems,
  isPinnedToLiveEdge,
  matchesUserFilter,
  userFilterFor,
  type ModEntryData,
  type UserFilter,
  type ViewItem,
} from '@/lib/utils/overlayViewModel'

/** Moderation wiring forwarded to each row, minus the per-row capability. */
export type ChatPanelModeration = Omit<ChatRowModeration, 'capability'>

/** Resolve wiring for inline AutoMod hold rows. */
export interface ChatPanelAutoMod {
  /** Whether the resolve buttons render at all (owner + gate + mod-log grant). */
  canResolve: boolean
  /** Whether this hold's request is in flight (disables its buttons). */
  isBusy: (hold: ModEntryData) => boolean
  onDecision: (hold: ModEntryData, decision: 'approve' | 'deny') => void
}

interface ChatPanelProps {
  items: ViewItem[]
  /** View-local display prefs; omitted = `DEFAULT_VIEW_PREFS` (existing callers stay unchanged). */
  prefs?: MonitorViewPrefs
  /** Per-source moderation capability, keyed by channel_id. */
  capabilities?: Map<string, SourceCapability>
  /** Moderation action callbacks; omit to render rows without mod controls. */
  moderation?: ChatPanelModeration
  /**
   * Pending AutoMod holds to render inline in the chat feed, in arrival order.
   * The caller already filtered by the overlay's `show_automod_holds` toggle;
   * an empty array renders none.
   */
  automodHolds?: ModEntryData[]
  /** Resolve wiring for the inline holds; omit to render them without buttons. */
  automod?: ChatPanelAutoMod
}

/**
 * Scrollable live-chat panel with Twitch-style pin-to-the-live-edge:
 * auto-scrolls to the newest message unless the user has scrolled away to read
 * history. Scrolling away pauses the feed on a frozen snapshot — without the
 * freeze, a fast chat keeps trimming the capped buffer and scrollback slides out
 * from under the reader. A "Chat paused" pill (with a count of new messages)
 * resumes.
 *
 * Two orders, chosen by `prefs.newestFirst`:
 *  - off (default): newest message at the BOTTOM, older ones above it, live
 *    edge at the bottom — the Twitch arrangement.
 *  - on: newest message at the TOP, older ones scrolling away downward, live
 *    edge at the top. For reading chat without looking down mid-stream.
 * Everything that depends on "where is the newest message" follows from that:
 * the pin edge, the auto-scroll target, and the side the paused pill sits on.
 *
 * Clicking a username narrows the panel to that platform identity (a 1:1
 * conversation view for fast chats); a filter bar shows who is selected and
 * clears it. No smooth-scroll (instant, professional).
 */
export function ChatPanel({
  items,
  prefs,
  capabilities,
  moderation,
  automodHolds,
  automod,
}: ChatPanelProps) {
  const t = useTranslations()
  const newestFirst = (prefs ?? DEFAULT_VIEW_PREFS).newestFirst
  const scrollRef = useRef<HTMLDivElement>(null)
  const pinnedRef = useRef(true)
  // Frozen scrollback snapshot while the user reads history; null = live feed.
  const [paused, setPaused] = useState<ViewItem[] | null>(null)
  const [userFilter, setUserFilter] = useState<UserFilter | null>(null)

  // Flipping the order moves the live edge to the opposite side of the panel, so
  // a snapshot taken under the old order would strand the reader at what is now
  // an arbitrary offset: discard it and resume live (the effect below scrolls to
  // the new edge). The discard has to be one-way. Masking a kept snapshot by
  // comparing orders instead looks equivalent but is not — flipping back
  // re-matches and resurrects it, re-freezing chat with a pill the reader never
  // asked for. This is React's adjust-state-when-a-prop-changes pattern; it
  // cannot be an effect or a render-time ref write, because eslint's
  // `react-hooks/set-state-in-effect` and `react-hooks/refs` forbid both.
  const [orderShown, setOrderShown] = useState(newestFirst)
  if (orderShown !== newestFirst) {
    setOrderShown(newestFirst)
    setPaused(null)
  }

  const live = useMemo(
    () => (userFilter ? items.filter((m) => matchesUserFilter(m, userFilter)) : items),
    [items, userFilter]
  )
  const visible = useMemo(
    () =>
      paused
        ? userFilter
          ? paused.filter((m) => matchesUserFilter(m, userFilter))
          : paused
        : live,
    [paused, userFilter, live]
  )
  const newCount = paused ? countNewItems(visible, live) : 0

  // Follow the live edge while pinned. Runs on every render of new rows and
  // again whenever an image or video in the feed finishes loading (the scroll
  // container's onLoad/onLoadedMetadata below): an attachment takes no space
  // until it has loaded, so the pass on arrival alone left it below the fold.
  const followLiveEdge = useCallback(() => {
    const el = scrollRef.current
    if (el && pinnedRef.current) el.scrollTop = newestFirst ? 0 : el.scrollHeight
  }, [newestFirst])

  const resumeLive = useCallback(() => {
    pinnedRef.current = true
    setPaused(null)
    followLiveEdge()
  }, [followLiveEdge])

  // Toggle the 1:1 filter to the clicked chatter (click the name again to clear)
  // and resume live pinned to the newest of their messages.
  const handleUserClick = useCallback(
    (item: ViewItem) => {
      const next = userFilterFor(item)
      if (!next) return
      setUserFilter((prev) => (prev?.key === next.key ? null : next))
      resumeLive()
    },
    [resumeLive]
  )
  // Rows in render order, each carrying the key it got from the CHRONOLOGICAL
  // list: under newestFirst every arrival is a prepend, so an index-based key
  // would change for every row on every message and remount the whole buffer.
  // Keying before ordering is load-bearing, not stylistic — the row-identity
  // test in ChatPanel.test.tsx fails if these two lines are swapped.
  //
  // The ORDER axis is shared with the OBS overlay's
  // `display_settings.invert_message_order` — same pure helper, so the two
  // surfaces cannot drift on what "newest first" means.
  //
  // Inline AutoMod holds merge in by arrival time, so a hold sits between the
  // messages that surrounded it when AutoMod held it. They are keyed by their
  // Twitch held-message id, which is stable across the resolution fold (the
  // row leaves the feed when the hold resolves, never re-keyed).
  const rows = useMemo(() => {
    const keys = chatRowKeys(visible)
    const chatRows: Array<{ at: number; key: string; node: ReactNode }> = visible.map(
      (item, i) => ({
        at: Date.parse(item.timestamp) || 0,
        key: keys[i],
        node: (
          <ChatRow
            item={item}
            prefs={prefs}
            onUserClick={handleUserClick}
            moderation={
              moderation
                ? { ...moderation, capability: capabilities?.get(item.channel_id) }
                : undefined
            }
          />
        ),
      })
    )
    const holdRows = (automodHolds ?? []).map((hold) => ({
      at: hold.at,
      key: `automod-${hold.heldMessageId ?? hold.targetUserId ?? ''}-${hold.at}`,
      node: (
        <AutoModHoldRow
          hold={hold}
          showTime={(prefs ?? DEFAULT_VIEW_PREFS).showTimestamps}
          canResolve={automod?.canResolve ?? false}
          busy={automod?.isBusy(hold)}
          onDecision={(decision) => automod?.onDecision(hold, decision)}
        />
      ),
    }))
    // Stable sort by arrival time keeps the chat rows' own chronology (they
    // are already in order; the sort only interleaves the holds).
    const merged = [...chatRows, ...holdRows].sort((a, b) => a.at - b.at)
    return orderMessages(merged, newestFirst)
  }, [
    visible,
    newestFirst,
    automodHolds,
    automod,
    prefs,
    moderation,
    capabilities,
    handleUserClick,
  ])

  const handleScroll = () => {
    const el = scrollRef.current
    if (!el) return
    const pinned = isPinnedToLiveEdge(
      {
        scrollHeight: el.scrollHeight,
        scrollTop: el.scrollTop,
        clientHeight: el.clientHeight,
      },
      newestFirst
    )
    if (pinned === pinnedRef.current) return
    pinnedRef.current = pinned
    // Scrolling away from the live edge freezes what is rendered; scrolling back
    // to it resumes.
    setPaused(pinned ? null : items)
  }

  // The flip discards the snapshot (see `orderShown` above); re-pin to match, so
  // the effect below scrolls to the new live edge.
  useEffect(() => {
    pinnedRef.current = true
  }, [newestFirst])

  useEffect(() => {
    followLiveEdge()
  }, [visible, followLiveEdge])

  const clearFilter = () => {
    setUserFilter(null)
    resumeLive()
  }

  return (
    <section className="relative flex h-full min-h-0 flex-col bg-bg">
      <header className="flex items-center justify-between border-b border-border px-3 py-2">
        <span className="text-xs font-semibold tracking-wide text-text-sub uppercase">
          {t('viewerOverlay.chatPanel.heading')}
        </span>
        <span className="text-xs text-text-dim tabular-nums">
          {userFilter
            ? t('viewerOverlay.chatPanel.filteredCount', {
                shown: live.length,
                total: items.length,
              })
            : items.length}
        </span>
      </header>
      {userFilter && (
        <div className="flex items-center gap-2 border-b border-border bg-surface-2 px-3 py-1.5 text-xs text-text-sub">
          <Filter className="h-3.5 w-3.5 shrink-0 text-text-dim" aria-hidden />
          <span className="min-w-0 truncate">
            {emphasise(
              t('viewerOverlay.chatPanel.filteredBy', { user: userFilter.label }),
              userFilter.label,
              (run) => (
                <span className="font-semibold text-text">{run}</span>
              )
            )}
          </span>
          <Button
            type="button"
            onClick={clearFilter}
            variant="link"
            className="ml-auto h-auto shrink-0 p-0 font-medium"
          >
            <X className="h-3.5 w-3.5" aria-hidden />
            {t('viewerOverlay.chatPanel.showAll')}
          </Button>
        </div>
      )}
      <div
        ref={scrollRef}
        onScroll={handleScroll}
        onLoad={followLiveEdge}
        onLoadedMetadata={followLiveEdge}
        className="min-h-0 flex-1 overflow-y-auto"
      >
        {visible.length === 0 && (automodHolds ?? []).length === 0 ? (
          <p className="px-3 py-6 text-center text-sm text-text-dim">
            {userFilter
              ? t('viewerOverlay.chatPanel.filteredEmpty', { user: userFilter.label })
              : t('viewerOverlay.chatPanel.empty')}
          </p>
        ) : (
          rows.map(({ key, node }) => <Fragment key={key}>{node}</Fragment>)
        )}
      </div>
      {paused && (
        <Button
          onClick={resumeLive}
          variant="outline"
          size="xs"
          className={clsx(
            'absolute left-1/2 -translate-x-1/2 rounded-full border-border-md shadow-lg',
            // The pill belongs next to the live edge it scrolls back to.
            newestFirst ? 'top-3' : 'bottom-3'
          )}
        >
          {newestFirst ? (
            <ArrowUp className="h-3.5 w-3.5" />
          ) : (
            <ArrowDown className="h-3.5 w-3.5" />
          )}
          {newCount > 0 ? `Chat paused · ${newCount} new` : 'Chat paused'}
        </Button>
      )}
    </section>
  )
}
