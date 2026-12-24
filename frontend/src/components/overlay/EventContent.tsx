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

import { MessageAttachments } from '@/components/overlay/MessageAttachments'
import { type TFunction, formatNumber, useTranslations } from '@/lib/i18n'
import { renderMessageContent } from '@/lib/renderMessage'
import type { ChatMessage } from '@/lib/types/message'

/**
 * Headline for a token_expiration_warning notice.
 *
 * Two independent variables (expired vs refresh-failed, named vs unnamed
 * account) give four whole sentences rather than a stem with " for <name>"
 * appended — see docs/frontend/I18N.md on not concatenating fragments.
 */
function tokenWarningTitle(t: TFunction, metadata: Record<string, unknown> | undefined): string {
  const expired = metadata?.failure_reason === 'expired'
  const username = metadata?.username ? String(metadata.username) : ''
  if (username) {
    return expired
      ? t('viewerOverlay.eventNotice.tokenExpiredFor', { username })
      : t('viewerOverlay.eventNotice.tokenRefreshFailedFor', { username })
  }
  return expired
    ? t('viewerOverlay.eventNotice.tokenExpired')
    : t('viewerOverlay.eventNotice.tokenRefreshFailed')
}

/**
 * Inner content for an event / system-notice row: icon + title + user + optional
 * value + user-text + system-notice body + numeric metadata.
 *
 * Shared by BOTH overlay surfaces — the live OBS overlay (`/overlay/[id]`) and the
 * dashboard editor preview pane (`/overlays/[id]/preview/embed`, mounted as an
 * iframe by `SplitView`) — so the two can never drift. They previously did: the
 * system-notice cases (`listener_deprecation_notice`, `source_permission_error`,
 * `token_expiration_warning`) were added to the live overlay but not the preview,
 * so every system notice rendered as the generic "✨ EVENT!" fallback in the
 * (narrow) preview pane.
 *
 * The `.event-type-{type}` / `.event-tier-{tier}` wrapper classes and the
 * platform/username row header live in each call site's row wrapper, not here.
 */
