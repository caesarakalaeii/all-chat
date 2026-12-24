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

import { describe, it, expect } from 'vitest'
import {
  MAX_BUBBLE_PALETTE,
  resolveBubblePalette,
  visualSettingsToCss,
} from '../visual-settings-to-css'
import type { VisualSettings } from '@/lib/types/visual-settings'
import { buildOutlineShadow } from '../text-outline'

describe('visualSettingsToCss', () => {
  it('returns empty string for empty input', () => {
    expect(visualSettingsToCss({})).toBe('')
  })

  it('returns empty string for undefined-only input', () => {
    expect(visualSettingsToCss({ fontFamily: undefined, messageColor: undefined })).toBe('')
  })

  it('emits only set properties for partial input', () => {
    const result = visualSettingsToCss({ fontFamily: 'Inter', messageColor: '#ffffff' })

    expect(result).toContain('@layer visual-customizer')
    expect(result).toContain(':root')
    expect(result).toContain('--chat-font-family: Inter;')
    expect(result).toContain('--chat-message-color: #ffffff;')

    // Properties not set must not appear
    expect(result).not.toContain('--chat-font-weight')
    expect(result).not.toContain('--chat-bubble-bg-color')
  })

  it('emits all properties for full input', () => {
    const full: Required<VisualSettings> = {
      fontFamily: 'Inter',
      fontWeight: '400',
      lineHeight: '1.5',
      letterSpacing: '0px',
      fontSize: '16px',
      textShadow: '0 1px 2px rgba(0, 0, 0, 0.6)',
      messageColor: '#ffffff',
      usernameColor: '#aaaaaa',
      timestampColor: '#666666',
      usernameFontFamily: 'Inter',
      timestampFontFamily: 'Georgia',
      usernameFontWeight: '600',
      usernameFontSize: '14px',
      timestampFontSize: '11px',
      overlayBgColor: '#000000',
      overlayBgOpacity: '0.5',
      overlayPadding: '16px',
      bubbleBgColor: '#111111',
      bubbleBgOpacity: '0.9',
      bubbleBorderRadius: '8px',
      bubbleBorderWidth: '1px',
      bubbleBorderColor: '#333333',
      bubblePadding: '12px',
      bubbleShadow: 'none',
      // Differently-coloured bubbles: emitted as rules, never as --chat-* vars,
      // so they must not move the custom-property count asserted below.
      bubblePalette: ['#111111', '#222222'],
      twitchBubbleBg: '#2a1b3d',
      youtubeBubbleBg: '#3d1b1b',
      kickBubbleBg: '#1b3d22',
      tiktokBubbleBg: '#1b333d',
      discordBubbleBg: '#22253d',
      owncastBubbleBg: '#241b3d',
      goodgameBubbleBg: '#1b2a3d',
      picartoBubbleBg: '#1b3d26',
      facebookBubbleBg: '#1b2940',
      instagramBubbleBg: '#2b1220',
      altstreamBubbleBg: '#3d2a1b',
      messageGap: '8px',
      avatarGap: '4px',
      backdropBlur: '0px',
      maxWidth: '100%',
      showAvatars: 'inline',
      showBadges: 'inline',
      showTimestamps: 'block',
      showPlatformBadge: 'inline',
      showPlatformIndicators: 'block',
      showEmotes: 'inline',
      showUsername: 'inline',
      avatarSize: '40px',
      badgeSize: '18px',
      emoteScale: '1',
      overlayScale: '1.5',
      twitchAccent: '#9146ff',
      youtubeAccent: '#ff0000',
      kickAccent: '#00e701',
      tiktokAccent: '#000000',
      discordAccent: '#5865f2',
      owncastAccent: '#9b7ff5',
      goodgameAccent: '#52709c',
      picartoAccent: '#1aa455',
      facebookAccent: '#1877f2',
      instagramAccent: '#e1306c',
      altstreamAccent: '#f97316',
      showSuperChat: 'block',
      showSubscriptions: 'block',
      showRaids: 'block',
      showBits: 'block',
      showMembershipGift: 'block',
      superChatSizeModifier: '1',
      subscriptionSizeModifier: '1',
      raidSizeModifier: '1',
      bitsSizeModifier: '1',
      membershipGiftSizeModifier: '1.2',
      platformBadgePosition: 'before',
      platformBadgeStyle: 'text',
      // Message entry animation (not CSS-driven, not emitted as CSS properties)
      messageAnimation: 'fly-left',
      // Pronoun display (not CSS-driven, not emitted as CSS properties)
      showPronouns: 'inline',
      pronounPosition: 'after',
      pronounColor: '#7B68EE',
      // By-username bubble colouring (not CSS-driven per se — one generated
      // rule keyed on [data-user-bubble], no --chat-* vars)
      bubbleColorFromUser: 'background',
      bubbleUserColorOpacity: '0.85',
    }

    const result = visualSettingsToCss(full)

    expect(result).toContain('@layer visual-customizer')
    expect(result).toContain('--chat-font-family: Inter;')
    expect(result).toContain('--platform-twitch-accent: #9146ff;')
    expect(result).toContain('--platform-discord-accent: #5865f2;')
    expect(result).toContain('--platform-owncast-accent: #9b7ff5;')
    expect(result).toContain('--platform-altstream-accent: #f97316;')
    expect(result).toContain('--chat-show-super-chat: block;')
    expect(result).toContain('--chat-bits-size-modifier: 1;')
    expect(result).toContain('--chat-membership-gift-size-modifier: 1.2;')
    // platformBadgePosition and platformBadgeStyle are not CSS properties, so not emitted
    expect(result).not.toContain('platformBadgePosition')
    expect(result).not.toContain('platformBadgeStyle')
    // messageAnimation is applied as a .msg-anim-* class, never as a CSS property
    expect(result).not.toContain('messageAnimation')
    expect(result).not.toContain('fly-left')
    // All 60 CSS properties present (49 + 11 platform accents; the platform
    // bubble fills are rules-only and never counted here)
    expect((result.match(/--chat-|--platform-/g) ?? []).length).toBe(60)
    // The by-username mode emits its [data-user-bubble] rule, not variables.
    // Background mode emits only the fill half; the border half is emitted only
    // when the mode is border (see the test below).
    expect(result).toContain('div[data-user-bubble]:not(.event-message):not(.scroll-anchor)')
    expect(result).toContain(
      'background-color: var(--row-user-bg, var(--row-user-bg-image, transparent));'
    )
    expect(result).not.toContain('border-color: var(--row-user-border-color, transparent);')
  })

  it('wraps output in correct cascade layer syntax', () => {
    const result = visualSettingsToCss({ fontFamily: 'Roboto' })
    expect(result.trim()).toMatch(/^@layer visual-customizer \{/)
    expect(result).toContain('  :root {')
    expect(result.trim()).toMatch(/\}$/)
  })

  it('emits --chat-username-font-family for usernameFontFamily', () => {
    const result = visualSettingsToCss({ usernameFontFamily: 'Inter' })
    expect(result).toContain('--chat-username-font-family: Inter;')
  })

  it('emits --chat-timestamp-font-family for timestampFontFamily', () => {
    const result = visualSettingsToCss({ timestampFontFamily: 'Georgia' })
    expect(result).toContain('--chat-timestamp-font-family: Georgia;')
  })

  it('emits --chat-text-shadow for textShadow, including multi-shadow values', () => {
    const result = visualSettingsToCss({
      textShadow: '0 1px 2px rgba(0, 0, 0, 0.9), 0 2px 6px rgba(0, 0, 0, 0.7)',
    })
    expect(result).toContain(
      '--chat-text-shadow: 0 1px 2px rgba(0, 0, 0, 0.9), 0 2px 6px rgba(0, 0, 0, 0.7);'
    )
  })
})

