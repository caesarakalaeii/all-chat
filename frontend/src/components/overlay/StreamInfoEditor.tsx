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
 * Stream info editor for the overlay monitor view (ADR-0095).
 *
 * One collapsible panel listing the overlay's twitch/kick/youtube sources with
 * a title field, a category autocomplete (Twitch and Kick only; YouTube has no
 * game category) and a YouTube description field.
 *
 * Authorization is the caller's problem; the copy is not:
 *
 * - A source whose capability carries `can_edit_channel_info` renders its form.
 *   Every write is performed with the STREAMER's stored credential regardless of
 *   who clicks (no platform offers a delegated channel-edit scope), so a
 *   moderator granted channel_info edits in the streamer's name — that is the
 *   deliberate ADR-0048 exception ADR-0095 records.
 * - A source without the capability gets an explanatory line only. The panel
 *   NEVER links /upgrade for a non-owner: the gate is keyed on the streamer's
 *   plan, and /upgrade would sell them a plan that is not theirs to buy.
 * - The owner without the capability is shown the enable action, which runs the
 *   advanced-controls re-consent (the consent call sites now request
 *   `channel_info` alongside the moderation actions).
 *
 * Errors branch on what can clear them: a 403 with `requires_reauth` offers the
 * owner re-consent CTA; 409 not_live, 429 rate limit and 502 platform failure
 * get their own copy; everything else falls back to the ApiError message.
 */

'use client'

import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { ChevronDown, Loader2 } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { ApiError } from '@/lib/api/client'
import {
  isModerationReauthError,
  moderationApi,
  type ChannelInfo,
  type ChannelInfoCategory,
} from '@/lib/api/moderation'
import { useTranslations, type TFunction } from '@/lib/i18n'
import { toastManager } from '@/lib/toast'
import type { SourceCapability } from '@/lib/types/moderation'
import { cn } from '@/lib/utils'

/** Category autocomplete debounce, matching the usual search-as-you-type budget. */
const SEARCH_DEBOUNCE_MS = 300

/** Platforms the feature covers. Mirrors the backend's RequiredChannelInfoScope. */
const CHANNEL_INFO_PLATFORMS: ReadonlySet<string> = new Set(['twitch', 'kick', 'youtube'])

function errorMessage(err: unknown, fallback: string): string {
  return err instanceof ApiError ? err.message : fallback
}

/** The one source this editor row works on. */
export interface StreamInfoSource {
  platform: string
  channel_id: string
  channel_name: string
  can_edit_channel_info?: boolean
}

/**
 * The sources the panel renders, derived from the capabilities payload. Only
 * twitch/kick/youtube participate; TikTok and the rest have no channel-info API.
 */
export function streamInfoSources(capabilities: SourceCapability[]): StreamInfoSource[] {
  return capabilities
    .filter((s) => CHANNEL_INFO_PLATFORMS.has(s.platform))
    .map((s) => ({
      platform: s.platform,
      channel_id: s.channel_id,
      channel_name: s.channel_name,
      can_edit_channel_info: s.can_edit_channel_info === true,
    }))
}

interface StreamInfoEditorProps {
  overlayId: string
  /** Exactly one row per channel-info platform present on the overlay. */
  sources: StreamInfoSource[]
  /** Whether the viewer owns the overlay; decides which no-capability copy renders. */
  isOwner: boolean
  /** Owner re-consent for the platform (the moderation setup flow, which now requests channel_info). */
  onEnable: (platform: string) => void
}

export function StreamInfoEditor({ overlayId, sources, isOwner, onEnable }: StreamInfoEditorProps) {
  const t = useTranslations()
  const [open, setOpen] = useState(false)

  if (sources.length === 0) return null

  return (
    <section
      aria-labelledby="stream-info-heading"
      className="rounded-lg border border-border bg-surface"
    >
      <button
        type="button"
        aria-expanded={open}
        aria-controls="stream-info-body"
        onClick={() => setOpen((v) => !v)}
        className="flex w-full items-center justify-between gap-2 rounded-lg px-3 py-2 text-left text-sm font-medium text-text transition-colors hover:bg-surface-2 focus-visible:ring-2 focus-visible:ring-twitch focus-visible:outline-none"
      >
        {t('viewerOverlay.monitor.streamInfoTitle')}
        <ChevronDown
          className={cn(
            'h-4 w-4 shrink-0 text-text-dim transition-transform',
            open && 'rotate-180'
          )}
        />
      </button>
      <p id="stream-info-heading" className="sr-only">
        {t('viewerOverlay.monitor.streamInfoTitle')}
      </p>
      {open && (
        <div id="stream-info-body" className="space-y-3 border-t border-border px-3 py-3">
          {sources.map((s) => (
            <StreamInfoRow
              key={s.channel_id}
              overlayId={overlayId}
              source={s}
              isOwner={isOwner}
              onEnable={onEnable}
            />
          ))}
        </div>
      )}
    </section>
  )
}