export function EventContent({ message }: { message: ChatMessage }) {
  const t = useTranslations()
  const event = message.event!

  // Event icon based on type
  const getEventIcon = () => {
    switch (event.type) {
      case 'subscription':
      case 'resubscription':
      case 'gift_subscription':
      case 'kick_subscription':
      case 'kick_gift_subscription':
      case 'new_sponsor':
        return '⭐'
      case 'kick_host':
        return '🚀'
      case 'kick_kicks':
        return '🎁'
      case 'kick_follow':
      case 'tiktok_follow':
        return '❤️'
      case 'bits':
        return '💎'
      case 'raid':
        return '🚀'
      case 'watch_streak':
        return '🔥'
      case 'announcement':
        return '📣'
      case 'bits_badge_tier':
        return '🏅'
      case 'power_up':
        return '⚡'
      case 'unraid':
        return '🛑'
      case 'modiversary':
        return '🛡️'
      case 'charity_donation':
        return '💝'
      case 'gift_paid_upgrade':
      case 'prime_paid_upgrade':
      case 'pay_it_forward':
        return '⭐'
      case 'channel_points':
        return '🎁'
      case 'super_chat':
        return '💰'
      case 'super_sticker':
        return '🎨'
      case 'gift':
        return '🎁'
      case 'follow':
        return '❤️'
      case 'like_aggregate':
        return '👍'
      case 'share':
        return '🔗'
      case 'treasure_chest':
        return '🪙'
      case 'tiktok_subscription':
        return '⭐'
      case 'super_fan_join':
        return '🌟'
      case 'super_fan_box':
        return '🪙'
      case 'question':
        return '❓'
      case 'member_milestone':
        return '🎂'
      case 'membership_gift':
        return '🎁'
      case 'subscriber':
        return '🔔'
      case 'token_expiration_warning':
        return '⚠️'
      case 'source_permission_error':
        return '🔒'
      case 'listener_deprecation_notice':
        return '🔄'
      default:
        return '✨'
    }
  }

  // Event title based on type
  const getEventTitle = () => {
    switch (event.type) {
      case 'subscription':
        return 'New Subscriber!'
      case 'resubscription':
        return 'Resubscribed!'
      case 'gift_subscription':
        return 'Gift Subscription!'
      case 'mystery_gift':
        return 'Mystery Gift Bomb!'
      case 'bits':
        return 'Bits Cheered!'
      case 'raid':
        return 'Raid Incoming!'
      case 'watch_streak':
        return 'Watch Streak!'
      case 'announcement':
        return 'Announcement'
      case 'bits_badge_tier':
        // Deliberately not "Bits Cheered!" — a lifetime badge threshold was crossed, no bits
        // were cheered in this moment.
        return 'Bits Badge Unlocked!'
      case 'power_up':
        return 'Power-up Used!'
      case 'unraid':
        return 'Raid Cancelled'
      case 'modiversary':
        return 'Mod Anniversary!'
      case 'charity_donation':
        return 'Charity Donation!'
      case 'gift_paid_upgrade':
        return 'Continued Their Gift Sub!'
      case 'prime_paid_upgrade':
        return 'Upgraded From Prime!'
      case 'pay_it_forward':
        return 'Paid It Forward!'
      case 'channel_points':
        return 'Channel Points Redeemed!'
      case 'super_chat':
        return 'Super Chat!'
      case 'super_sticker':
        return 'Super Sticker!'
      case 'new_sponsor':
        return 'New Member!'
      case 'member_milestone':
        return 'Member Milestone!'
      case 'membership_gift':
        return 'Membership Gift!'
      case 'subscriber':
        return 'New Subscriber!'
      case 'gift':
        return 'Gift Received!'
      case 'follow':
        return 'New Follower!'
      case 'like_aggregate':
        return 'Likes!'
      case 'share':
        return 'Stream Shared!'
      case 'treasure_chest':
        return 'Coin Chest!'
      case 'tiktok_subscription':
      case 'kick_subscription':
        return 'New Subscriber!'
      case 'kick_gift_subscription':
        return 'Gift Subscription!'
      case 'kick_host':
        return 'Host Incoming!'
      case 'kick_kicks':
        return 'KICKs Gifted!'
      case 'kick_follow':
      case 'tiktok_follow':
        return 'New Follower!'
      case 'super_fan_join':
        return 'New Super Fan!'
      case 'super_fan_box':
        return 'Super Fan Chest!'
      case 'question':
        return 'Question!'
      case 'token_expiration_warning': {
        const platform = (event.metadata?.platform as string) || 'Platform'
        return `${platform.charAt(0).toUpperCase() + platform.slice(1)} Authentication Error`
      }
      case 'source_permission_error':
        return 'Bot Missing Channel Permission'
      case 'listener_deprecation_notice':
        return 'Twitch Connection Update'
      default:
        return 'Event!'
    }
  }

  /*
   * Size, colour and indentation deliberately live in `events.css` (the
   * `--event-*` tokens) rather than in Tailwind utilities here: utilities are
   * unlayered, so a theme could only fight them with `!important`, and every
   * hardcoded `text-white` / `text-slate-200` / `ml-14` was one more thing a
   * theme had to override before an event stopped clashing with it. Only
   * layout (flex, gaps, block spacing) stays in classes.
   *
   * There is deliberately no name line here. Both overlay surfaces wrap this in
   * the SAME row header a chat message gets (avatar, platform badge, user
   * badges, username), so an event used to print the chatter's name twice — and
   * the copy here was the worse one: it could not render a premium gradient
   * name and every theme had to style a second username element to match the
   * first. The header's `.chat-username` is the one name.
   */
  return (
    <div className="event-content">
      <div className="mb-1 flex items-center gap-3">
        <span className="event-icon">{getEventIcon()}</span>
        <div className="flex-1">
          <div className="event-title">{getEventTitle()}</div>
        </div>
        {event.value && <div className="event-value">{event.value.display_text}</div>}
      </div>
      {message.message.text && (
        <div className="event-message-text">
          {/* Rendered through the shared chat renderer, not as a bare string: several events
              carry the chatter's own message (a watch streak IS their chat message, plus resub
              messages, announcements, Super Chats), and the pipeline enriches those with emotes.
              Printing message.text directly showed emote codes as literal text — "Kappa" instead
              of the image — which undercut the notice work in ADR-0046. */}
          {renderMessageContent(message)}
        </div>
      )}
      {/* Twitch chat GIFs and Discord uploads attached to an event's message (ADR-0037). The
          overlay's chat rows render these separately; without this an event-borne GIF was dropped
          entirely. Renders nothing when there are no attachments. */}
      <div className="event-message-attachments">
        <MessageAttachments message={message} />
      </div>
      {event.type === 'token_expiration_warning' && (
        <div className="event-warning-message mt-2 space-y-1 text-sm text-orange-200">
          <div className="font-semibold">{tokenWarningTitle(t, event.metadata)}</div>
          <div className="text-xs text-orange-300">
            {t('viewerOverlay.eventNotice.tokenRemedy')}
          </div>
        </div>
      )}
      {event.type === 'source_permission_error' && (
        <div className="event-warning-message mt-2 space-y-1 text-sm text-red-200">
          <div className="font-semibold">
            {t('viewerOverlay.eventNotice.channelInaccessible', {
              channel: String(event.metadata?.channel_id || ''),
            })}
          </div>
          <div className="text-xs text-red-300">{t('viewerOverlay.eventNotice.channelRemedy')}</div>
        </div>
      )}
      {event.type === 'listener_deprecation_notice' && (
        <div className="event-warning-message mt-2 space-y-1 text-sm text-amber-200">
          <div className="font-semibold">
            {String(
              event.metadata?.description || t('viewerOverlay.eventNotice.listenerDeprecated')
            )}
          </div>
          <div className="text-xs text-amber-300">
            {t('viewerOverlay.eventNotice.listenerRemedy')}
          </div>
        </div>
      )}
      {event.metadata &&
        Object.keys(event.metadata).length > 0 &&
        (() => {
          const m = event.metadata as Record<string, unknown>
          const num = (v: unknown): number =>
            typeof v === 'number' ? v : typeof v === 'string' ? Number(v) : NaN
          const parts: string[] = []
          const viewers = num(m.viewer_count)
          if (viewers > 0) parts.push(`${formatNumber(viewers)} viewers`)
          if (num(m.months) > 0) parts.push(`${num(m.months)} months`)
          if (num(m.streak) > 0) parts.push(`${num(m.streak)} month streak`)
          if (num(m.gift_count) > 0) parts.push(`${num(m.gift_count)} gifts`)
          if (num(m.bits) > 0) parts.push(`${num(m.bits)} bits`)
          // Watch streaks pay out channel points; the streak count itself is already in the value
          // pill, so only the reward is added here.
          if (num(m.channel_points_awarded) > 0)
            parts.push(`+${formatNumber(num(m.channel_points_awarded))} points`)
          if (num(m.like_count) > 0) parts.push(`${num(m.like_count)} likes`)
          if (num(m.diamonds) > 0) parts.push(`${num(m.diamonds)} diamonds`)
          return parts.length > 0 ? (
            <div className="event-metadata mt-1">{parts.join(' • ')}</div>
          ) : null
        })()}
    </div>
  )
}