/**
 * A `--chat-*` variable that nothing consumes paints nothing, and plain inline
 * styles lose to any theme declaration for the same property. So these
 * settings are also emitted as rules inside `@layer visual-customizer`, the top
 * computed layer on overlay pages: at normal weight they already beat every
 * theme rule (themes are wrapped into `@layer marketplace-themes`), while the
 * user's unlayered manual CSS still outranks them. Emitted only when set.
 */
describe('visualSettingsToCss forced overrides', () => {
  const OUTLINE = '1px 1px 0 #000, -1px 1px 0 #000'

  it('forces text-shadow on the text nodes themes restyle, on both surfaces', () => {
    const result = visualSettingsToCss({ textShadow: OUTLINE })

    for (const scope of ['.overlay-live-body', '.overlay-preview-body']) {
      for (const node of ['.break-words', '.chat-username', '.text-xs.text-slate-500']) {
        expect(result).toContain(`${scope} ${node}`)
      }
    }
    expect(result).toContain(`text-shadow: ${OUTLINE};`)
  })

  it('forces box-shadow on chat rows only — never events, never the sentinel', () => {
    const result = visualSettingsToCss({ bubbleShadow: '0 2px 6px rgba(0, 0, 0, 0.5)' })

    expect(result).toContain('.overlay-live-body > div:not(.event-message):not(.scroll-anchor)')
    expect(result).toContain('.overlay-preview-body > div:not(.event-message):not(.scroll-anchor)')
    expect(result).toContain('box-shadow: 0 2px 6px rgba(0, 0, 0, 0.5);')
  })

  it('recolours a platform badge via both color and the SVG shape fill', () => {
    const result = visualSettingsToCss({ twitchAccent: '#9146ff' })

    expect(result).toContain(".overlay-live-body [data-platform='twitch'] .platform-badge,")
    expect(result).toContain(".overlay-preview-body [data-platform='twitch'] .platform-badge {")
    expect(result).toContain(".overlay-live-body [data-platform='twitch'] .platform-badge svg *")
    expect(result).toContain('color: #9146ff;')
    expect(result).toContain('fill: #9146ff;')
    // Only the platform that was set
    expect(result).not.toContain("data-platform='youtube'")
  })

  it('recolours the Altstream badge like every other platform', () => {
    const result = visualSettingsToCss({ altstreamAccent: '#f97316' })

    expect(result).toContain(".overlay-live-body [data-platform='altstream'] .platform-badge svg *")
    expect(result).toContain('fill: #f97316;')
  })

  it('emits no forced rule for an unset setting, leaving the theme alone', () => {
    const result = visualSettingsToCss({ fontFamily: 'Inter' })

    expect(result).not.toContain('!important')
    expect(result).not.toContain('.overlay-live-body')
  })

  it('stays inside the cascade layer', () => {
    const result = visualSettingsToCss({ textShadow: OUTLINE })
    expect(result.trim()).toMatch(/^@layer visual-customizer \{/)
    expect(result.trim()).toMatch(/\}$/)
    // one layer block only — the vars and the forced rules share it
    expect((result.match(/@layer/g) ?? []).length).toBe(1)
  })

  it('skips a value with unbalanced parens instead of corrupting the block', () => {
    const result = visualSettingsToCss({
      textShadow: '0 1px 2px rgba(0, 0, 0, 0.9',
      messageColor: '#ffffff',
    })
    expect(result).not.toContain('text-shadow')
    expect(result).toContain('--chat-message-color: #ffffff;')
  })
})

