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

import { Check, X } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { useTranslations } from '@/lib/i18n'

export interface AutoModHoldButtonsProps {
  /** Disable both buttons while this hold's resolve request is in flight. */
  busy?: boolean
  onDecision: (decision: 'approve' | 'deny') => void
}

/**
 * Approve/deny button pair for a PENDING AutoMod hold. One component so the
 * monitor's chat rows, the activity log rows and the OBS overlay render the
 * same affordance with the same accessible names. Callers gate on the
 * capabilities contract (owner + can_moderate + mod_log_granted) and on the
 * hold still being unresolved; this component only renders the pair.
 */
export function AutoModHoldButtons({ busy, onDecision }: AutoModHoldButtonsProps) {
  const t = useTranslations()
  return (
    <span className="inline-flex shrink-0 items-center gap-1">
      <Button
        type="button"
        variant="ghost"
        size="icon-xs"
        disabled={busy}
        onClick={() => onDecision('approve')}
        aria-label={t('viewerOverlay.automod.approve')}
        title={t('viewerOverlay.automod.approve')}
        className="bg-success/15 text-success hover:bg-success/25 hover:text-success"
      >
        <Check className="h-4 w-4" strokeWidth={3} />
      </Button>
      <Button
        type="button"
        variant="ghost"
        size="icon-xs"
        disabled={busy}
        onClick={() => onDecision('deny')}
        aria-label={t('viewerOverlay.automod.deny')}
        title={t('viewerOverlay.automod.deny')}
        className="bg-destructive/15 text-destructive hover:bg-destructive/25 hover:text-destructive"
      >
        <X className="h-4 w-4" strokeWidth={3} />
      </Button>
    </span>
  )
}
