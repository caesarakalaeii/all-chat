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

import type { VisualSettings } from '@/lib/types/visual-settings'
import { canonicalizeTextShadow } from './text-outline'
import { withLegacyOpacity } from './hex-alpha'

/**
 * Authoritative mapping from VisualSettings field names to CSS custom property names.
 * Order determines declaration order in the generated CSS string.
 */
export const PROPERTY_MAP: ReadonlyArray<[keyof VisualSettings, string]> = [
  // Typography
  ['fontFamily', '--chat-font-family'],
  ['fontWeight', '--chat-font-weight'],
  ['lineHeight', '--chat-line-height'],
  ['letterSpacing', '--chat-letter-spacing'],
  ['fontSize', '--chat-font-size'],
  ['textShadow', '--chat-text-shadow'],
  // Colors
  ['messageColor', '--chat-message-color'],
  ['usernameColor', '--chat-username-color'],
  ['timestampColor', '--chat-timestamp-color'],
  // Username typography
  ['usernameFontFamily', '--chat-username-font-family'],
  ['timestampFontFamily', '--chat-timestamp-font-family'],
  ['usernameFontWeight', '--chat-username-font-weight'],
  ['usernameFontSize', '--chat-username-font-size'],
  ['timestampFontSize', '--chat-timestamp-font-size'],
  // Background & Bubbles
  ['overlayBgColor', '--chat-overlay-bg-color'],
  ['overlayBgOpacity', '--chat-overlay-bg-opacity'],
  ['overlayPadding', '--chat-overlay-padding'],
  ['bubbleBgColor', '--chat-bubble-bg-color'],
  ['bubbleBgOpacity', '--chat-bubble-bg-opacity'],
  ['bubbleBorderRadius', '--chat-bubble-border-radius'],
  ['bubbleBorderWidth', '--chat-bubble-border-width'],
  ['bubbleBorderColor', '--chat-bubble-border-color'],
  ['bubblePadding', '--chat-bubble-padding'],
  ['bubbleShadow', '--chat-bubble-shadow'],
  ['messageGap', '--chat-message-gap'],
  ['avatarGap', '--chat-avatar-gap'],
  ['backdropBlur', '--chat-backdrop-blur'],
  ['maxWidth', '--chat-max-width'],
  // Visibility
  ['showAvatars', '--chat-show-avatars'],
  ['showBadges', '--chat-show-badges'],
  ['showTimestamps', '--chat-show-timestamps'],
  ['showPlatformBadge', '--chat-show-platform-badge'],
  ['showPlatformIndicators', '--chat-show-platform-indicators'],
  ['showEmotes', '--chat-show-emotes'],
  ['showUsername', '--chat-show-username'],
  // Sizing
  ['avatarSize', '--chat-avatar-size'],
  ['badgeSize', '--chat-badge-size'],
  ['emoteScale', '--chat-emote-scale'],
  ['overlayScale', '--chat-overlay-scale'],
  // Platform accents
  ['twitchAccent', '--platform-twitch-accent'],
  ['youtubeAccent', '--platform-youtube-accent'],
  ['kickAccent', '--platform-kick-accent'],
  ['tiktokAccent', '--platform-tiktok-accent'],
  ['discordAccent', '--platform-discord-accent'],
  ['owncastAccent', '--platform-owncast-accent'],
  ['goodgameAccent', '--platform-goodgame-accent'],
  ['picartoAccent', '--platform-picarto-accent'],
  ['facebookAccent', '--platform-facebook-accent'],
  ['instagramAccent', '--platform-instagram-accent'],
  ['altstreamAccent', '--platform-altstream-accent'],
  // Event visibility
  ['showSuperChat', '--chat-show-super-chat'],
  ['showSubscriptions', '--chat-show-subscriptions'],
  ['showRaids', '--chat-show-raids'],
  ['showBits', '--chat-show-bits'],
  ['showMembershipGift', '--chat-show-membership-gift'],
  // Event size modifiers
  ['superChatSizeModifier', '--chat-super-chat-size-modifier'],
  ['subscriptionSizeModifier', '--chat-subscription-size-modifier'],
  ['raidSizeModifier', '--chat-raid-size-modifier'],
  ['bitsSizeModifier', '--chat-bits-size-modifier'],
  ['membershipGiftSizeModifier', '--chat-membership-gift-size-modifier'],
]

