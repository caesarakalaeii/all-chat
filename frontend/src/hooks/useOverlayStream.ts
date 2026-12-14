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

'use client'

/**
 * useOverlayStream — the shared realtime pipeline for a public overlay.
 *
 * Extracted from `app/overlay/[id]/page.tsx` so the OBS overlay and the
 * observability view (`.../view`) share one implementation of the subtle
 * connection rules: WebSocket lifecycle, exponential-backoff reconnect, the
 * `?since=` replay watermark (persisted to localStorage), id dedup, message
 * enrichment, the public-config fetch (+30s refresh) and platform_status state.
 *
 * The hook deliberately does NOT own the message array, filtering, fade, sound
 * or TTS — those policies differ per consumer. Instead it pushes enriched
 * messages out via callbacks (`onChat`/`onMessageUpdate`/`onDeletion`) and the
 * consumer applies them to its own state.
 */

import { useEffect, useRef, useState } from 'react'

import { sortMessageBadges } from '@/lib/badgeOrder'
import { resolveTwitchBadgeIcons } from '@/lib/twitchBadges'
import type { ChatMessage, DeletionMetadata, PlatformStatus } from '@/lib/types/message'
import type { PublicOverlayConfig } from '@/lib/types/overlay'
import { preloadOverlayEmotes } from '@/lib/utils/preloadEmotes'
import {
  advanceWatermark,
  classifyEnvelope,
  computeBackoffDelay,
  HEARTBEAT_INTERVAL_MS,
  isConnectionStale,
  isSourceRecovery,
  LIVENESS_TIMEOUT_MS,
  makeSeenIdCache,
  parseNameGradientGuard,
  platformStatusReducer,
  RECOVERY_REPLAY_COOLDOWN_MS,
  sourceKey,
  WATCHDOG_INTERVAL_MS,
  type PlatformStatusState,
} from '@/core/overlayStreamCore'
import type { SourceInfo } from '@/components/PlatformStatusIndicators'
import type { AlertFrame } from '@/lib/types/alert'
import type { GoalFrame, ListUpdateFrame } from '@/lib/types/goal'

// Single definition, owned by the badge's pure label helper so the two cannot
// drift; re-exported here because this hook is where consumers expect it.
export type { ConnectionStatus } from '@/lib/utils/connectionStatusLabel'
import type { ConnectionStatus } from '@/lib/utils/connectionStatusLabel'

export interface UseOverlayStreamOptions {
  /**
   * Optional user JWT. When present it is appended to the WebSocket URL as
   * `&token=` so the gateway can authenticate the connection (used by the
   * authenticated monitor view; the public OBS overlay leaves it undefined).
   * A late-hydrated token rebinds the socket once.
   */
  token?: string
  /**
   * Render-only ("disconnect-protection") mode: appends `&passive=true` so the
   * gateway attaches the socket WITHOUT asserting overlay demand. A 24/7 OBS
   * instance can stay connected without keeping YouTube discovery running (and
   * getting parked after the 1h give-up); the streamer triggers discovery from
   * their chat monitor when they go live. Chat still renders normally.
   */
  passive?: boolean
  /** Enriched, deduped regular chat message (no event, or a non-deletion event). */
  onChat?: (message: ChatMessage) => void
  /**
   * Enriched `message_update` (no dedup — may repeat). A TikTok like aggregate
   * (matched by aggregation_id) or a chat message whose media arrived late
   * (Discord link preview, matched by id).
   */
  onMessageUpdate?: (message: ChatMessage) => void
  /** A deletion to apply. `source` is 'replay' for reconnect-buffered deletions, 'live' otherwise. */
  onDeletion?: (deletion: DeletionMetadata, source: 'replay' | 'live') => void
  /**
   * A Twitch moderation-log or AutoMod frame (`channel.moderate`,
   * `automod.message.hold`/`update`), passed through as raw metadata because the
   * action set is open-ended — interpreting it is the consumer's job. The
   * frame's own `channel_id` (e.g. the Twitch broadcaster login it rode on)
   * comes alongside, so per-channel actions such as resolving an AutoMod hold
   * can be targeted without parsing the metadata bag.
   */
  onModAction?: (
    metadata: Record<string, unknown>,
    source: 'replay' | 'live',
    channelId?: string
  ) => void
  /**
   * An alert frame (alerts/goal/list overlays, ADR-0070). Passed through
   * undeduped: alerts carry their own alert_id, and the alert queue dedups.
   */
  onAlert?: (alert: AlertFrame) => void
  /** A goal overlay's current value (ADR-0072). */
  onGoal?: (goal: GoalFrame) => void
  /** A list overlay board's re-ranked top entries (ADR-0072). */
  onListUpdate?: (update: ListUpdateFrame) => void
  /** Fired once per successful (re)connection. */
  onConnected?: () => void
}

