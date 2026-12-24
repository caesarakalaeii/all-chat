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
 * OBS Overlay Page (Unauthenticated)
 *
 * Clean overlay view for OBS Browser Source - no authentication required.
 * Displays only chat messages without any UI chrome.
 *
 * Features:
 * - Realtime stream via the shared useOverlayStream hook (no auth)
 * - Real-time message rendering
 * - Platform identification (Twitch, YouTube, etc.)
 * - User badges, avatars, and colors
 * - Emote display
 * - Auto-scroll to latest messages
 * - Transparent background for OBS
 *
 * This is a Client Component because it:
 * - Uses WebSocket (browser API) via useOverlayStream
 * - Manages real-time state
 */

'use client'

import Image from 'next/image'
import { use, useEffect, useMemo, useState, useRef, useCallback } from 'react'
import clsx from 'clsx'
import { PlatformGlyph } from '@/components/overlay/PlatformGlyph'
import { toastManager } from '@/lib/toast'
import type { ChatMessage, DeletionMetadata } from '@/lib/types/message'
import { renderMessageContent } from '@/lib/renderMessage'
import PlatformStatusIndicators from '@/components/PlatformStatusIndicators'
import { useOverlayStream } from '@/hooks/useOverlayStream'
import { usePublicSeed } from '@/hooks/usePublicSeed'
import { buildGradientCSS } from '@/lib/utils/gradient'
import {
  BUBBLE_SLOT_ATTR,
  resolveBubblePalette,
  visualSettingsToCss,
} from '@/lib/utils/visual-settings-to-css'
import {
  admitBubbleSlot,
  bubbleSlot,
  EMPTY_BUBBLE_SLOTS,
  type BubbleSlotState,
} from '@/lib/utils/bubbleSlot'
import { getBundledTheme } from '@/lib/theme-marketplace/bundled-themes'
import { rewriteThemeFontImports } from '@/lib/theme-marketplace/font-proxy'
import { wrapThemeCss } from '@/lib/theme-marketplace/wrap-theme-css'
import { overlayContainerStyle, userBubbleStyle } from '@/lib/utils/visual-inline-styles'
import { isDisplayVisible } from '@/lib/utils/displayVisibility'
import {
  DEFAULT_FEED_ANCHOR,
  orderMessages,
  parseFeedAnchor,
  resolveFeedAnchorLayout,
  shouldAutoScroll,
  type FeedAnchor,
} from '@/lib/utils/feedAnchor'
import {
  isBubbleColorFromUser,
  isMessageAnimation,
  MESSAGE_ANIMATION_CLASS,
  type MessageAnimation,
  type VisualSettings,
} from '@/lib/types/visual-settings'
import { shouldFilterMessage } from '@/lib/utils/filterMessage'
import type { FilterSettings } from '@/lib/types/overlay'
import { createSoundPlayer } from '@/lib/utils/soundPlayer'
import type { SoundPlayer, SoundSettings } from '@/lib/utils/soundPlayer'
import { createTTSPlayer } from '@/lib/utils/ttsPlayer'
import type { TTSPlayer, TTSSettings } from '@/lib/utils/ttsPlayer'
import { messageExpiry, nextFadeDelayMs } from '@/lib/utils/messageFade'
import { resolveOverlayKind } from '@/lib/utils/overlayKind'
import { AlertPlayer, useAlertQueue } from '@/components/overlays/AlertBox'
import { GoalBar, useGoal } from '@/components/overlays/GoalBar'
import { LeaderboardList, useListBoard } from '@/components/overlays/LeaderboardList'
import { AutoModHoldButtons } from '@/components/overlay/AutoModHoldButtons'
import { ShieldAlert } from 'lucide-react'
import {
  buildResolveAutoModRequest,
  isModerationReauthError,
  moderationActionCode,
  moderationApi,
} from '@/lib/api/moderation'
import type { ModerationCapabilities } from '@/lib/types/moderation'
import {
  canResolveAutoModHold,
  inlineAutoModHolds,
  isPendingAutoModHold,
  mergeAutoModResolution,
  toModActionEntry,
  type ModEntryData,
} from '@/lib/utils/overlayViewModel'

// Fonts are proxied through /font-proxy/css so end-user IPs never reach Google
// (DSGVO / "Google Fonts Urteil" LG München 2022-01-20, Az. 3 O 17493/20).

const GOOGLE_FONT_NAMES = new Set([
  'Bebas Neue',
  'Oswald',
  'Rajdhani',
  'Barlow Condensed',
  'Exo 2',
  'Nunito',
  'Poppins',
  'Roboto',
  'Open Sans',
  'Montserrat',
])

function ensureGoogleFontLoaded(fontFamily: string): void {
  if (!GOOGLE_FONT_NAMES.has(fontFamily)) return
  const slug = fontFamily.replace(/\s+/g, '-').toLowerCase()
  if (document.getElementById('gfont-' + slug)) return
  const link = document.createElement('link')
  link.id = 'gfont-' + slug
  link.rel = 'stylesheet'
  const family = encodeURIComponent(`${fontFamily}:wght@400;600;700`)
  link.href = `/font-proxy/css?family=${family}`
  document.head.appendChild(link)
}

import { UserAvatar } from '@/components/UserAvatar'
import { AllChatBadge } from '@/components/AllChatBadge'
import { PremiumBadge } from '@/components/PremiumBadge'
import { EventContent } from '@/components/overlay/EventContent'
import { MessageAttachments } from '@/components/overlay/MessageAttachments'
import { SharedChatOrigin } from '@/components/overlay/SharedChatOrigin'
import { PronounPill } from '@/components/overlay/PronounPill'
import { formatTime, useTranslations } from '@/lib/i18n'
import { LegacyFontSizeStyle } from '@/components/overlay/LegacyFontSizeStyle'
import { resolveUsernameColor } from '@/lib/utils/usernameColor'
import '@/styles/events.css'