/**
 * Presence flags: emitted as `1` when the paired field is set, absent otherwise.
 *
 * A theme reading `var(--chat-bubble-bg-color, <own colour>)` cannot tell which
 * branch it got, and a theme whose look varies the bubble colour PER ROW needs
 * to know. Sticky Notes gives every note a different paper; the moment the user
 * picks one colour that variety has to move somewhere else, so the theme
 * multiplies a per-note shading wash by this flag — absent (`0`) leaves its own
 * three papers pixel-identical, `1` restores the note-to-note rhythm on top of
 * the user's colour.
 *
 * Deliberately NOT `--chat-*`/`--platform-*` prefixed: theme-css-parser
 * reverse-maps those out of a theme's `var()` usages, so a flag under that
 * prefix would warn as an unknown variable and be read back as a setting.
 */
const PRESENCE_FLAGS: ReadonlyArray<[keyof VisualSettings, string]> = [
  ['bubbleBgColor', '--customizer-bubble-bg-set'],
]

/**
 * Values with unbalanced parentheses are partial extractions of complex CSS
 * functions (e.g. a truncated `linear-gradient`) and corrupt every declaration
 * that follows them in the block.
 */
function hasBalancedParens(value: string): boolean {
  return (value.match(/\(/g) ?? []).length === (value.match(/\)/g) ?? []).length
}

/** Feed-body scope hook, one per overlay surface (live OBS page + editor preview). */
const FEED_SCOPES = ['.overlay-live-body', '.overlay-preview-body'] as const

/**
 * A chat row. Events are excluded (their chrome is theme-owned through the
 * `--event-*` tokens) and so is `.scroll-anchor`, the invisible auto-scroll
 * sentinel — globals.css resets it `height/padding/margin: 0 !important`
 * UNLAYERED, which outranks this whole layer, so anything styling rows from
 * inside a layer has to skip it by selector or the sentinel grows a box.
 */
const CHAT_ROW = '> div:not(.event-message):not(.scroll-anchor)'

/**
 * The text nodes bundled themes restyle. A `text-shadow` on the feed body does
 * inherit down to these, but inheritance loses to any direct declaration — and
 * every bundled theme has one.
 */
const TEXT_NODES = ['.break-words', '.chat-username', '.text-xs.text-slate-500'] as const

/** VisualSettings field → the `data-platform` value whose badge it recolours. */
const ACCENT_PLATFORMS: ReadonlyArray<[keyof VisualSettings, string]> = [
  ['twitchAccent', 'twitch'],
  ['youtubeAccent', 'youtube'],
  ['kickAccent', 'kick'],
  ['tiktokAccent', 'tiktok'],
  ['owncastAccent', 'owncast'],
  ['goodgameAccent', 'goodgame'],
  ['picartoAccent', 'picarto'],
  ['facebookAccent', 'facebook'],
  ['instagramAccent', 'instagram'],
  ['altstreamAccent', 'altstream'],
  ['discordAccent', 'discord'],
]

interface OverrideRule {
  field: keyof VisualSettings
  /** Selector suffixes, appended to each feed scope. `''` targets the scope itself. */
  targets: readonly string[]
  /** CSS properties to set to the field's value. */
  properties: readonly string[]
}

