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

import type { ChatMessage } from './message'
import type { VisualSettings } from './visual-settings'

/**
 * Overlay and Chat Source Types
 *
 * These types match the backend API responses from the Overlay Manager.
 * Includes types for overlays, configurations, and chat sources.
 */

/** The four overlay kinds (ADR-0068), the value of `overlays.overlay_type`. */
export type OverlayType = 'chat' | 'alerts' | 'goal' | 'list'

export interface Overlay {
  id: string
  user_id: string
  name: string
  description?: string
  is_active: boolean
  is_public_for_viewers: boolean
  /** Which kind of overlay this is. Absent on overlays created before the column existed. */
  overlay_type?: OverlayType
  created_at: string
  updated_at: string
}

export interface OverlayConfig {
  id: string
  overlay_id: string
  display_settings: DisplaySettings
  filter_settings: FilterSettings
  enable_7tv: boolean
  enable_bttv: boolean
  enable_ffz: boolean
  custom_css?: string
  visual_settings?: Partial<VisualSettings>
  /** Optional 7TV emote-set ID override; lets users attach a 7TV set independent of source platforms. */
  seventv_emote_set_id?: string
  /**
   * Bundled marketplace theme id (e.g. "modern-dark-theme"). The renderer
   * resolves the theme CSS fresh from the build bundle so theme fixes
   * propagate on deploy; custom_css is only the user's raw overrides.
   */
  theme_id?: string
  /**
   * Resolved per request by overlay-manager, never persisted: true when the
   * `bubble_colors` feature gate (ADR-0008) is closed for this user, so the
   * editor locks those controls instead of offering a setting the save path
   * would drop. Ships false — the gate exists to make the feature flippable
   * from the admin UI without a deploy, not because it is an upsell today.
   * Absent on the unauthenticated public overlay-config route.
   */
  bubble_colors_locked?: boolean
  /**
   * Which kind of overlay this config belongs to (ADR-0068), carried alongside
   * the flattened config so the editor can route its settings by kind without
   * a second request. Resolved per request by overlay-manager, never persisted.
   */
  overlay_type?: OverlayType
  created_at: string
  updated_at: string
}

export interface SevenTVResolvedSet {
  emote_set_id: string
  name?: string
  emote_count?: number
}

/** One source's status as exposed by the public config endpoint. */
export interface PublicSourceStatus {
  platform: string
  channel_id: string
  channel_name?: string
  is_active: boolean
}

/**
 * Shape of `GET /api/v1/overlays/public/:id/config` — the unauthenticated subset
 * served to overlay renderers (no auth, no ownership). Mirrors
 * `ConfigHandler.HandleGetPublicConfig` in overlay-manager.
 */
export interface PublicOverlayConfig {
  /**
   * Which kind of overlay this is (ADR-0068) — the render page's only way to
   * route by kind, since it is unauthenticated and reads nothing else.
   */
  overlay_type?: OverlayType
  display_settings?: DisplaySettings
  filter_settings?: FilterSettings
  custom_css?: string
  visual_settings?: Partial<VisualSettings>
  seventv_emote_set_id?: string
  /** Bundled theme id; renderer resolves its CSS from the build bundle. */
  theme_id?: string
  sources?: PublicSourceStatus[]
}

/**
 * Per-overlay event toggles — mirrors `models.EventSettings` in overlay-manager.
 * Served by `GET /api/v1/overlays/public/:id/event-settings` (public) when the
 * gateway route is enabled; the observability view degrades gracefully without it.
 */
export interface EventSettings {
  id: string
  overlay_id: string
  created_at?: string
  updated_at?: string
  // Twitch
  enable_twitch_subs: boolean
  enable_twitch_resubs: boolean
  enable_twitch_gift_subs: boolean
  enable_twitch_bits: boolean
  enable_twitch_raids: boolean
  enable_twitch_channel_points: boolean
  enable_twitch_follows: boolean
  enable_twitch_watch_streaks: boolean
  // What the streamer calls their channel points; '' means "points"
  twitch_channel_points_name: string
  // YouTube
  enable_youtube_super_chat: boolean
  enable_youtube_super_sticker: boolean
  enable_youtube_members: boolean
  enable_youtube_member_milestones: boolean
  enable_youtube_member_gifts: boolean
  enable_youtube_subscribers: boolean
  // Kick
  enable_kick_subs: boolean
  enable_kick_gifts: boolean
  enable_kick_hosts: boolean
  enable_kick_follows: boolean
  // TikTok
  enable_tiktok_likes: boolean
  enable_tiktok_gifts: boolean
  enable_tiktok_follows: boolean
  enable_tiktok_shares: boolean
  enable_tiktok_treasure_chests: boolean
  enable_tiktok_subscriptions: boolean
  enable_tiktok_super_fans: boolean
  enable_tiktok_questions: boolean
  // System
  enable_token_warnings: boolean
  // Aggregation
  tiktok_like_aggregation_window_seconds: number
  event_display_duration_multiplier: number
}