interface StreamInfoRowProps {
  overlayId: string
  source: StreamInfoSource
  isOwner: boolean
  onEnable: (platform: string) => void
}

function StreamInfoRow({ overlayId, source, isOwner, onEnable }: StreamInfoRowProps) {
  const t = useTranslations()

  if (source.can_edit_channel_info !== true) {
    // No upgrade link for a moderator: the gate is keyed on the streamer's plan.
    // The owner instead gets the enable action, which clears it via re-consent.
    return (
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-text-dim">
        <span>
          {t('viewerOverlay.monitor.streamInfoNotEnabled', { platform: source.platform })}
        </span>
        {isOwner && (
          <Button
            type="button"
            variant="link"
            size="sm"
            className="h-auto p-0 font-medium"
            onClick={() => onEnable(source.platform)}
          >
            {t('viewerOverlay.monitor.streamInfoEnableAction')}
          </Button>
        )}
      </div>
    )
  }

  return <StreamInfoForm overlayId={overlayId} source={source} />
}

interface StreamInfoFormProps {
  overlayId: string
  source: StreamInfoSource
}

function StreamInfoForm({ overlayId, source }: StreamInfoFormProps) {
  const t = useTranslations()
  const supportsCategory = source.platform === 'twitch' || source.platform === 'kick'
  const supportsDescription = source.platform === 'youtube'

  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [title, setTitle] = useState('')
  const [description, setDescription] = useState('')
  const [category, setCategory] = useState('')
  const [loaded, setLoaded] = useState(false)

  // loading starts true from useState; a remount (new source) re-runs this effect
  // and the async callbacks below reset it, so no sync setState is needed here.
  useEffect(() => {
    let cancelled = false
    moderationApi
      .getChannelInfo(overlayId, source.platform, source.channel_id)
      .then((info: ChannelInfo) => {
        if (cancelled) return
        setTitle(info.title)
        setCategory(info.category_name ?? '')
        setDescription(info.description ?? '')
        setLoaded(true)
      })
      .catch(() => {
        if (!cancelled) setLoaded(false)
      })
      .finally(() => {
        if (!cancelled) setLoading(false)
      })
    return () => {
      cancelled = true
    }
  }, [overlayId, source.platform, source.channel_id])

  const save = useCallback(
    async (body: { title?: string; description?: string; category_id?: string }) => {
      setSaving(true)
      try {
        await moderationApi.updateChannelInfo(overlayId, source.platform, source.channel_id, body)
        toastManager.add({
          title: t('viewerOverlay.monitor.streamInfoSaved'),
          type: 'success',
        })
      } catch (err) {
        const fallback = t('viewerOverlay.monitor.streamInfoSaveFailed')
        let message = errorMessage(err, fallback)
        if (isModerationReauthError(err)) {
          message = t('viewerOverlay.monitor.streamInfoReauthNeeded', {
            platform: source.platform,
          })
        } else if (err instanceof ApiError) {
          if (err.status === 409) {
            message = t('viewerOverlay.monitor.streamInfoNotLive')
          } else if (err.status === 429) {
            message = t('viewerOverlay.monitor.streamInfoRateLimited')
          } else if (err.status === 502) {
            message = t('viewerOverlay.monitor.streamInfoPlatformFailed', {
              platform: source.platform,
            })
          }
        }
        toastManager.add({ title: message, type: 'error' })
      } finally {
        setSaving(false)
      }
    },
    [overlayId, source.platform, source.channel_id, t]
  )

  const submitTitle = () => {
    if (!loaded || title.trim().length === 0) return
    void save({ title: title.trim() })
  }

  const submitDescription = () => {
    if (!loaded) return
    void save({ description })
  }

  return (
    <form
      onSubmit={(e) => {
        e.preventDefault()
        submitTitle()
      }}
      className="space-y-2"
    >
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs font-medium text-text-sub">
          {source.channel_name || source.platform}
        </span>
        {loading && <Loader2 className="h-3.5 w-3.5 animate-spin text-text-dim" />}
      </div>

      <div className="flex gap-2">
        <Input
          type="text"
          value={title}
          maxLength={140}
          aria-label={t('viewerOverlay.monitor.streamInfoTitleLabel')}
          disabled={loading || saving}
          onChange={(e) => setTitle(e.target.value)}
          placeholder={t('viewerOverlay.monitor.streamInfoTitlePlaceholder')}
        />
        <Button type="submit" variant="outline" size="sm" disabled={loading || saving}>
          {saving
            ? t('viewerOverlay.monitor.streamInfoSaving')
            : t('viewerOverlay.monitor.streamInfoSave')}
        </Button>
      </div>

      {supportsCategory && (
        <CategoryField
          t={t}
          overlayId={overlayId}
          source={source}
          category={category}
          onCategoryChange={setCategory}
          disabled={loading || saving}
          busy={saving}
          onApply={(categoryId) => void save({ category_id: categoryId })}
        />
      )}

      {supportsDescription && (
        <div className="flex flex-col gap-2">
          <label className="text-xs text-text-sub" htmlFor="stream-info-description">
            {t('viewerOverlay.monitor.streamInfoDescriptionLabel')}
          </label>
          <textarea
            id="stream-info-description"
            className="min-h-16 rounded-md border border-border-md bg-bg px-2 py-1.5 text-sm text-text focus-visible:ring-2 focus-visible:ring-twitch focus-visible:outline-none"
            value={description}
            maxLength={5000}
            disabled={loading || saving}
            onChange={(e) => setDescription(e.target.value)}
          />
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="self-start"
            disabled={loading || saving}
            onClick={() => void submitDescription()}
          >
            {saving
              ? t('viewerOverlay.monitor.streamInfoSaving')
              : t('viewerOverlay.monitor.streamInfoSave')}
          </Button>
        </div>
      )}
    </form>
  )
}