/**
 * Customizer properties delivered as a rule instead of a bare custom property
 * on `:root`.
 *
 * A `--chat-*` variable only reaches the pixels if SOMETHING consumes it —
 * a rule in events.css, or a `var()` in the active theme. These properties have
 * neither, so the overlay pages once applied them as plain inline styles: the
 * weakest declaration in the cascade. Every bundled theme declares
 * `text-shadow` / `box-shadow`, and any declaration beats a normal inline
 * style, so the controls were inert on every themed overlay — the Text Shadow
 * control (Soft / Strong / **Outline**) did nothing, and the whole Platform
 * Colors section did nothing anywhere because `--platform-*-accent` had no
 * consumer at all.
 *
 * These rules live in `@layer visual-customizer`, the top computed layer on
 * overlay pages, so at normal weight they beat every theme rule (themes are
 * wrapped into `@layer marketplace-themes` at injection) and every Tailwind
 * utility. Manual CSS is injected unlayered and still outranks them — that is
 * the intended hierarchy: manual CSS > GUI settings > theme.
 *
 * They are emitted ONLY when the field is set, and that is what makes them
 * safe: no bundled theme declares or reads any of these variables, so a
 * value here can only have come from the user, and an unset control emits
 * nothing and leaves the theme's own look untouched.
 *
 * Do NOT extend this table to a variable that themes DO read
 * (`--chat-bubble-bg-color`, `--chat-font-size`, `--chat-overlay-bg-color`, …).
 * theme-css-parser back-fills those fields from the theme's own `var()`
 * fallbacks, so "set" there does not mean "the user chose it", and forcing it
 * would pin every overlay to its theme's default. customizer-coverage.test.ts
 * guards both halves of this invariant.
 */
const OVERRIDE_RULES: readonly OverrideRule[] = [
  { field: 'textShadow', targets: TEXT_NODES, properties: ['text-shadow'] },
  { field: 'bubbleShadow', targets: [CHAT_ROW], properties: ['box-shadow'] },
  // The text badge takes `color`. The icon badge is an inline SVG whose brand
  // colour sits in a `fill` presentation attribute on the shape itself — lower
  // priority than any CSS declaration, but only reachable by targeting the
  // shape, not the wrapping <svg>.
  ...ACCENT_PLATFORMS.flatMap(([field, platform]): OverrideRule[] => [
    {
      field,
      targets: [`[data-platform='${platform}'] .platform-badge`],
      properties: ['color'],
    },
    {
      field,
      targets: [`[data-platform='${platform}'] .platform-badge svg *`],
      properties: ['fill'],
    },
  ]),
]
/** Field names this module delivers as dedicated rules (see OVERRIDE_RULES). */
export const OVERRIDDEN_FIELDS: ReadonlySet<keyof VisualSettings> = new Set(
  OVERRIDE_RULES.map((rule) => rule.field)
)

/**
 * Longest bubble palette the editor offers and the emitter renders. Bounded
 * because each entry costs a rule per surface, and because a rhythm the eye can
 * follow needs a short cycle — beyond half a dozen it just reads as noise.
 */
export const MAX_BUBBLE_PALETTE = 6

/** Per-row attribute the overlay surfaces write for the palette to key on. */
export const BUBBLE_SLOT_ATTR = 'data-bubble-slot'

/** VisualSettings field → the `data-platform` value whose bubble it fills. */
const BUBBLE_TINT_PLATFORMS: ReadonlyArray<[keyof VisualSettings, string]> = [
  ['twitchBubbleBg', 'twitch'],
  ['youtubeBubbleBg', 'youtube'],
  ['kickBubbleBg', 'kick'],
  ['tiktokBubbleBg', 'tiktok'],
  ['owncastBubbleBg', 'owncast'],
  ['goodgameBubbleBg', 'goodgame'],
  ['picartoBubbleBg', 'picarto'],
  ['facebookBubbleBg', 'facebook'],
  ['instagramBubbleBg', 'instagram'],
  ['altstreamBubbleBg', 'altstream'],
  ['discordBubbleBg', 'discord'],
]

/**
 * The palette actually in effect: entries that are usable CSS colours, clamped
 * to MAX_BUBBLE_PALETTE, and only if at least two survive (one colour is the
 * plain "Bubble background" setting, not a cycle).
 *
 * Exported because the overlay surfaces need the same length to compute
 * `data-bubble-slot`; deriving it twice would drift.
 */
export function resolveBubblePalette(settings: Partial<VisualSettings>): string[] {
  const palette = (settings.bubblePalette ?? [])
    .filter((color) => typeof color === 'string' && color !== '' && hasBalancedParens(color))
    .slice(0, MAX_BUBBLE_PALETTE)
  return palette.length >= 2 ? palette : []
}