/**
 * Differently-coloured bubbles. A palette is a list rather than a single value,
 * so it can only ever be delivered as rules — keyed on the per-row
 * `data-bubble-slot` the overlay surfaces write, because :nth-child shifts as
 * the feed prunes.
 */
describe('visualSettingsToCss bubble fills', () => {
  it('emits one rule per palette entry, on both surfaces', () => {
    const result = visualSettingsToCss({ bubblePalette: ['#111111', '#222222', '#333333'] })

    for (const scope of ['.overlay-live-body', '.overlay-preview-body']) {
      for (const slot of [0, 1, 2]) {
        expect(result).toContain(`${scope} > div[data-bubble-slot='${slot}']:not(.event-message)`)
      }
    }
    expect(result).toContain('background-color: #333333;')
    expect(result).not.toContain("data-bubble-slot='3'")
  })

  it('ignores a palette that cannot cycle', () => {
    // One colour is just "Bubble background" — cycling needs at least two.
    expect(visualSettingsToCss({ bubblePalette: ['#111111'] })).toBe('')
    expect(visualSettingsToCss({ bubblePalette: [] })).toBe('')
    expect(resolveBubblePalette({ bubblePalette: ['#111111'] })).toEqual([])
  })

  it('clamps the palette to MAX_BUBBLE_PALETTE', () => {
    const tooMany = Array.from({ length: MAX_BUBBLE_PALETTE + 3 }, (_, i) => `#00000${i}`)
    expect(resolveBubblePalette({ bubblePalette: tooMany })).toHaveLength(MAX_BUBBLE_PALETTE)
    expect(visualSettingsToCss({ bubblePalette: tooMany })).not.toContain(
      `data-bubble-slot='${MAX_BUBBLE_PALETTE}'`
    )
  })

  it('drops unusable palette entries rather than emitting broken CSS', () => {
    expect(
      resolveBubblePalette({ bubblePalette: ['#111111', 'rgba(0, 0, 0, 0.5', '#222222'] })
    ).toEqual(['#111111', '#222222'])
  })

  it('fills a platform bubble on both surfaces', () => {
    const result = visualSettingsToCss({ twitchBubbleBg: '#2a1b3d' })

    expect(result).toContain(".overlay-live-body > div[data-platform='twitch']:not(.event-message)")
    expect(result).toContain(
      ".overlay-preview-body > div[data-platform='twitch']:not(.event-message)"
    )
    expect(result).toContain('background-color: #2a1b3d;')
    expect(result).not.toContain("data-platform='youtube'")
  })

  it('fills an Altstream bubble', () => {
    const result = visualSettingsToCss({ altstreamBubbleBg: '#3d2a1b' })

    expect(result).toContain(
      ".overlay-live-body > div[data-platform='altstream']:not(.event-message)"
    )
    expect(result).toContain('background-color: #3d2a1b;')
  })

  /**
   * The precedence rule. Both selectors are one class + one attribute, so
   * specificity ties and source order decides — the platform rule has to come
   * after every palette rule.
   */
  it('puts platform fills after the palette so they win on those rows', () => {
    const result = visualSettingsToCss({
      bubblePalette: ['#111111', '#222222'],
      twitchBubbleBg: '#2a1b3d',
    })

    const lastSlot = result.lastIndexOf('data-bubble-slot')
    const firstPlatform = result.indexOf("data-platform='twitch'")
    expect(lastSlot).toBeGreaterThan(-1)
    expect(firstPlatform).toBeGreaterThan(lastSlot)
  })

  it('never paints an event card', () => {
    const result = visualSettingsToCss({
      bubblePalette: ['#111111', '#222222'],
      discordBubbleBg: '#22253d',
    })
    const rules = result.split('\n').filter((line) => line.includes('> div['))
    expect(rules.length).toBeGreaterThan(0)
    for (const rule of rules) {
      expect(rule).toContain(':not(.event-message)')
    }
  })
})