export interface DisplaySettings {
  font_family?: string
  font_size?: number
  message_duration?: number
  max_messages?: number
  show_badges?: boolean
  show_avatars?: boolean
  animation?: 'slide' | 'fade' | 'none'
  disable_message_fade?: boolean
  invert_message_order?: boolean
  /**
   * Which edge of the OBS canvas the feed rests on, i.e. where blank space
   * accumulates and therefore which way a short feed grows. Orthogonal to
   * `invert_message_order`, which only decides which END OF THE LIST holds the
   * newest message. Absent must resolve to 'top' — see `lib/utils/feedAnchor`.
   */
  feed_anchor?: 'top' | 'bottom'
  show_platform_badge?: boolean
  platform_badge_position?: 'before' | 'after'
  platform_badge_style?: 'text' | 'icon'
  show_pronouns?: boolean
  pronoun_position?: 'before' | 'after'
  pronoun_color?: string
  notification_sound_enabled?: boolean
  notification_sound_preset?: string
  notification_sound_url?: string
  notification_sound_volume?: number
  notification_sound_cooldown?: number
  /**
   * Pending Twitch AutoMod holds render inline in the chat feed (monitor Chat
   * panel, and the OBS overlay of a signed-in owner). Absent = false: holds
   * then appear only in the monitor's activity log. Owner-only by transport —
   * the gateway sends mod_action frames to verified-owner sockets only — so
   * viewers and anonymous OBS sources never see them regardless of this
   * toggle.
   */
  show_automod_holds?: boolean

  // --- Phase 13: Text-to-speech (D-24) ---

  // Core
  tts_enabled?: boolean
  tts_provider?: 'browser' | 'elevenlabs'
  tts_volume?: number

  // Web Speech API options
  tts_voice_uri?: string
  tts_rate?: number
  tts_pitch?: number

  // Message selection / throttling
  tts_filter_mode?: 'all' | 'sample' | 'priority_only'
  tts_sample_rate?: number
  tts_max_queue?: number
  tts_messages_per_minute?: number
  tts_user_cooldown_seconds?: number
  tts_staleness_seconds?: number

  // Priority overrides
  tts_priority_events?: boolean
  tts_priority_bits_min?: number

  // Content formatting
  tts_read_username?: boolean
  tts_read_platform?: boolean
  tts_max_message_chars?: number
  tts_skip_emote_only?: boolean
  tts_skip_links?: boolean
  tts_enabled_platforms?: string[]
}

export interface FilterSettings {
  banned_words?: string[]
  /**
   * What a banned_words match does to the message. 'hide' drops the whole
   * message client-side, which is what every overlay did before this setting
   * existed and what an absent or unrecognised value still means. 'mask' makes
   * the message-processor star the matched text out before publishing, so the
   * message arrives censored and is rendered rather than dropped.
   */
  keyword_action?: 'hide' | 'mask'
  banned_users?: string[]
  min_message_length?: number
  hide_commands?: boolean
  /**
   * Drop the plain-text messages posted by YouTube's free "Say hi!" button on
   * vertical live streams, whose body is literally "said hi".
   */
  hide_youtube_say_hi?: boolean
  /**
   * Extra literals treated as a YouTube "Say hi!" message, for locales where
   * the button posts something other than the built-in English phrase.
   */
  say_hi_extra_phrases?: string[]
}

export interface ChatSource {
  id: string
  overlay_id: string
  platform:
    | 'twitch'
    | 'youtube'
    | 'kick'
    | 'tiktok'
    | 'owncast'
    | 'goodgame'
    | 'picarto'
    | 'facebook'
    | 'instagram'
    | 'altstream'
    | 'shared_overlay'
    | 'discord'
  channel_id: string
  channel_name?: string
  config?: Record<string, unknown>
  created_at: string
  updated_at: string
  is_active: boolean
  share_status?: 'accepted' | 'revoked' | 'expired' // Only present for shared_overlay sources
  /** Twitch only: true when the channel owner granted user:read:chat, so chat is read via
   *  EventSub instead of IRC. Computed server-side on the overlay source list. */
  chat_via_eventsub?: boolean
  /** Twitch only: true when the requesting user owns this channel and can re-consent to
   *  enable EventSub chat (Twitch-login or linked credentials). Computed server-side per
   *  requester; drives the IRC→EventSub migration nudge. */
  is_own_channel?: boolean
  /** 'paused' when this channel's stream discovery has parked itself and needs the
   *  streamer to hit Rediscover — today only YouTube produces it, after an hour of
   *  finding nothing live. Computed server-side on the overlay source list, from the
   *  last-known platform status snapshot. Undefined means the state is NOT KNOWN (no
   *  snapshot, expired, or Redis unreadable), which must render as nothing at all —
   *  never as a healthy state. */
  discovery_status?: 'paused'
}