/**
 * Differently-coloured bubbles: a palette cycled down the feed, plus per-platform
 * fills that win over it.
 *
 * Emitted inside the cascade layer for the same reason as OVERRIDE_RULES, and,
 * like those, only when configured, so an unset control leaves the theme's
 * fill alone.
 *
 * Order matters and is the precedence rule: palette first, platform second. Both
 * selectors are one class plus one attribute, so specificity ties and the later
 * rule wins. That is what makes "a platform tint overrides the palette on that
 * platform's rows" true without any `:not()` gymnastics.
 */
function bubbleFillRules(settings: Partial<VisualSettings>): string[] {
  const blocks: string[] = []

  const rule = (predicate: string, color: string): string =>
    [
      FEED_SCOPES.map((scope) => `  ${scope} > div${predicate}:not(.event-message)`).join(',\n') +
        ' {',
      `    background-color: ${color};`,
      '  }',
    ].join('\n')

  // `.scroll-anchor` needs no exclusion here: the sentinel carries neither a
  // slot attribute nor a platform, so no predicate below can match it.
  resolveBubblePalette(settings).forEach((color, slot) => {
    blocks.push(rule(`[${BUBBLE_SLOT_ATTR}='${slot}']`, color))
  })

  for (const [field, platform] of BUBBLE_TINT_PLATFORMS) {
    const color = settings[field]
    if (typeof color !== 'string' || color === '' || !hasBalancedParens(color)) continue
    blocks.push(rule(`[data-platform='${platform}']`, color))
  }

  return blocks
}

/**
 * Flat bubble background (the "Bubble background" colour control). Delivered
 * as a rule so it can lose to the higher-specificity rules that must beat it
 * — palette and platform fills tie and win on order (emitted after), the
 * username-colour mode wins on specificity — instead of as an inline style,
 * which normal-weight layered rules cannot override.
 *
 * Same selector shape and specificity as the palette/platform fills
 * (CHAT_ROW: scope class + div + two `:not()`s, (0,3,1)); source order decides
 * the tie, and bubbleFillRules is emitted after this rule, so "platform tint
 * overrides the flat fill on that platform's rows" stays true.
 *
 * Normal weight, like every rule in this layer: a layered `!important` would
 * beat the user's unlayered manual CSS (Cascade 5 inverts the layer order for
 * important declarations).
 *
 * The value folds the legacy `bubbleBgOpacity` sibling into the hex alpha
 * channel (ADR-0050); non-hex values (keywords, gradients) pass through
 * verbatim.
 */
function bubbleBgRule(settings: Partial<VisualSettings>): string[] {
  const color = settings.bubbleBgColor
  if (typeof color !== 'string' || color === '' || !hasBalancedParens(color)) return []
  return [
    [
      FEED_SCOPES.map((scope) => `  ${scope} ${CHAT_ROW}`).join(',\n') + ' {',
      `    background-color: ${withLegacyOpacity(color, settings.bubbleBgOpacity)};`,
      '  }',
    ].join('\n'),
  ]
}

/**
 * Bubble colour from the username colour. The overlay surfaces write each
 * row's colour as inline custom properties (userBubbleStyle in
 * visual-inline-styles) and mark the row with `data-user-bubble`; this rule is
 * the consumer that turns them into a visible fill or border.
 *
 * Normal weight, like every rule in this layer: a layered `!important` would
 * beat the user's unlayered manual CSS (Cascade 5 inverts the layer order for
 * important declarations), which is the exact symptom this module avoids.
 *
 * Beats palette and platform fills by specificity, not order: scope class,
 * [data-user-bubble], and the two `:not()` arguments count as four
 * class-level selectors (0,4,1 counting the `div`), outranking the fills'
 * one attribute plus `:not()`, so it is emitted after them but wins
 * regardless. The `:not(.scroll-anchor)` is documentary — the sentinel never
 * carries the attribute — matching the events.css row rule's shape so the
 * two selectors stay diffable side by side.
 *
 * Each mode emits only its own half. A single shared rule with transparent
 * fallbacks for the unused half reads as inert but is not: the rule applies to
 * every [data-user-bubble] row, so in border mode an unconditional
 * `background-color: …transparent` actually beat theme and palette fills, and
 * in background mode the `border-width: …0px` pair shaved off theme bubble
 * borders. Splitting on the mode leaves the unused half to whatever the theme
 * or the palette already styles.
 */