describe('visualSettingsToCss flat bubble background', () => {
  it('emits the flat fill on both feed scopes for a set color', () => {
    const css = visualSettingsToCss({ bubbleBgColor: '#111111' })
    expect(css).toContain('.overlay-live-body > div:not(.event-message):not(.scroll-anchor)')
    expect(css).toContain('.overlay-preview-body > div:not(.event-message):not(.scroll-anchor)')
    expect(css).toContain('background-color: #111111;')
  })

  it('folds the legacy sibling opacity into the hex alpha channel', () => {
    const css = visualSettingsToCss({ bubbleBgColor: '#111111', bubbleBgOpacity: '0.9' })
    expect(css).toContain('background-color: #111111e6;')
  })

  it('emits no flat-fill rule for an unset color', () => {
    // Opacity alone never paints a fill; only its :root variable is emitted.
    expect(visualSettingsToCss({ bubbleBgOpacity: '0.5' })).not.toContain('background-color:')
  })

  it('skips an unbalanced-parens color instead of corrupting the block', () => {
    const css = visualSettingsToCss({ bubbleBgColor: 'rgba(0, 0, 0, 0.5' })
    expect(css).not.toContain('background-color: rgba(0, 0, 0, 0.5')
  })

  it('passes non-hex values through verbatim', () => {
    const css = visualSettingsToCss({
      bubbleBgColor: 'linear-gradient(90deg, #111111, #222222)',
    })
    expect(css).toContain('background-color: linear-gradient(90deg, #111111, #222222);')
  })

  it('emits the flat fill before the palette rules so the palette wins ties', () => {
    const css = visualSettingsToCss({
      bubbleBgColor: '#111111',
      bubblePalette: ['#222222', '#333333'],
    })
    const flat = css.indexOf('background-color: #111111;')
    const palette = css.indexOf("div[data-bubble-slot='0']")
    expect(flat).toBeGreaterThan(-1)
    expect(palette).toBeGreaterThan(flat)
  })
})

/**
 * The outline's thickness is the setting; the `text-shadow` declaration is only
 * a rendering of it (see text-outline.ts). Re-deriving the declaration here is
 * what let the #833 geometry be fixed for overlays that had already saved a
 * value, with no migration and no second visit to the editor — so it is the
 * emitter, not the stored string, that has to be asserted.
 */
describe('visualSettingsToCss outline geometry', () => {
  // Exactly what #833 wrote to visual_settings at 4px: eight compass points at
  // radius 4, which rendered as detached copies of the text.
  const GHOSTED_833_4PX = [
    '4px 0px 0 rgba(0, 0, 0, 0.85)',
    '0px 4px 0 rgba(0, 0, 0, 0.85)',
    '-4px 0px 0 rgba(0, 0, 0, 0.85)',
    '0px -4px 0 rgba(0, 0, 0, 0.85)',
    '4px 4px 0 rgba(0, 0, 0, 0.85)',
    '-4px 4px 0 rgba(0, 0, 0, 0.85)',
    '-4px -4px 0 rgba(0, 0, 0, 0.85)',
    '4px -4px 0 rgba(0, 0, 0, 0.85)',
  ].join(', ')

  it('re-emits a stored outline at the same width in the current geometry', () => {
    const result = visualSettingsToCss({ textShadow: GHOSTED_833_4PX })

    expect(result).toContain(`--chat-text-shadow: ${buildOutlineShadow(4)};`)
    expect(result).toContain(`text-shadow: ${buildOutlineShadow(4)};`)
    expect(result).not.toContain(GHOSTED_833_4PX)
  })

  it('leaves a shadow that is not an outline exactly as the user wrote it', () => {
    const glow = '0 0 8px #00ffff, 0 0 16px #00ffff'
    const result = visualSettingsToCss({ textShadow: glow })

    expect(result).toContain(`--chat-text-shadow: ${glow};`)
    expect(result).toContain(`text-shadow: ${glow};`)
  })
})