export default function OBSOverlayPage({ params }: { params: Promise<{ id: string }> }) {
  const t = useTranslations()
  const { id } = use(params)
  const [messages, setMessages] = useState<ChatMessage[]>([])
  const [maxMessages, setMaxMessages] = useState(50)
  const [messageDuration, setMessageDuration] = useState(15)
  const [disableMessageFade, setDisableMessageFade] = useState(false)
  const [customCss, setCustomCss] = useState('')
  // Theme CSS resolved from the build bundle by config.theme_id, so a theme fix
  // ships with a deploy instead of being frozen per-overlay. Legacy overlays
  // (no theme_id) leave this empty and still render via custom_css.
  const [themeCss, setThemeCss] = useState('')
  const [visualSettingsCss, setVisualSettingsCss] = useState('')
  // Legacy display-settings `font_size` (number, applied as px). Emitted as
  // the `--chat-legacy-font-size` custom property so it feeds the same layered
  // `.break-words` rule as the GUI `fontSize` control (which arrives via
  // `--chat-font-size`), instead of an inline style that no manual CSS could
  // override.
  const [legacyFontSize, setLegacyFontSize] = useState<number | null>(null)
  // Background fill for the overlay container and max-width. Applied inline
  // ONLY when set so they don't clobber the per-variant Tailwind defaults
  // (transparent overlay) — see visual-inline-styles. The chat-bubble fill is
  // delivered as a rule by visualSettingsToCss instead, so it can lose to the
  // palette/platform fills and the username-colour mode in the cascade.
  const [containerStyle, setContainerStyle] = useState<React.CSSProperties>({})
  const [platformBadgePosition, setPlatformBadgePosition] = useState<'before' | 'after'>('before')
  const [platformBadgeStyle, setPlatformBadgeStyle] = useState<'text' | 'icon'>('text')
  // Entry animation for new chat bubbles; null keeps the default fade + slide-up
  const [messageAnimation, setMessageAnimation] = useState<MessageAnimation | null>(null)
  const [showPlatformBadge, setShowPlatformBadge] = useState(true)
  // Bubble colour from the username colour. The CSS rule (userBubbleRules) and
  // the per-row values (userBubbleStyle) both key off this mode + opacity.
  const [bubbleColorFromUser, setBubbleColorFromUser] = useState<'none' | 'background' | 'border'>(
    'none'
  )
  const [bubbleUserColorOpacity, setBubbleUserColorOpacity] = useState('0.85')
  const [showPlatformIndicators, setShowPlatformIndicators] = useState(true)
  // Visibility toggles whose CSS rules are scoped to `.overlay-preview-body`
  // (preview/embed only). The live OBS overlay lacks that scope hook, so it
  // must honor these in React — otherwise disabled elements still render here.
  const [showAvatars, setShowAvatars] = useState(true)
  const [showBadges, setShowBadges] = useState(true)
  const [showTimestamps, setShowTimestamps] = useState(true)
  const [showUsername, setShowUsername] = useState(true)
  const [invertMessageOrder, setInvertMessageOrder] = useState(false)
  // Which canvas edge the stack rests on. Orthogonal to invertMessageOrder:
  // that picks which end of the LIST is newest, this picks which EDGE the list
  // is glued to. Defaults to 'top', matching every overlay saved before #728.
  const [feedAnchor, setFeedAnchor] = useState<FeedAnchor>(DEFAULT_FEED_ANCHOR)
  const [showPronouns, setShowPronouns] = useState(true) // D-07: default on
  const [pronounPosition, setPronounPosition] = useState<'before' | 'after'>('after') // default after
  const [pronounColor, setPronounColor] = useState('#7B68EE') // default medium slate blue

  const [filterSettings, setFilterSettings] = useState<FilterSettings>({})
  const filterSettingsRef = useRef<FilterSettings>({})

  const soundPlayerRef = useRef<SoundPlayer | null>(null)
  const soundSettingsRef = useRef<SoundSettings>({
    enabled: false,
    preset: 'chime',
    volume: 0.5,
    cooldownMs: 500,
  })

  const ttsPlayerRef = useRef<TTSPlayer | null>(null)
  const ttsSettingsRef = useRef<TTSSettings>({
    enabled: false,
    provider: 'browser',
    volume: 0.8,
    rate: 1.0,
    pitch: 1.0,
    filter_mode: 'sample',
    sample_rate: 0.25,
    max_queue: 5,
    messages_per_minute: 8,
    user_cooldown_seconds: 30,
    staleness_seconds: 15,
    priority_events: true,
    priority_bits_min: 0,
    read_username: true,
    read_platform: false,
    max_message_chars: 200,
    skip_emote_only: true,
    skip_links: true,
    enabled_platforms: [
      'twitch',
      'youtube',
      'kick',
      'tiktok',
      'owncast',
      'goodgame',
      'picarto',
      'facebook',
      'instagram',
      'altstream',
      'discord',
    ],
  })
  const ttsFallbackToastShownRef = useRef(false)

  // Bubble palette: 2+ fills cycled down the feed, and the per-row slot that
  // decides which one a row gets. Empty palette ⇒ no slot attribute is written.
  const [bubblePalette, setBubblePalette] = useState<string[]>([])
  const [bubbleSlots, setBubbleSlots] = useState<BubbleSlotState>(EMPTY_BUBBLE_SLOTS)

  const messagesEndRef = useRef<HTMLDivElement>(null)
  // The full-canvas wrapper. Measured (layout height) by the auto-scroll effect.
  const feedWrapperRef = useRef<HTMLDivElement>(null)
  // Single source of truth for the two orthogonal feed-layout axes.
  const feedLayout = useMemo(
    () => resolveFeedAnchorLayout(feedAnchor, invertMessageOrder),
    [feedAnchor, invertMessageOrder]
  )
  // Keep a ref so the stream callbacks always see the latest value without
  // maxMessages needing to be a dependency.
  const maxMessagesRef = useRef<number>(50)
  // Client-side arrival time per message id, feeding the fade timer below.
  // Keyed by id (not index) so an in-place update or a redelivery cannot
  // restart a row's clock. The pruning effect keeps it down to the rows on
  // screen, so it cannot outgrow the feed it shadows.
  const arrivalTimesRef = useRef<Map<string, number>>(new Map())
  const noteArrival = useCallback((id: string) => {
    const times = arrivalTimesRef.current
    if (times.has(id)) return
    times.set(id, Date.now())
  }, [])

  // Whether the last fade-effect run saw fade disabled — the transition back
  // to enabled re-stamps arrivals (see the fade effect).
  const fadeDisabledRef = useRef(true)
  // Drop arrival times for rows that left the feed — faded, moderated, or
  // evicted by maxMessages — so the map tracks exactly the live rows.
  useEffect(() => {
    const times = arrivalTimesRef.current
    if (times.size === 0) return
    const live = new Set(messages.map((m) => m.id))
    for (const id of times.keys()) {
      if (!live.has(id)) times.delete(id)
    }
  }, [messages])
  // Keep filterSettingsRef in sync so the onChat callback always reads the latest value
  useEffect(() => {
    filterSettingsRef.current = filterSettings
  }, [filterSettings])

  useEffect(() => {
    return () => {
      soundPlayerRef.current?.destroy()
      soundPlayerRef.current = null
    }
  }, [])

  const handleTTSFallback = useCallback(() => {
    if (ttsFallbackToastShownRef.current) return
    ttsFallbackToastShownRef.current = true
    toastManager.add({ title: t('common.toast.elevenLabsFallback') })
  }, [t])

  useEffect(() => {
    return () => {
      ttsPlayerRef.current?.destroy()
      ttsPlayerRef.current = null
    }
  }, [])

  // useOverlayStream owns the connection, replay, dedup and enrichment; the
  // overlay applies its own filter → sound → TTS → append+fade policy here.

  const onChat = useCallback(
    (message: ChatMessage) => {
      if (shouldFilterMessage(message, filterSettingsRef.current)) return
      // Sound and TTS are independent: both fire for a message that survives the
      // filter, neither fires for one that does not (D-42).
      soundPlayerRef.current?.play()
      noteArrival(message.id)
      ttsPlayerRef.current?.speak(message)
      // Arrival order for the bubble palette (idempotent per id, so a
      // double-invoked updater cannot burn a number).
      setBubbleSlots((prev) => admitBubbleSlot(prev, message.id, maxMessagesRef.current * 2))
      setMessages((prev) =>
        // Ignore a redelivery of a message already on screen. The render key is
        // `message.id`, so a duplicate id would be a duplicate React key (and the
        // deletion path already assumes ids are unique — it removes every row
        // matching `target_uuid`). A WebSocket reconnect that replays the tail is
        // the realistic source.
        prev.some((m) => m.id === message.id)
          ? prev
          : [...prev, message].slice(-maxMessagesRef.current)
      )
    },
    [noteArrival]
  )

  const onMessageUpdate = useCallback(
    (updatedMessage: ChatMessage) => {
      setBubbleSlots((prev) => admitBubbleSlot(prev, updatedMessage.id, maxMessagesRef.current * 2))
      noteArrival(updatedMessage.id)
      setMessages((prev) => {
        // Find existing message by aggregation_id (TikTok like aggregates), then
        // by id — an update that carries a live row's id has to REPLACE that row.
        // Appending it would put the same id on screen twice, and the render key
        // is the id (see onChat).
        const aggregationId = updatedMessage.event?.aggregation_id
        const index = aggregationId
          ? prev.findIndex((m) => m.event?.aggregation_id === aggregationId)
          : prev.findIndex((m) => m.id === updatedMessage.id)
        if (index !== -1) {
          // An aggregate update replaces the row under a NEW id, so inherit the
          // replaced row's arrival — the visual row's clock must not restart on
          // every like-count refresh. The match is only knowable against `prev`
          // (two updates can land in one batch), which is why this runs here;
          // it is idempotent under a double-invoked updater: same prev, same
          // inherited value. An unstamped live row falls back to 0, matching the
          // expire-don't-linger policy of messageExpiry.
          arrivalTimesRef.current.set(
            updatedMessage.id,
            arrivalTimesRef.current.get(prev[index].id) ?? 0
          )
        }
        if (index === -1) {
          // An aggregate whose original already faded away is shown as new. An
          // id-matched update (late Discord media) for a row that is gone is
          // dropped: the row was deleted or expired, and re-adding it would bring
          // back a message a moderator removed.
          return aggregationId ? [...prev, updatedMessage].slice(-maxMessagesRef.current) : prev
        }
        // Update existing message in place
        const updated = [...prev]
        updated[index] = updatedMessage
        return updated
      })
    },
    [noteArrival]
  )

  const onDeletion = useCallback((deletion: DeletionMetadata) => {
    setMessages((prev) => {
      switch (deletion.deletion_type) {
        case 'single':
          // Remove specific message by internal UUID
          if (!deletion.target_uuid) return prev
          return prev.filter((m) => m.id !== deletion.target_uuid)
        case 'batch':
          // Remove all messages from specific user (timeout/ban)
          if (!deletion.target_user_id) return prev
          return prev.filter((m) => m.user.id !== deletion.target_user_id)
        case 'clear':
          // Remove all messages (full chat clear)
          return []
        default:
          return prev
      }
    })
  }, [])

  // Pending Twitch AutoMod holds (display_settings.show_automod_holds). The
  // gateway sends mod_action frames only to sockets that proved ownership, so an
  // anonymous OBS source never receives one; the toggle then decides whether
  // this overlay shows them at all. A resolution folds into its hold and the
  // filter drops it, so only holds still waiting on a decision are kept.
  const [autoModHolds, setAutoModHolds] = useState<ModEntryData[]>([])
  const onModAction = useCallback(
    (metadata: Record<string, unknown>, source: 'replay' | 'live', channelId?: string) => {
      const entry = toModActionEntry(metadata, source, Date.now(), channelId)
      if (entry?.kind !== 'automod') return
      setAutoModHolds((prev) => mergeAutoModResolution(prev, entry).filter(isPendingAutoModHold))
    },
    []
  )
  const dropAutoModHold = useCallback((heldMessageId: string) => {
    setAutoModHolds((prev) => prev.filter((hold) => hold.heldMessageId !== heldMessageId))
  }, [])
  const [autoModCapabilities, setAutoModCapabilities] = useState<ModerationCapabilities | null>(
    null
  )
  const [resolvingHoldIds, setResolvingHoldIds] = useState<ReadonlySet<string>>(new Set())
  // Same request and error handling as the chat monitor. No optimistic close:
  // the automod_resolved frame removes the row.
  const handleAutoModDecision = useCallback(
    (hold: ModEntryData, decision: 'approve' | 'deny') => {
      const heldMessageId = hold.heldMessageId
      if (!heldMessageId || !hold.channelId) return
      setResolvingHoldIds((prev) => new Set(prev).add(heldMessageId))
      moderationApi
        .resolveAutoMod(id, buildResolveAutoModRequest(hold.channelId, heldMessageId, decision))
        .catch((err) => {
          if (isModerationReauthError(err)) {
            toastManager.add({
              title: t('viewerOverlay.monitor.reauthNeededToast', { platform: 'twitch' }),
              type: 'error',
            })
          } else if (moderationActionCode(err) === 'automod_not_pending') {
            // Resolved elsewhere or expired: nothing is left to decide, and an
            // expiry sends no resolution frame to close the row.
            dropAutoModHold(heldMessageId)
            toastManager.add({ title: t('viewerOverlay.automod.notPending'), type: 'error' })
          } else {
            toastManager.add({ title: t('viewerOverlay.automod.resolveFailed'), type: 'error' })
          }
        })
        .finally(() => {
          setResolvingHoldIds((prev) => {
            const next = new Set(prev)
            next.delete(heldMessageId)
            return next
          })
        })
    },
    [id, t, dropAutoModHold]
  )

  // Render-only "disconnect-protection" mode (?passive=true): a 24/7 OBS instance
  // stays connected for rendering but does NOT assert overlay demand, so it never
  // starts YouTube discovery (and the 1h give-up) while the streamer is offline.
  // Discovery is triggered on demand from the chat monitor when they go live.
  const [passive] = useState(
    () =>
      typeof window !== 'undefined' &&
      new URLSearchParams(window.location.search).get('passive') === 'true'
  )

  // Alerts overlays (ADR-0068): the queue is fed from the same stream. Called
  // unconditionally (stable hook order); chat overlays never get alert frames.
  const alertQueue = useAlertQueue()
  // Goal and list overlays (ADR-0072), the same way: fed from the stream,
  // seeded from their public read routes once the config names the kind.
  const goal = useGoal()
  const listBoard = useListBoard()

  const { config, sources, activeChannels, channelStatuses } = useOverlayStream(id, {
    onChat,
    onMessageUpdate,
    onDeletion,
    onModAction,
    onAlert: alertQueue.enqueue,
    onGoal: goal.onGoal,
    onListUpdate: listBoard.onListUpdate,
    passive,
  })

  const shownAutoModHolds = inlineAutoModHolds(
    autoModHolds,
    config?.display_settings?.show_automod_holds === true
  )
  // Capabilities decide whether the approve/deny buttons render. Fetched only
  // once a hold is actually shown, so an ordinary OBS source never calls the
  // authenticated moderation API.
  const needsAutoModCapabilities = shownAutoModHolds.length > 0 && autoModCapabilities === null
  useEffect(() => {
    if (!needsAutoModCapabilities) return
    let cancelled = false
    moderationApi
      .getCapabilities(id)
      .then((caps) => {
        if (!cancelled) setAutoModCapabilities(caps)
      })
      .catch(() => {
        // No buttons then; the held messages still show.
      })
    return () => {
      cancelled = true
    }
  }, [needsAutoModCapabilities, id])
  const canResolveHolds = canResolveAutoModHold(autoModCapabilities)

  // Interpret the public config into display state + sound/TTS hydration. Runs
  // on first load and on every 30s refresh (config is a fresh object each time).
  useEffect(() => {
    /* eslint-disable react-hooks/set-state-in-effect --
       Syncing display state from asynchronously-loaded public config; this is the
       canonical "sync with external data" effect (see useHydrated.ts for the same
       disable). It mirrors the overlay's original async loadConfig behavior. */
    if (!config) return

    const display = config.display_settings || {}

    if (typeof display.max_messages === 'number') {
      setMaxMessages(display.max_messages)
      maxMessagesRef.current = display.max_messages
    }
    if (typeof display.font_size === 'number') {
      setLegacyFontSize(display.font_size)
    }
    if (typeof display.message_duration === 'number') {
      setMessageDuration(display.message_duration)
    }
    if (typeof display.disable_message_fade === 'boolean') {
      setDisableMessageFade(display.disable_message_fade)
    }
    if (
      display.platform_badge_position === 'before' ||
      display.platform_badge_position === 'after'
    ) {
      setPlatformBadgePosition(display.platform_badge_position)
    }
    if (display.platform_badge_style === 'text' || display.platform_badge_style === 'icon') {
      setPlatformBadgeStyle(display.platform_badge_style)
    }
    if (typeof display.show_platform_badge === 'boolean') {
      setShowPlatformBadge(display.show_platform_badge)
    }
    setInvertMessageOrder(display.invert_message_order === true)
    setFeedAnchor(parseFeedAnchor(display.feed_anchor))

    if (typeof display.show_pronouns === 'boolean') {
      setShowPronouns(display.show_pronouns)
    }
    if (display.pronoun_position === 'before' || display.pronoun_position === 'after') {
      setPronounPosition(display.pronoun_position)
    }
    if (typeof display.pronoun_color === 'string' && display.pronoun_color) {
      setPronounColor(display.pronoun_color)
    }

    setCustomCss(typeof config.custom_css === 'string' ? config.custom_css : '')
    // The theme ships with `!important` declarations meant to beat other
    // unlayered styles. Wrapping it into `@layer marketplace-themes` (and
    // stripping those importants) puts the whole theme one tier below the GUI
    // layer and two below the user's unlayered manual CSS, where it belongs.
    setThemeCss(
      typeof config.theme_id === 'string' && config.theme_id
        ? wrapThemeCss(rewriteThemeFontImports(getBundledTheme(config.theme_id)?.css ?? ''))
        : ''
    )
    if (config.visual_settings && typeof config.visual_settings === 'object') {
      const vs = config.visual_settings as Partial<VisualSettings>
      setVisualSettingsCss(visualSettingsToCss(vs))
      // Background fill / max-width for the overlay container (see state decl);
      // the bubble fill now rides in the CSS above.
      setContainerStyle(overlayContainerStyle(vs))
      // Unconditional: clearing the palette has to drop the slot attributes too.
      setBubblePalette(resolveBubblePalette(vs))
      // Same for the by-username mode; also cleared unconditionally so a
      // saved 'none'/absence restores plain bubbles on reload.
      setBubbleColorFromUser(
        isBubbleColorFromUser(vs.bubbleColorFromUser) ? vs.bubbleColorFromUser : 'none'
      )
      if (typeof vs.bubbleUserColorOpacity === 'string') {
        setBubbleUserColorOpacity(vs.bubbleUserColorOpacity)
      }
      for (const key of ['fontFamily', 'usernameFontFamily', 'timestampFontFamily'] as const) {
        if (typeof vs[key] === 'string') ensureGoogleFontLoaded(vs[key]!)
      }
      // Override display_settings with visual_settings if present
      if (vs.showPlatformBadge !== undefined) {
        setShowPlatformBadge(vs.showPlatformBadge !== 'none')
      }
      if (vs.platformBadgePosition !== undefined) {
        setPlatformBadgePosition(vs.platformBadgePosition)
      }
      if (vs.platformBadgeStyle !== undefined) {
        setPlatformBadgeStyle(vs.platformBadgeStyle)
      }
      // Unconditional so clearing the setting restores the default on reload
      setMessageAnimation(isMessageAnimation(vs.messageAnimation) ? vs.messageAnimation : null)
      if (vs.showPlatformIndicators !== undefined) {
        setShowPlatformIndicators(vs.showPlatformIndicators !== 'none')
      }
      // Visibility toggles the live overlay must interpret itself (see state decls)
      if (vs.showAvatars !== undefined) {
        setShowAvatars(isDisplayVisible(vs.showAvatars))
      }
      if (vs.showBadges !== undefined) {
        setShowBadges(isDisplayVisible(vs.showBadges))
      }
      if (vs.showTimestamps !== undefined) {
        setShowTimestamps(isDisplayVisible(vs.showTimestamps))
      }
      if (vs.showUsername !== undefined) {
        setShowUsername(isDisplayVisible(vs.showUsername))
      }
      if (vs.showPronouns !== undefined) {
        setShowPronouns(vs.showPronouns !== 'none')
      }
      if (vs.pronounPosition !== undefined) {
        setPronounPosition(vs.pronounPosition)
      }
      if (vs.pronounColor !== undefined) {
        setPronounColor(vs.pronounColor)
      }
    }

    if (config.filter_settings) {
      setFilterSettings(config.filter_settings)
      filterSettingsRef.current = config.filter_settings
    }

    const soundEnabled = display.notification_sound_enabled === true
    const soundPreset =
      typeof display.notification_sound_preset === 'string'
        ? display.notification_sound_preset
        : 'chime'
    const soundVolume =
      typeof display.notification_sound_volume === 'number'
        ? display.notification_sound_volume
        : 0.5
    const soundCooldown =
      typeof display.notification_sound_cooldown === 'number'
        ? display.notification_sound_cooldown
        : 500
    const soundCustomUrl =
      typeof display.notification_sound_url === 'string'
        ? display.notification_sound_url || undefined
        : undefined

    const newSoundSettings: SoundSettings = {
      enabled: soundEnabled,
      preset: soundPreset,
      volume: soundVolume,
      cooldownMs: soundCooldown,
      customUrl: soundCustomUrl,
    }
    soundSettingsRef.current = newSoundSettings

    if (soundPlayerRef.current) {
      soundPlayerRef.current.updateSettings(newSoundSettings)
    } else {
      soundPlayerRef.current = createSoundPlayer(newSoundSettings)
    }

    const ttsLoaded: TTSSettings = {
      enabled: display.tts_enabled === true,
      provider: display.tts_provider === 'elevenlabs' ? 'elevenlabs' : 'browser',
      volume: typeof display.tts_volume === 'number' ? display.tts_volume : 0.8,
      voice_uri: typeof display.tts_voice_uri === 'string' ? display.tts_voice_uri : undefined,
      rate: typeof display.tts_rate === 'number' ? display.tts_rate : 1.0,
      pitch: typeof display.tts_pitch === 'number' ? display.tts_pitch : 1.0,
      filter_mode:
        display.tts_filter_mode === 'all' || display.tts_filter_mode === 'priority_only'
          ? display.tts_filter_mode
          : 'sample',
      sample_rate: typeof display.tts_sample_rate === 'number' ? display.tts_sample_rate : 0.25,
      max_queue: typeof display.tts_max_queue === 'number' ? display.tts_max_queue : 5,
      messages_per_minute:
        typeof display.tts_messages_per_minute === 'number' ? display.tts_messages_per_minute : 8,
      user_cooldown_seconds:
        typeof display.tts_user_cooldown_seconds === 'number'
          ? display.tts_user_cooldown_seconds
          : 30,
      staleness_seconds:
        typeof display.tts_staleness_seconds === 'number' ? display.tts_staleness_seconds : 15,
      priority_events: display.tts_priority_events !== false,
      priority_bits_min:
        typeof display.tts_priority_bits_min === 'number' ? display.tts_priority_bits_min : 0,
      read_username: display.tts_read_username !== false,
      read_platform: display.tts_read_platform === true,
      max_message_chars:
        typeof display.tts_max_message_chars === 'number' ? display.tts_max_message_chars : 200,
      skip_emote_only: display.tts_skip_emote_only !== false,
      enabled_platforms: Array.isArray(display.tts_enabled_platforms)
        ? display.tts_enabled_platforms.filter((p: unknown): p is string => typeof p === 'string')
        : [
            'twitch',
            'youtube',
            'kick',
            'tiktok',
            'owncast',
            'goodgame',
            'picarto',
            'facebook',
            'instagram',
            'altstream',
            'discord',
          ],
      skip_links: display.tts_skip_links !== false,
    }

    // For the ElevenLabs branch, hydrate the runtime fetch
    // endpoint + tts_token JWT (read from the URL query string produced by
    // Plan 02's rotate-token / GET /tts-config). Voice-fallback contract:
    // when `voiceId` is empty, Plan 02's HandleTTS substitutes cfg.VoiceID
    // from the saved overlay_tts_configs row (no DB round-trip here).
    if (ttsLoaded.provider === 'elevenlabs') {
      const urlParams = new URLSearchParams(window.location.search)
      const tokenFromUrl = urlParams.get('tts_token') ?? undefined
      ttsLoaded.ttsEndpoint = `/api/v1/overlays/${id}/tts`
      ttsLoaded.ttsToken = tokenFromUrl
      ttsLoaded.voiceId = ''
    }

    ttsSettingsRef.current = ttsLoaded
    if (ttsPlayerRef.current) {
      ttsPlayerRef.current.updateSettings(ttsLoaded)
    } else {
      ttsPlayerRef.current = createTTSPlayer(ttsLoaded, handleTTSFallback)
    }
    /* eslint-enable react-hooks/set-state-in-effect */
  }, [config, id, handleTTSFallback])

  // Auto-scroll to bottom when new messages arrive, and again whenever an
  // image or video inside the feed finishes loading (wired as the list's
  // onLoad/onLoadedMetadata below). An attachment's <img> takes no space until
  // it has loaded, so the scroll on arrival stops short of it; without the
  // second pass the loaded media grew the row past the canvas and `body`'s
  // `overflow: hidden` clipped it until the next message arrived.
  //
  // A short bottom-anchored feed has nothing to scroll, so skip the call. Once
  // it overflows, the `mt-auto` has collapsed to 0 and the feed is a plain
  // scrolling list again — so scroll, exactly as before.
  const scrollToNewest = useCallback(() => {
    // "Overflows" has to mean "the page scrolls", which is why this measures the
    // wrapper and not the list. The wrapper is `min-h-screen p-4`, so the canvas
    // the list actually gets is the viewport MINUS 32px of padding, and the
    // wrapper's own box grows with the list once it passes that. Comparing the
    // list's height against a bare `window.innerHeight` therefore reported "no
    // overflow" for a band of ~32px in which the page did scroll — and a
    // bottom-anchored feed then skipped the scroll and let `body`'s
    // `overflow: hidden` clip the newest row until the next message arrived.
    //
    // `offsetHeight` (LAYOUT height), not `documentElement.scrollHeight`
    // (SCROLLABLE height): an entry animation translates the new row outside the
    // list — `msg-anim-bounce` starts at `translateY(110%)`, the default
    // `slide-in-from-bottom-2` at 8px — and transformed descendants count toward
    // scrollable overflow. On a bottom-anchored feed, whose list ends flush with
    // the canvas, that briefly made a feed that fits report an overflow, so this
    // effect smooth-scrolled the page and let it snap back when the animation
    // ended: a visible jitter on every single message. Layout height ignores
    // transforms, which is exactly the question being asked here.
    const wrapper = feedWrapperRef.current
    const overflows = wrapper != null && wrapper.offsetHeight > window.innerHeight
    if (!shouldAutoScroll(feedLayout, overflows)) return
    // `block: 'nearest'` (as on the embed preview) scrolls the minimum needed to
    // reveal the sentinel instead of always slamming it to the viewport's top
    // edge, which keeps a transient mid-animation measurement from moving a feed
    // that is already showing its newest row.
    messagesEndRef.current?.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
  }, [feedLayout])
  useEffect(() => {
    scrollToNewest()
  }, [messages, shownAutoModHolds.length, scrollToNewest])

  // Auto-remove messages once their own display duration elapses. Each row's
  // expiry is anchored to its arrival time (arrivalTimesRef), so a reschedule
  // on append — which is every incoming message — can never extend an older
  // row's lifetime: under continuous chat the head row still leaves at its own
  // deadline instead of being pushed forward forever.
  useEffect(() => {
    // The 30s config refresh can flip disable_message_fade back on after it
    // was off for a while; every row's arrival then predates the new expiry
    // horizon and the first sweep would clear the whole feed at once. Re-stamp
    // the surviving rows at the toggle so the clock restarts with the feature.
    if (disableMessageFade) {
      fadeDisabledRef.current = true
      return
    }
    if (fadeDisabledRef.current) {
      fadeDisabledRef.current = false
      for (const m of messages) {
        arrivalTimesRef.current.set(m.id, Date.now())
      }
    }
    if (messages.length === 0) return

    const arrivalTimes = arrivalTimesRef.current
    const delay = nextFadeDelayMs(messages, arrivalTimes, messageDuration, Date.now())
    if (delay === null) return

    const timer = setTimeout(() => {
      // Sweep, not pop: a throttled background tab fires this once for many
      // overdue rows, and all of them must leave together. Pure filter — the
      // arrival-time pruning effect removes the swept ids on the same commit.
      const now = Date.now()
      setMessages((prev) =>
        prev.filter((m) => messageExpiry(m, arrivalTimes.get(m.id), messageDuration) > now)
      )
    }, delay)

    return () => clearTimeout(timer)
  }, [messages, messageDuration, disableMessageFade])

  const renderEventContent = (message: ChatMessage): React.ReactNode => (
    <EventContent message={message} />
  )

  const getPlatformColor = (platform: string): string => {
    switch (platform) {
      case 'twitch':
        return 'text-purple-400'
      case 'youtube':
        return 'text-red-400'
      case 'kick':
        return 'text-green-400'
      case 'tiktok':
        return 'text-tiktok'
      case 'discord':
        return 'text-discord'
      case 'owncast':
        return 'text-owncast'
      case 'goodgame':
        return 'text-goodgame'
      case 'picarto':
        return 'text-picarto'
      case 'facebook':
        return 'text-facebook'
      case 'instagram':
        return 'text-instagram'
      case 'altstream':
        return 'text-altstream'
      default:
        return 'text-slate-400'
    }
  }

  // Platform badge — single platform, or a combined badge when a message carries
  // multiple (a streamer's "send to all" echo collapsed into one message). Honors
  // the configured style (icon | text); for length ≤ 1 it renders exactly as before.
  const PlatformBadge = ({ message }: { message: ChatMessage }) => {
    const multi = Array.isArray(message.platforms) && message.platforms.length > 1
    const platforms = multi ? (message.platforms as string[]) : [message.platform]
    const title = platforms.join(', ')

    if (platformBadgeStyle === 'icon') {
      return (
        <span
          className="platform-badge platform-badge-icon flex items-center gap-0.5"
          title={title}
        >
          {platforms.map((p) => (
            <PlatformGlyph key={p} platform={p} className="inline-block h-4 w-4" />
          ))}
        </span>
      )
    }
    // Text style: join multiple platforms with '+', colored by the primary platform.
    return (
      <span
        className={clsx(
          'platform-badge platform-badge-text text-xs font-semibold uppercase',
          getPlatformColor(message.platform)
        )}
      >
        {platforms.join('+')}
      </span>
    )
  }

  // Kind dispatch (ADR-0068): the render route is unauthenticated and the
  // public config is its only source of truth about the overlay. Chat — and
  // the absent value every pre-column overlay carries — renders the chat feed
  // exactly as before; alerts overlays render the alert box, goal overlays the
  // goal bar, list overlays the leaderboard. This sits AFTER the last hook on purpose: React
  // requires a stable hook count across renders, and the kind can flip
  // mid-session (first render sees no config, the 30s refresh delivers one).
  // The effects above then run harmlessly against state nothing renders.
  // Until a config has loaded (or while its fetch keeps failing, e.g. during
  // a rollout), an alert frame is proof enough: the gateway only sends them
  // to alerts/goal/list sockets (ADR-0070). Without this the first alert sat
  // unrendered until the 30s config refresh.
  usePublicSeed(
    config?.overlay_type === 'goal' ? `/api/v1/overlays/public/${id}/goal` : null,
    goal.seed
  )
  usePublicSeed(
    config?.overlay_type === 'list' ? `/api/v1/overlays/${id}/list/top` : null,
    listBoard.seed
  )
  const kind = resolveOverlayKind(
    config?.overlay_type ?? (!config && alertQueue.current ? 'alerts' : undefined)
  )
  if (kind === 'alerts') {
    return <AlertPlayer alert={alertQueue.current} onDone={alertQueue.finish} />
  }
  if (kind === 'goal') {
    return <GoalBar state={goal.state} />
  }
  if (kind === 'list') {
    return <LeaderboardList top={listBoard.top} />
  }

  // Pending holds in the overlay's own white-on-slate bubble palette: the row
  // sits over the stream, not on an app surface with theme tokens.
  const autoModHoldRows = orderMessages(shownAutoModHolds, invertMessageOrder).map((hold) => (
    <div
      key={hold.heldMessageId}
      data-automod-hold={hold.heldMessageId}
      className="flex items-start gap-2 rounded-lg bg-slate-900/90 p-3 shadow-lg backdrop-blur-sm"
    >
      <ShieldAlert className="mt-1 h-4 w-4 shrink-0 text-red-400" aria-hidden />
      <div className="min-w-0 flex-1 break-words text-white">
        <span className="mr-2 rounded border border-red-400/60 px-1.5 py-0.5 text-[10px] font-semibold text-red-300 uppercase">
          {t('viewerOverlay.activity.automodHeldBadge')}
        </span>
        <span className="font-semibold whitespace-nowrap text-red-300">
          {hold.username || t('viewerOverlay.activity.someUser')}
        </span>
        <span className="text-slate-400">: </span>
        <span className="italic">{hold.heldText}</span>
        {hold.automodCategory && (
          <span className="ml-2 text-xs text-slate-400">{hold.automodCategory}</span>
        )}
      </div>
      {canResolveHolds && (
        <AutoModHoldButtons
          busy={hold.heldMessageId !== undefined && resolvingHoldIds.has(hold.heldMessageId)}
          onDecision={(decision) => handleAutoModDecision(hold, decision)}
        />
      )}
    </div>
  ))

  return (
    /*
     * feedAnchor 'bottom' makes this wrapper a flex column so the message
     * list's `mt-auto` has free space to absorb. The list must stay its only
     * IN-FLOW child for that to hold: the <style> blocks below are
     * `display: none` per the UA stylesheet and PlatformStatusIndicators
     * defaults to variant='fixed' (position: fixed), so neither becomes a flex
     * item. Adding an in-flow sibling here would split the free space and
     * un-anchor the feed.
     */
    <div
      ref={feedWrapperRef}
      className={clsx('min-h-screen w-full bg-transparent p-4', feedLayout.wrapperClass)}
      data-feed-anchor={feedLayout.dataAnchor}
      data-feed-order={feedLayout.dataOrder}
    >
      {/* Hide scrollbars and ensure transparent background */}
      <style
        dangerouslySetInnerHTML={{
          __html: `
        body {
          overflow: hidden !important;
          background: transparent !important;
        }
        body::-webkit-scrollbar {
          display: none !important;
        }
        * {
          scrollbar-width: none !important;
          -ms-overflow-style: none !important;
        }
      `,
        }}
      />
      {/*
       * SECURITY (audit L33): the following <style> blocks use
       * dangerouslySetInnerHTML for owner-authored CSS (visual settings, theme,
       * and raw custom_css) on a public overlay page. A CSP `style-src`
       * directive must constrain the blast radius (frontend-hardening agent
       * adds CSP via next.config.js headers). Do not remove this note until
       * CSP is in place.
       */}
      {visualSettingsCss.length > 0 && (
        <style dangerouslySetInnerHTML={{ __html: visualSettingsCss }} />
      )}
      {/* Legacy display-settings font-size, delivered by the shared component
          so the property name and unit match the preview. */}
      <LegacyFontSizeStyle fontSize={legacyFontSize} />
      {/* Bundled theme CSS first, then the user's raw custom_css overrides it. */}
      {themeCss.length > 0 && <style dangerouslySetInnerHTML={{ __html: themeCss }} />}
      {customCss.trim().length > 0 && <style dangerouslySetInnerHTML={{ __html: customCss }} />}

      {/* Platform Status Indicators */}
      {showPlatformIndicators && (
        <PlatformStatusIndicators
          configuredSources={sources}
          activeChannels={activeChannels}
          channelStatuses={channelStatuses}
        />
      )}

      {/* text-shadow inherits to every text node below, which is how the setting
          reaches nodes no rule names (pronoun pill, shared-chat tag, event body).
          It is NOT what makes the setting stick: this is a normal inline style,
          so any theme declaration beats it. The authoritative delivery is the
          rule visualSettingsToCss emits inside `@layer visual-customizer` (see
          OVERRIDE_RULES), which outranks the theme layer. Gradient usernames
          force the shadow off locally with an important inline style, which
          outranks both. */}
      {/* `mt-auto` (feedAnchor 'bottom') sits on the list itself, never on its
          children: `.overlay-live-body > * + *` in events.css shares this
          layer and would beat any child-level margin rule at equal
          specificity. */}
      <div
        className={clsx(
          'overlay-live-body space-y-3',
          feedLayout.bodyClass,
          // 'none' animates nothing, so there is no overshoot to clip and no
          // reason to impose `overflow-x: clip` on the feed.
          messageAnimation && messageAnimation !== 'none' && 'msg-anim-container'
        )}
        style={{ textShadow: 'var(--chat-text-shadow, none)', ...containerStyle }}
        // React propagates media load events, so these fire for every
        // descendant <img>/<video>: see scrollToNewest.
        onLoad={scrollToNewest}
        onLoadedMetadata={scrollToNewest}
      >
        {feedLayout.sentinelPosition === 'start' && (
          <div ref={messagesEndRef} className="scroll-anchor" />
        )}
        {/* Pending holds sit at the newest end of the feed, whichever end that is. */}
        {invertMessageOrder && autoModHoldRows}
        {orderMessages(messages, invertMessageOrder).map((message) => {
          const isSharedChat = message.metadata?.is_shared_chat === true
          const isEvent = message.event != null
          const eventTierClass = isEvent ? `event-tier-${message.event?.tier}` : ''
          const eventTypeClass = isEvent ? `event-type-${message.event?.type}` : ''

          return (
            /* The key must be POSITION-INDEPENDENT. It used to be
               `${message.id}-${index}`, and every path that shifts an index —
               `invert_message_order` (a prepend moves every row), the
               `max_messages` cap, the fade sweep's filter — changed every
               key at once, so React unmounted and remounted the whole feed and
               every row replayed its entry animation on every new message.
               `onChat` keeps ids unique, which is what makes the bare id safe. */
            <div
              key={message.id}
              data-message-id={message.id}
              data-platform={message.platform}
              data-event-type={isEvent ? message.event?.type : undefined}
              data-username={message.user?.username}
              {...{
                // Which palette fill this row takes. Keyed on arrival order, not
                // position, so a row keeps its colour as the feed scrolls (see
                // BubbleSlotTracker). Events keep their own themed chrome.
                [BUBBLE_SLOT_ATTR]: isEvent
                  ? undefined
                  : bubbleSlot(bubbleSlots, message.id, bubblePalette.length),
                // Marks the row for the by-username bubble rule
                // (userBubbleRules); the colour itself rides in the style
                // below as custom properties.
                'data-user-bubble': isEvent || bubbleColorFromUser === 'none' ? undefined : '',
              }}
              className={clsx(
                isEvent
                  ? ['event-message', eventTierClass, eventTypeClass]
                  : [
                      'chat-message rounded-lg p-3 shadow-lg backdrop-blur-sm',
                      messageAnimation
                        ? MESSAGE_ANIMATION_CLASS[messageAnimation]
                        : feedLayout.defaultEntryAnimationClass,
                      isSharedChat
                        ? 'border-2 border-purple-500/50 bg-purple-900/40'
                        : 'bg-slate-900/90',
                    ]
              )}
              style={
                isEvent
                  ? undefined
                  : {
                      ...(bubbleColorFromUser !== 'none'
                        ? userBubbleStyle(
                            message.user,
                            { bubbleUserColorOpacity },
                            bubbleColorFromUser
                          )
                        : {}),
                    }
              }
            >
              <div className="flex items-start gap-3">
                {/* Avatar */}
                {showAvatars && (
                  <div className="flex-shrink-0" style={{ overflow: 'visible' }}>
                    <UserAvatar
                      avatarUrl={message.user?.avatar_url}
                      frameUrl={message.user?.avatar_frame_url}
                      flairUrl={message.user?.avatar_flair_url}
                      size={40}
                      displayName={message.user?.display_name}
                    />
                  </div>
                )}

                {/* Message Content */}
                <div className="min-w-0 flex-1">
                  {/* Username and Platform */}
                  <div className="mb-1 flex flex-wrap items-center gap-2">
                    {/* Platform badge - render based on position and style settings */}
                    {showPlatformBadge && platformBadgePosition === 'before' && (
                      <PlatformBadge message={message} />
                    )}

                    {/* Regular Badges (before username when position is 'before') */}
                    {showBadges &&
                      platformBadgePosition === 'before' &&
                      message.user?.badges &&
                      message.user.badges.length > 0 && (
                        <div className="flex items-center gap-1">
                          {message.user.badges.map((badge, idx) =>
                            badge.name === 'allchat' ? (
                              <AllChatBadge key={idx} size={18} title={badge.name} />
                            ) : badge.name === 'allchat-premium' ? (
                              <PremiumBadge key={idx} size={18} title={badge.name} />
                            ) : badge.icon_url ? (
                              <Image
                                key={idx}
                                src={badge.icon_url}
                                alt={badge.name}
                                width={18}
                                height={18}
                                className="h-[1em] w-auto object-contain"
                                title={badge.name}
                              />
                            ) : (
                              <span
                                key={idx}
                                className="rounded bg-slate-700 px-1 py-0.5 text-xs leading-none text-slate-300"
                                title={badge.name}
                              >
                                {badge.name}
                              </span>
                            )
                          )}
                        </div>
                      )}

                    {/* Phase 9: Pronoun pill - before username */}
                    <PronounPill
                      showPronouns={showPronouns}
                      pronouns={message.user?.pronouns}
                      position={pronounPosition}
                      targetPosition="before"
                      color={pronounColor}
                    />
                    {/* Username */}
                    {showUsername &&
                      (message.user?.name_gradient ? (
                        <span
                          ref={(el) => {
                            if (el) {
                              // Clean drop shadow behind the gradient fill instead of a
                              // -webkit-text-stroke that muddied the colours (ADR-0044).
                              el.style.setProperty('-webkit-text-stroke', '0', 'important')
                              el.style.setProperty(
                                'text-shadow',
                                '0 1px 2px rgba(0,0,0,0.65), 0 0 2px rgba(0,0,0,0.5)',
                                'important'
                              )
                              el.style.setProperty('color', 'transparent', 'important')
                              el.style.setProperty(
                                '-webkit-text-fill-color',
                                'transparent',
                                'important'
                              )
                              el.style.setProperty('background-clip', 'text', 'important')
                              el.style.setProperty('-webkit-background-clip', 'text', 'important')
                            }
                          }}
                          className="chat-username username-gradient bg-clip-text text-sm font-semibold text-transparent"
                          style={{ backgroundImage: buildGradientCSS(message.user.name_gradient) }}
                        >
                          {message.user?.display_name || message.user?.username}
                        </span>
                      ) : (
                        <span
                          className="chat-username text-sm font-semibold"
                          style={{
                            color: resolveUsernameColor(message.user, {
                              staticColor: bubbleColorFromUser !== 'none',
                            }),
                          }}
                        >
                          {message.user?.display_name || message.user?.username}
                        </span>
                      ))}

                    {/* Phase 9: Pronoun pill - after username */}
                    <PronounPill
                      showPronouns={showPronouns}
                      pronouns={message.user?.pronouns}
                      position={pronounPosition}
                      targetPosition="after"
                      color={pronounColor}
                    />

                    {/* Platform badge after username (original position) */}
                    {showPlatformBadge && platformBadgePosition === 'after' && (
                      <PlatformBadge message={message} />
                    )}

                    {/* Shared Chat Indicator */}
                    {isSharedChat && (
                      <SharedChatOrigin
                        avatarUrl={message.metadata?.source_avatar_url}
                        displayName={message.metadata?.source_display_name}
                        size="1em"
                      />
                    )}

                    {/* Regular Badges (after username when position is 'after') */}
                    {showBadges &&
                      platformBadgePosition === 'after' &&
                      message.user?.badges &&
                      message.user.badges.length > 0 && (
                        <div className="flex items-center gap-1">
                          {message.user.badges.map((badge, idx) =>
                            badge.name === 'allchat' ? (
                              <AllChatBadge key={idx} size={18} title={badge.name} />
                            ) : badge.name === 'allchat-premium' ? (
                              <PremiumBadge key={idx} size={18} title={badge.name} />
                            ) : badge.icon_url ? (
                              <Image
                                key={idx}
                                src={badge.icon_url}
                                alt={badge.name}
                                width={18}
                                height={18}
                                className="h-[1em] w-auto object-contain"
                                title={badge.name}
                              />
                            ) : (
                              <span
                                key={idx}
                                className="rounded bg-slate-700 px-1 py-0.5 text-xs leading-none text-slate-300"
                                title={badge.name}
                              >
                                {badge.name}
                              </span>
                            )
                          )}
                        </div>
                      )}

                    {/* Source Channel Badges (for shared chat) */}
                    {isSharedChat &&
                      message.user?.source_badges &&
                      message.user.source_badges.length > 0 && (
                        <>
                          <span className="text-xs text-purple-300">|</span>
                          <div className="flex gap-1">
                            {message.user.source_badges.map((badge, idx) => (
                              <Image
                                key={`source-${idx}`}
                                src={badge.icon_url}
                                alt={badge.name}
                                width={16}
                                height={16}
                                className="h-4 w-4 rounded-sm object-contain ring-1 ring-purple-400/50"
                                title={`${badge.name} (source channel)`}
                              />
                            ))}
                          </div>
                        </>
                      )}
                  </div>

                  {/* Message Text with Emotes (or Event Content) */}
                  <div className="break-words text-white">
                    {message.event ? renderEventContent(message) : renderMessageContent(message)}
                  </div>

                  {!message.event && <MessageAttachments message={message} />}

                  {/* Timestamp */}
                  {showTimestamps && (
                    <div className="mt-1 text-xs text-slate-500">
                      {formatTime(new Date(message.timestamp))}
                    </div>
                  )}
                </div>
              </div>
            </div>
          )
        })}
        {!invertMessageOrder && autoModHoldRows}
        {feedLayout.sentinelPosition === 'end' && (
          <div ref={messagesEndRef} className="scroll-anchor" />
        )}
      </div>
    </div>
  )
}
