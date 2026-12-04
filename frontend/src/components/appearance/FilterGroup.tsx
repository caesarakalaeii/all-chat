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

import React, { useState } from 'react'
import { Input } from '@/components/ui/input'
import { Button } from '@/components/ui/button'
import { X } from 'lucide-react'
import { ToggleSwitch } from './ToggleSwitch'
import { SliderControl } from './SliderControl'
import { AdvancedDisclosure } from '@/components/editor/AdvancedDisclosure'
import { getTranslations, useTranslations } from '@/lib/i18n'
import type { FilterSettings } from '@/lib/types/overlay'

export interface FilterGroupProps {
  filterSettings: FilterSettings
  onChange: (patch: Partial<FilterSettings>) => void
}

/**
 * Label of the say-hi toggle, exported because sectionRegistry must index the
 * exact string this component renders or the editor search cannot find it.
 *
 * Read at module scope through getTranslations() rather than through the hook,
 * so importers outside a component still see the one string the toggle renders.
 */
export const SAY_HI_TOGGLE_LABEL = getTranslations()('overlayEditor.filters.hideSayHi')

const COMMON_BOTS = [
  'nightbot',
  'streamelements',
  'moobot',
  'fossabot',
  'soundalerts',
  'streamlabs',
  'stay_hydrated_bot',
  'serybot',
  'wizebot',
  'botisimo',
]

function TagInput({
  tags,
  onAdd,
  onRemove,
  placeholder,
}: {
  tags: string[]
  onAdd: (tag: string) => void
  onRemove: (tag: string) => void
  placeholder: string
}) {
  const t = useTranslations()
  const [draft, setDraft] = useState('')

  function handleKeyDown(e: React.KeyboardEvent<HTMLInputElement>) {
    if ((e.key === 'Enter' || e.key === ',') && draft.trim()) {
      e.preventDefault()
      const value = draft.trim().toLowerCase()
      if (!tags.includes(value)) {
        onAdd(value)
      }
      setDraft('')
    }
    if (e.key === 'Backspace' && draft === '' && tags.length > 0) {
      onRemove(tags[tags.length - 1])
    }
  }

  return (
    <div className="flex flex-wrap gap-1 rounded-lg border border-border bg-surface p-2">
      {tags.map((tag) => (
        <span
          key={tag}
          className="flex items-center gap-1 rounded bg-surface-2 px-2 py-0.5 text-xs text-text"
        >
          {tag}
          <Button
            type="button"
            onClick={() => onRemove(tag)}
            aria-label={t('overlayEditor.filters.removeTag', { tag })}
            variant="ghost"
            size="icon-xs"
          >
            <X className="h-3 w-3" />
          </Button>
        </span>
      ))}
      <Input
        size="sm"
        className={
          // eslint-disable-next-line tailwindcss/no-unnecessary-arbitrary-value -- px is intentional here: this is a fixed-size caret floor for the tag input, sized against the customiser panel rather than the 12px label text beside it, sized to the layout it sits in rather than to the reading text, so it must not grow with the root font size the way the suggested rem-relative utility would
          'min-w-[120px] flex-1 border-0 bg-transparent focus-visible:ring-0'
        }
        value={draft}
        onChange={(e) => setDraft(e.target.value)}
        onKeyDown={handleKeyDown}
        placeholder={placeholder}
      />
    </div>
  )
}