export type StreamSelectionStrategy =
  'first_found' | 'most_viewers' | 'fewest_viewers' | 'title_match' | 'title_match_all' | 'all'

/** "" merges a broadcast titled as vertical, "on" any second broadcast, "off" none. */
export type VerticalCompanionMode = '' | 'on' | 'off'

export interface YouTubeSourceConfig {
  stream_select?: StreamSelectionStrategy
  stream_match?: string
  /** Pinned video id for a stream the channel page does not list (e.g. unlisted). */
  stream_id?: string
  /** Premium opt-in: read this owned channel through the YouTube Data API. */
  official_api?: boolean
  /** Free: merge the channel's simultaneous vertical broadcast. Absent means "". */
  vertical_companion?: VerticalCompanionMode
  [key: string]: unknown
}

export interface DiscordSourceConfig {
  guild_id: string
  inbound_channel_id: string
  relay_enabled: boolean
  relay_channel_id: string | null
  [key: string]: unknown
}

export interface CreateOverlayRequest {
  name: string
  description?: string
  /** Which kind to create (ADR-0068). Absent means chat. */
  overlay_type?: OverlayType
}

export interface UpdateOverlayRequest {
  name?: string
  description?: string
  is_active?: boolean
  is_public_for_viewers?: boolean
}

export interface AddSourceRequest {
  platform:
    | 'twitch'
    | 'youtube'
    | 'kick'
    | 'tiktok'
    | 'owncast'
    | 'goodgame'
    | 'picarto'
    | 'facebook'
    | 'instagram'
    | 'altstream'
    | 'shared_overlay'
    | 'discord'
  channel_id: string
  channel_name?: string
  config?: Record<string, unknown>
}

export interface MockMessagePayload {
  platform?: ChatMessage['platform']
  channel_id?: string
  channel_name?: string
  text: string
  username?: string
  display_name?: string
  avatar_url?: string
  color?: string
  badges?: Array<{
    name: string
    version: string
    icon_url: string
  }>
  event?: import('./message').EventInfo
  metadata?: Record<string, unknown>
}

export interface CreditRollConfig {
  id: string
  overlay_id: string
  enabled: boolean
  include_subs: boolean
  include_resubs: boolean
  include_gift_subs: boolean
  include_bits: boolean
  include_raids: boolean
  include_channel_points: boolean
  include_super_chats: boolean
  include_memberships: boolean
  include_follows: boolean
  include_treasure_chests: boolean
  include_shares: boolean
  include_likes: boolean
  leaderboard_top_n: number
  leaderboard_sort_by: 'value' | 'count'
  scroll_speed: number
  /** How long the roll holds its end before it starts over (migration 124). */
  restart_delay_seconds?: number
  background_opacity: number
  theme: 'classic' | 'cinematic' | 'modern'
  clips_enabled: boolean
  clips_max_count: number
  clips_fallback_days: number
  clips_muted: boolean
  custom_css?: string
  /** Streamer-written copy per viewerOverlay.credits message (migration 112). */
  texts?: Record<string, string>
  /** Text size per roll element, in percent of its default. */
  font_scales?: Record<string, number>
  created_at: string
  updated_at: string
}

export interface LeaderboardEntry {
  rank: number
  user_id: string
  display_name: string
  avatar_url: string
  platform: string
  total_value?: number
  metadata?: Record<string, any>
}

export interface Leaderboards {
  subs?: LeaderboardEntry[]
  bits?: LeaderboardEntry[]
  raids?: LeaderboardEntry[]
  super_chats?: LeaderboardEntry[]
  follows?: LeaderboardEntry[]
  gifts?: LeaderboardEntry[]
  points?: LeaderboardEntry[]
  memberships?: LeaderboardEntry[]
  treasure_chests?: LeaderboardEntry[]
  shares?: LeaderboardEntry[]
  likes?: LeaderboardEntry[]
}

export interface Clip {
  id: string
  url: string
  embed_url: string
  title: string
  view_count: number
  created_at: string
  thumbnail_url: string
  duration: number
}

export interface CreditRollResponse {
  overlay_id: string
  session_id: string
  session_started_at: string
  session_duration_seconds: number
  leaderboards: Leaderboards
  clips: Clip[]
  clips_is_fallback: boolean
}
