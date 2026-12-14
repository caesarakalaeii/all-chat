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

import { AutoModHoldButtons } from '@/components/overlay/AutoModHoldButtons'
import { ShieldAlert } from 'lucide-react'
import { TIME_ONLY, formatDateTime, useTranslations } from '@/lib/i18n'
import type { ModEntryData } from '@/lib/utils/overlayViewModel'

// Typographic quotation marks around the held message. Punctuation, not copy —
// the text between them is viewer-authored and never translated (same pair as
// ActivityPanel renders for the activity row).
const OPEN_QUOTE = '\u201c'
const CLOSE_QUOTE = '\u201d'

export interface AutoModHoldRowProps {
  hold: ModEntryData
  /** Whether the approve/deny buttons render. */
  canResolve: boolean
  busy?: boolean
  onDecision: (decision: 'approve' | 'deny') => void
  /** Milliseconds since epoch, rendered as a timestamp when `showTime`. */
  showTime?: boolean
  className?: string
}

/**
 * A PENDING AutoMod hold rendered inline in a chat feed: the held message's
 * author and text, marked as held, with the approve/deny pair when the caller
 * allows it. The row disappears when the resolution frame folds the hold
 * (`mergeAutoModResolution`), so there is no resolved state to render here.
 */
export function AutoModHoldRow({
  hold,
  canResolve,
  busy,
  onDecision,
  showTime,
  className,
}: AutoModHoldRowProps) {
  const t = useTranslations()
  const user = hold.username || hold.targetUserId || t('viewerOverlay.activity.someUser')
  return (
    <div
      data-automod-hold={hold.heldMessageId}
      className={clsx(
        'flex items-start gap-2 border-b border-border/60 bg-youtube/5 px-3 py-1.5 text-sm leading-relaxed',
        className
      )}
    >
      {showTime && (
        <span className="shrink-0 pt-0.5 font-mono text-xs text-text-dim tabular-nums select-none">
          {formatDateTime(new Date(hold.at), TIME_ONLY)}
        </span>
      )}
      <ShieldAlert className="h-4 w-4 shrink-0 pt-0.5 text-youtube" aria-hidden />
      <div className="min-w-0 flex-1">
        <span className="font-semibold text-youtube">{user}</span>
        <span className="text-text-dim">: </span>
        <span className="text-text italic">
          {OPEN_QUOTE}
          {hold.heldText}
          {CLOSE_QUOTE}
        </span>
        {hold.automodCategory && (
          <span className="ml-2 rounded border border-border/60 px-1.5 py-0.5 text-[10px] font-semibold text-text-dim uppercase">
            {hold.automodCategory}
          </span>
        )}
      </div>
      {canResolve && <AutoModHoldButtons busy={busy} onDecision={onDecision} />}
    </div>
  )
}