export function FilterGroup({ filterSettings, onChange }: FilterGroupProps): React.ReactElement {
  const t = useTranslations()

  function handleAddUser(username: string) {
    onChange({ banned_users: [...(filterSettings.banned_users ?? []), username] })
  }
  function handleRemoveUser(username: string) {
    onChange({ banned_users: (filterSettings.banned_users ?? []).filter((u) => u !== username) })
  }
  function handleAddWord(word: string) {
    onChange({ banned_words: [...(filterSettings.banned_words ?? []), word] })
  }
  function handleRemoveWord(word: string) {
    onChange({ banned_words: (filterSettings.banned_words ?? []).filter((w) => w !== word) })
  }
  function handleAddSayHiPhrase(phrase: string) {
    onChange({ say_hi_extra_phrases: [...(filterSettings.say_hi_extra_phrases ?? []), phrase] })
  }
  function handleRemoveSayHiPhrase(phrase: string) {
    onChange({
      say_hi_extra_phrases: (filterSettings.say_hi_extra_phrases ?? []).filter((p) => p !== phrase),
    })
  }

  function handleAddCommonBots() {
    const existing = new Set((filterSettings.banned_users ?? []).map((u) => u.toLowerCase()))
    const toAdd = COMMON_BOTS.filter((bot) => !existing.has(bot))
    if (toAdd.length > 0) {
      onChange({ banned_users: [...(filterSettings.banned_users ?? []), ...toAdd] })
    }
  }

  return (
    <div className="space-y-4">
      <div>
        <p className="mb-1 text-sm text-text-sub">{t('overlayEditor.filters.blockedUsernames')}</p>
        <TagInput
          tags={filterSettings.banned_users ?? []}
          onAdd={handleAddUser}
          onRemove={handleRemoveUser}
          placeholder={t('overlayEditor.filters.blockedUsernamesPlaceholder')}
        />
        <Button
          type="button"
          variant="link"
          size="xs"
          className="mt-1 h-auto p-0"
          onClick={handleAddCommonBots}
        >
          {t('overlayEditor.filters.addCommonBots')}
        </Button>
      </div>
      <div>
        <p className="mb-1 text-sm text-text-sub">{t('overlayEditor.filters.blockedKeywords')}</p>
        <TagInput
          tags={filterSettings.banned_words ?? []}
          onAdd={handleAddWord}
          onRemove={handleRemoveWord}
          placeholder={t('overlayEditor.filters.blockedKeywordsPlaceholder')}
        />
        <label htmlFor="keyword-action" className="mt-2 mb-1 block text-sm text-text-sub">
          {t('overlayEditor.filters.keywordAction')}
        </label>
        {/* Absent reads as 'hide', the behaviour of every overlay saved before
            this control existed. */}
        <select
          id="keyword-action"
          data-testid="keyword-action-select"
          value={filterSettings.keyword_action ?? 'hide'}
          onChange={(e) => onChange({ keyword_action: e.target.value as 'hide' | 'mask' })}
          className="w-full rounded-lg border border-border bg-surface px-3 py-1.5 text-sm text-text"
        >
          <option value="hide">{t('overlayEditor.filters.keywordActionHide')}</option>
          <option value="mask">{t('overlayEditor.filters.keywordActionMask')}</option>
        </select>
        <p className="mt-1 text-xs text-text-dim">{t('overlayEditor.filters.keywordActionNote')}</p>
      </div>
      <ToggleSwitch
        label={t('overlayEditor.filters.hideCommands')}
        checked={filterSettings.hide_commands ?? false}
        onChange={(checked) => onChange({ hide_commands: checked })}
      />
      <div>
        <ToggleSwitch
          label={SAY_HI_TOGGLE_LABEL}
          checked={filterSettings.hide_youtube_say_hi ?? false}
          onChange={(checked) => onChange({ hide_youtube_say_hi: checked })}
        />
        <p className="mt-1 text-xs text-text-dim">{t('overlayEditor.filters.hideSayHiNote')}</p>
      </div>
      {/* Only offered while the filter is on: the phrases do nothing on their own. */}
      {(filterSettings.hide_youtube_say_hi ?? false) && (
        <div>
          <p className="mb-1 text-sm text-text-sub">{t('overlayEditor.filters.sayHiPhrases')}</p>
          <TagInput
            tags={filterSettings.say_hi_extra_phrases ?? []}
            onAdd={handleAddSayHiPhrase}
            onRemove={handleRemoveSayHiPhrase}
            placeholder={t('overlayEditor.filters.sayHiPhrasesPlaceholder')}
          />
          <p className="mt-1 text-xs text-text-dim">
            {t('overlayEditor.filters.sayHiPhrasesNote')}
          </p>
        </div>
      )}
      {/* Low-traffic fine-tuning lives behind Advanced (ADR-0042) */}
      <AdvancedDisclosure count={1}>
        <SliderControl
          label={t('overlayEditor.filters.minMessageLength')}
          value={filterSettings.min_message_length ?? 0}
          min={0}
          max={200}
          step={1}
          unit={t('overlayEditor.filters.charsUnit')}
          onChange={(v) => onChange({ min_message_length: v })}
        />
      </AdvancedDisclosure>
    </div>
  )
}