function userBubbleRules(settings: Partial<VisualSettings>): string[] {
  const mode = settings.bubbleColorFromUser
  const selector =
    FEED_SCOPES.map(
      (scope) => `  ${scope} > div[data-user-bubble]:not(.event-message):not(.scroll-anchor)`
    ).join(',\n') + ' {'
  if (mode === 'background') {
    return [
      [
        selector,
        '    background-color: var(--row-user-bg, var(--row-user-bg-image, transparent));',
        '  }',
      ].join('\n'),
    ]
  }
  if (mode === 'border') {
    return [
      [
        selector,
        '    border-color: var(--row-user-border-color, transparent);',
        '    border-width: var(--row-user-border-width, 0px);',
        '  }',
      ].join('\n'),
    ]
  }
  return []
}

/**
 * The value to emit for a field, which is not always the value that was
 * stored. `textShadow` carries the outline's thickness inside the declaration
 * (see text-outline.ts), so the declaration is re-derived from that thickness
 * on the way out: an overlay saved while a broken sampling was live renders
 * correctly on the next deploy, with no migration and no second visit to the
 * editor. Every other field is emitted verbatim.
 */
function resolveValue(field: keyof VisualSettings, value: string): string {
  return field === 'textShadow' ? canonicalizeTextShadow(value) : value
}

/** Renders the set OVERRIDE_RULES as CSS rule blocks; empty when none apply. */
function overrideRules(settings: Partial<VisualSettings>): string[] {
  const blocks: string[] = []

  for (const { field, targets, properties } of OVERRIDE_RULES) {
    const stored = settings[field]
    if (typeof stored !== 'string' || stored === '') continue
    if (!hasBalancedParens(stored)) continue
    const value = resolveValue(field, stored)

    const selectors = FEED_SCOPES.flatMap((scope) =>
      targets.map((target) => (target === '' ? scope : `${scope} ${target}`))
    )
    blocks.push(
      [
        selectors.map((selector) => `  ${selector}`).join(',\n') + ' {',
        ...properties.map((property) => `    ${property}: ${value};`),
        '  }',
      ].join('\n')
    )
  }

  return blocks
}

/**
 * Converts a VisualSettings object to a @layer visual-customizer CSS string.
 *
 * - Empty or all-undefined input → returns ""
 * - Only set (non-undefined) properties are emitted
 * - Output is placed inside @layer visual-customizer { ... }, holding a `:root`
 *   block of custom properties plus the OVERRIDE_RULES that apply
 */
export function visualSettingsToCss(settings: Partial<VisualSettings>): string {
  const declarations: string[] = []

  for (const [field, cssVar] of PROPERTY_MAP) {
    const stored = settings[field]
    if (typeof stored !== 'string') continue
    if (!hasBalancedParens(stored)) continue
    declarations.push(`    ${cssVar}: ${resolveValue(field, stored)};`)
  }

  for (const [field, cssVar] of PRESENCE_FLAGS) {
    const value = settings[field]
    if (value === undefined || value === '') continue
    declarations.push(`    ${cssVar}: 1;`)
  }

  const blocks: string[] = []
  if (declarations.length > 0) {
    blocks.push(['  :root {', ...declarations, '  }'].join('\n'))
  }
  blocks.push(
    ...overrideRules(settings),
    ...bubbleBgRule(settings),
    ...bubbleFillRules(settings),
    ...userBubbleRules(settings)
  )
  if (blocks.length === 0) {
    return ''
  }

  return ['@layer visual-customizer {', blocks.join('\n\n'), '}'].join('\n')
}