interface CategoryFieldProps {
  t: TFunction
  overlayId: string
  source: StreamInfoSource
  category: string
  onCategoryChange: (v: string) => void
  disabled: boolean
  busy: boolean
  /** Applies the typed name's resolved id. A name with no hit applies nothing. */
  onApply: (categoryId: string) => void
}

function CategoryField({
  t,
  overlayId,
  source,
  category,
  onCategoryChange,
  disabled,
  busy,
  onApply,
}: CategoryFieldProps) {
  const [results, setResults] = useState<ChannelInfoCategory[]>([])
  const [searching, setSearching] = useState(false)
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const lastQueryRef = useRef('')

  // Search-as-you-type, debounced. The last query wins: stale responses are
  // dropped by comparing the query the response belongs to.
  useEffect(() => {
    const query = category.trim()
    if (timerRef.current) clearTimeout(timerRef.current)
    timerRef.current = setTimeout(() => {
      // The clear happens inside the timer too: a short query and a previous
      // result list must both end up cleared, without a sync setState in the
      // effect body.
      if (query.length < 2) {
        setResults([])
        return
      }
      setSearching(true)
      lastQueryRef.current = query
      moderationApi
        .searchChannelInfoCategories(overlayId, source.platform, source.channel_id, query)
        .then((res) => {
          if (lastQueryRef.current === res.query) setResults(res.categories)
        })
        .catch(() => setResults([]))
        .finally(() => setSearching(false))
    }, SEARCH_DEBOUNCE_MS)
    return () => {
      if (timerRef.current) clearTimeout(timerRef.current)
    }
  }, [category, overlayId, source.platform, source.channel_id])

  // The category the GET returned has a name but the row only knows its own id
  // once a search hit is chosen; remembering the resolved id lets "Apply"
  // re-save the same category without a second search round-trip.
  const [pickedId, setPickedId] = useState<string | null>(null)
  const exact = useMemo(
    () => results.find((r) => r.name.toLowerCase() === category.trim().toLowerCase()),
    [results, category]
  )
  const applicableId = pickedId ?? exact?.id ?? null

  return (
    <div className="flex gap-2">
      <div className="relative min-w-0 flex-1">
        <Input
          type="text"
          value={category}
          aria-label={t('viewerOverlay.monitor.streamInfoCategoryLabel')}
          disabled={disabled}
          onChange={(e) => {
            setPickedId(null)
            onCategoryChange(e.target.value)
          }}
          placeholder={t('viewerOverlay.monitor.streamInfoCategoryPlaceholder')}
        />
        {results.length > 0 && (
          <ul
            aria-label={t('viewerOverlay.monitor.streamInfoCategoryLabel')}
            className="absolute z-10 mt-1 max-h-48 w-full overflow-y-auto rounded-lg border border-border bg-surface shadow-sm"
          >
            {results.map((r) => (
              <li key={r.id}>
                <button
                  type="button"
                  aria-current={applicableId === r.id ? 'true' : undefined}
                  className="block w-full truncate px-2 py-1.5 text-left text-xs text-text transition-colors hover:bg-surface-2 focus-visible:bg-surface-2 focus-visible:outline-none"
                  onClick={() => {
                    setPickedId(r.id)
                    onCategoryChange(r.name)
                    setResults([])
                  }}
                >
                  {r.name}
                </button>
              </li>
            ))}
          </ul>
        )}
      </div>
      {searching && <Loader2 className="mt-2 h-3.5 w-3.5 animate-spin text-text-dim" />}
      <Button
        type="button"
        variant="outline"
        size="sm"
        disabled={disabled || busy || applicableId === null}
        onClick={() => applicableId !== null && onApply(applicableId)}
      >
        {t('viewerOverlay.monitor.streamInfoApplyCategory')}
      </Button>
    </div>
  )
}