export interface UseOverlayStreamResult {
  /** Raw public config JSON (display/filter/visual/sources/emote set). null until first load. */
  config: PublicOverlayConfig | null
  /**
   * `sourceKey()` -> SourceInfo, from the overlay's configured sources. Keyed
   * by platform AND channel id because a channel id alone collides between
   * platforms — see `sourceKey`.
   */
  sources: Map<string, SourceInfo>
  /** `sourceKey()`s currently reporting 'connected'. */
  activeChannels: Set<string>
  /** `sourceKey()` -> latest PlatformStatus. */
  channelStatuses: Map<string, PlatformStatus>
  connectionStatus: ConnectionStatus
  reconnectAttempts: number
  /**
   * The most recent reconnect asked for messages since a watermark the gateway
   * no longer holds, so some messages from the gap are gone for good. Sticky
   * for the session: it describes a hole in the feed the moderator is looking
   * at, which a later clean reconnect does not fill in.
   *
   * Always `false` against a gateway that predates the `replay_truncated` flag.
   */
  replayTruncated: boolean
}

const SEEN_ID_CAPACITY = 1024

export function useOverlayStream(
  id: string,
  options: UseOverlayStreamOptions
): UseOverlayStreamResult {
  const [config, setConfig] = useState<PublicOverlayConfig | null>(null)
  const [sources, setSources] = useState<Map<string, SourceInfo>>(new Map())
  const [platformState, setPlatformState] = useState<PlatformStatusState>({
    activeChannels: new Set(),
    channelStatuses: new Map(),
  })
  const [reconnectAttempts, setReconnectAttempts] = useState(0)
  const [forceReconnect, setForceReconnect] = useState(0)
  const [connectionStatus, setConnectionStatus] = useState<ConnectionStatus>('connecting')
  const [replayTruncated, setReplayTruncated] = useState(false)

  const wsRef = useRef<WebSocket | null>(null)
  const reconnectTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const lastSeenTimestampRef = useRef<number>(0)
  const seenCacheRef = useRef(makeSeenIdCache(SEEN_ID_CAPACITY))
  // Liveness state: the heartbeat sender, the silence watchdog, the timestamp
  // of the last inbound frame, and a handle to the current connection's
  // reconnect trigger (so window-level online/visibility handlers can poke it).
  const heartbeatRef = useRef<ReturnType<typeof setInterval> | null>(null)
  const watchdogRef = useRef<ReturnType<typeof setInterval> | null>(null)
  const lastActivityRef = useRef<number>(0)
  const requestReconnectRef = useRef<((immediate?: boolean) => void) | null>(null)
  // Consecutive failed reconnects since the last successful open. The source of
  // truth for both the backoff curve and the `reconnectAttempts` render state —
  // a ref (not the captured state) so a successful open resets it for the next
  // drop instead of escalating from wherever the last burst left off.
  const attemptsRef = useRef(0)

  // Source-recovery self-heal: the last-seen platform_status per source key (tracked
  // independently of render state, so we can spot a down->connected transition inside
  // onmessage), and the timestamp of the last recovery-triggered replay so a burst of
  // recoveries collapses into a single reconnect.
  const lastStatusRef = useRef<Map<string, string>>(new Map())
  const lastRecoveryReplayRef = useRef<number>(0)

  // Whether we've already warmed the browser emote cache for this mount. Gated
  // so the 30s config refresh doesn't re-trigger the preload burst.
  const emotesPreloadedRef = useRef(false)

  // Keep callbacks fresh without re-subscribing the socket (mirrors the
  // filterSettingsRef/maxMessagesRef trick the overlay page used inline).
  const optsRef = useRef(options)
  useEffect(() => {
    optsRef.current = options
  })

  // Load public overlay config on mount, then refresh every 30s. Only the raw
  // config + the sources map live here; interpreting config into display state
  // is the consumer's job (the overlay and the view want very different things).
  useEffect(() => {
    let cancelled = false
    const loadConfig = async () => {
      try {
        const response = await fetch(`/api/v1/overlays/public/${id}/config`)
        if (!response.ok) throw new Error('failed to load config')
        const data = (await response.json()) as PublicOverlayConfig
        if (cancelled) return
        setConfig(data)
        if (Array.isArray(data.sources)) {
          // Keyed `${platform}:${channel_id}` via sourceKey, never by the bare
          // channel_id: the same handle on two platforms is common and would
          // otherwise overwrite itself, dropping a source with no error.
          const next = new Map<string, SourceInfo>()
          data.sources.forEach((source) => {
            next.set(sourceKey(source.platform, source.channel_id), {
              platform: source.platform,
              channelId: source.channel_id,
              channelName: source.channel_name || source.channel_id,
            })
          })
          setSources(next)

          // Warm the browser image cache with this overlay's emotes before the
          // first chat message arrives, so emotes render instead of briefly
          // flashing their text fallback. Fire-and-forget, once per mount.
          if (!emotesPreloadedRef.current && data.sources.length > 0) {
            emotesPreloadedRef.current = true
            void preloadOverlayEmotes(
              data.sources.map((source) => ({
                platform: source.platform,
                channelId: source.channel_id,
              })),
              { seventvSetId: data.seventv_emote_set_id }
            )
          }
        }
      } catch (error) {
        console.warn('[useOverlayStream] Failed to load config', error)
      }
    }
    loadConfig()
    const interval = setInterval(loadConfig, 30000)
    return () => {
      cancelled = true
      clearInterval(interval)
    }
  }, [id])

  // WebSocket lifecycle. Deps are intentionally just [id, forceReconnect]: the
  // socket re-binds only when the overlay changes or a scheduled reconnect
  // fires. `sources` is captured at bind time on purpose — re-reading it live
  // would change the documented behavior (e.g. the "accept all while sources is
  // empty" config-load race). Reconnect/liveness bookkeeping lives in refs so it
  // survives across binds without forcing a re-subscribe.
  useEffect(() => {
    const storageKey = `ws_last_seen_${id}`
    const storedTimestamp = localStorage.getItem(storageKey)
    if (storedTimestamp) {
      lastSeenTimestampRef.current = parseInt(storedTimestamp, 10)
    }

    const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
    let wsUrl = `${protocol}//${window.location.host}/ws/overlay/${id}`
    const params: string[] = []
    if (lastSeenTimestampRef.current > 0) {
      params.push(`since=${lastSeenTimestampRef.current}`)
    }
    if (options.passive) {
      params.push('passive=true')
    }
    if (params.length > 0) {
      wsUrl += `?${params.join('&')}`
    }

    setConnectionStatus(attemptsRef.current > 0 ? 'reconnecting' : 'connecting')

    const persist = (ms: number) => {
      try {
        localStorage.setItem(storageKey, String(ms))
      } catch {
        /* storage may be unavailable; replay still works in-session */
      }
    }

    // SECURITY (audit H5): token sent via WebSocket subprotocol
    // (`bearer.<token>`) instead of URL query to avoid leaking into
    // access/proxy logs.
    const ws = new WebSocket(wsUrl, options.token ? [`bearer.${options.token}`] : undefined)
    wsRef.current = ws
    lastActivityRef.current = 0 // no inbound frame yet on this socket

    const clearLivenessTimers = () => {
      if (heartbeatRef.current) {
        clearInterval(heartbeatRef.current)
        heartbeatRef.current = null
      }
      if (watchdogRef.current) {
        clearInterval(watchdogRef.current)
        watchdogRef.current = null
      }
    }

    const fireReconnect = () => {
      reconnectTimeoutRef.current = null
      setReconnectAttempts(attemptsRef.current) // mirror the ref into render state
      setForceReconnect(Date.now())
    }

    // Single funnel for every "this socket is gone, reconnect" trigger: the
    // server close, the silence watchdog, and the online/visibility handlers.
    // `scheduled` is per-socket so each connection schedules exactly one
    // reconnect, no matter how many triggers fire.
    let scheduled = false
    const requestReconnect = (immediate = false) => {
      if (scheduled) {
        // Already tearing this socket down. A fresh "network is back" / "tab is
        // visible" signal collapses any remaining backoff so recovery is instant.
        if (immediate && reconnectTimeoutRef.current) {
          clearTimeout(reconnectTimeoutRef.current)
          reconnectTimeoutRef.current = setTimeout(fireReconnect, 0)
        }
        return
      }
      scheduled = true
      clearLivenessTimers()
      // Detach handlers before closing so the browser's asynchronous onclose
      // (fired after close()) can't re-enter and schedule a second reconnect.
      ws.onopen = null
      ws.onmessage = null
      ws.onerror = null
      ws.onclose = null
      try {
        ws.close()
      } catch {
        /* already closing */
      }
      setConnectionStatus('reconnecting')
      // immediate (online/visibility) retries now and restarts the backoff curve;
      // a normal drop backs off from the current attempt count, then increments.
      const delay = immediate ? 0 : computeBackoffDelay(attemptsRef.current)
      attemptsRef.current = immediate ? 1 : attemptsRef.current + 1
      if (reconnectTimeoutRef.current) clearTimeout(reconnectTimeoutRef.current)
      reconnectTimeoutRef.current = setTimeout(fireReconnect, delay)
    }
    requestReconnectRef.current = requestReconnect

    ws.onopen = () => {
      lastActivityRef.current = Date.now()
      attemptsRef.current = 0 // success resets the backoff curve for the next drop
      setReconnectAttempts(0)
      setConnectionStatus('open')
      optsRef.current.onConnected?.()

      // Heartbeat: send an app-level ping the gateway echoes as a pong. That
      // pong (or any chat/status frame) refreshes lastActivity below.
      heartbeatRef.current = setInterval(() => {
        if (ws.readyState === WebSocket.OPEN) {
          try {
            ws.send(JSON.stringify({ type: 'ping', timestamp: new Date().toISOString() }))
          } catch {
            /* a failed send means the socket is gone; the watchdog will catch it */
          }
        }
      }, HEARTBEAT_INTERVAL_MS)

      // Watchdog: prolonged inbound silence means the path died without an
      // onclose (half-open socket). Force the reconnect ourselves.
      watchdogRef.current = setInterval(() => {
        if (isConnectionStale(lastActivityRef.current, Date.now())) {
          requestReconnect(false)
        }
      }, WATCHDOG_INTERVAL_MS)
    }

    ws.onmessage = async (event) => {
      lastActivityRef.current = Date.now() // ANY inbound frame proves liveness
      try {
        const envelope = JSON.parse(event.data)
        const classified = classifyEnvelope(envelope)

        switch (classified.kind) {
          case 'replay':
            classified.deletions.forEach((deletion) =>
              optsRef.current.onDeletion?.(deletion, 'replay')
            )
            return

          case 'deletion':
            // Deletions advance the watermark by wall-clock (they carry no
            // message timestamp), matching the original overlay behavior.
            lastSeenTimestampRef.current = Date.now()
            persist(lastSeenTimestampRef.current)
            optsRef.current.onDeletion?.(classified.deletion, 'live')
            return

          case 'modAction':
            // Like deletions, these carry no message timestamp of their own, so
            // the watermark advances by wall-clock.
            lastSeenTimestampRef.current = Date.now()
            persist(lastSeenTimestampRef.current)
            optsRef.current.onModAction?.(classified.metadata, 'live', classified.channelId)
            return

          case 'chat': {
            let message = classified.message
            if (seenCacheRef.current.markSeen(message.id)) return // drop duplicate
            const advanced = advanceWatermark(lastSeenTimestampRef.current, message.timestamp)
            if (advanced !== lastSeenTimestampRef.current) {
              lastSeenTimestampRef.current = advanced
              persist(advanced)
            }
            message = await resolveTwitchBadgeIcons(message)
            message = sortMessageBadges(message)
            parseNameGradientGuard(message.user)
            optsRef.current.onChat?.(message)
            return
          }

          case 'update': {
            // No dedup for aggregate updates (they intentionally repeat by id).
            let message = classified.message
            const advanced = advanceWatermark(lastSeenTimestampRef.current, message.timestamp)
            if (advanced !== lastSeenTimestampRef.current) {
              lastSeenTimestampRef.current = advanced
              persist(advanced)
            }
            message = await resolveTwitchBadgeIcons(message)
            message = sortMessageBadges(message)
            parseNameGradientGuard(message.user)
            optsRef.current.onMessageUpdate?.(message)
            return
          }

          case 'status': {
            const status = classified.status
            const key = sourceKey(status.platform, status.channel_id)
            const configured = sources.size === 0 || sources.has(key)
            const prevStatus = lastStatusRef.current.get(key)
            if (configured) lastStatusRef.current.set(key, status.status)
            setPlatformState((prev) => platformStatusReducer(prev, status, sources))

            // Self-heal: a configured source we saw go down has come back. The transport
            // never dropped (so the watchdog never fired), but we may have silently missed
            // messages while it was down. Reconnect with ?since= so the gateway replays the
            // gap — no manual page refresh needed. Debounced so a burst of recoveries (or a
            // flapping source) collapses into a single replay.
            if (configured && isSourceRecovery(prevStatus, status.status)) {
              const now = Date.now()
              if (now - lastRecoveryReplayRef.current >= RECOVERY_REPLAY_COOLDOWN_MS) {
                lastRecoveryReplayRef.current = now
                requestReconnect(true)
              }
            }
            return
          }

          case 'alert':
            optsRef.current.onAlert?.(classified.alert)
            return

          case 'goal':
            optsRef.current.onGoal?.(classified.goal)
            return

          case 'listUpdate':
            optsRef.current.onListUpdate?.(classified.update)
            return

          case 'connected':
            // Latch, never clear: a gap already in the feed stays a gap.
            if (classified.replayTruncated) setReplayTruncated(true)
            return

          case 'ignore':
            return
        }
      } catch (error) {
        console.error('[useOverlayStream] Failed to parse message:', error)
      }
    }

    ws.onerror = (error) => {
      console.error('[useOverlayStream] WebSocket error:', error)
    }

    ws.onclose = () => {
      requestReconnect(false)
    }

    return () => {
      clearLivenessTimers()
      if (reconnectTimeoutRef.current) {
        clearTimeout(reconnectTimeoutRef.current)
        reconnectTimeoutRef.current = null
      }
      if (requestReconnectRef.current === requestReconnect) {
        requestReconnectRef.current = null
      }
      // Detach so a post-unmount async onclose can't schedule a stray reconnect.
      ws.onopen = null
      ws.onmessage = null
      ws.onerror = null
      ws.onclose = null
      if (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING) {
        ws.close()
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- `sources` captured at bind time by design; reconnect bookkeeping lives in refs
  }, [id, forceReconnect, options.token, options.passive])

  // Recover instantly when the environment signals the network is usable again:
  // the OS reports connectivity (`online`) or the streamer refocuses a
  // background tab (`visibilitychange`). A backgrounded tab is throttled, so its
  // socket can die long before the watchdog timer (also throttled) would notice;
  // these events let us reconnect the moment the tab is interactive again.
  // Only references stable refs, so it binds once for the hook's lifetime.
  useEffect(() => {
    const reconnectIfDead = () => {
      const ws = wsRef.current
      if (!ws || ws.readyState === WebSocket.CONNECTING) return // nothing to do / already trying
      const healthy =
        ws.readyState === WebSocket.OPEN && !isConnectionStale(lastActivityRef.current, Date.now())
      if (healthy) return
      requestReconnectRef.current?.(true)
    }
    const onVisible = () => {
      if (document.visibilityState === 'visible') reconnectIfDead()
    }
    window.addEventListener('online', reconnectIfDead)
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      window.removeEventListener('online', reconnectIfDead)
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [])

  return {
    config,
    sources,
    activeChannels: platformState.activeChannels,
    channelStatuses: platformState.channelStatuses,
    connectionStatus,
    reconnectAttempts,
    replayTruncated,
  }
}
