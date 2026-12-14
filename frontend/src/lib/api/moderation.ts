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
 * Moderation API client (Phase 1).
 *
 * Mirrors the shape of `lib/api/discord.ts`: thin wrappers over the shared
 * `apiClient` (which attaches `Authorization: Bearer <jwt>`). Every mutating
 * call sends a fresh `Idempotency-Key` (a UUID) so a double-click dedupes
 * server-side and only performs the action once.
 */

import { ApiError, apiClient } from './client'
import type {
  ConsentAction,
  CreateInviteRequest,
  DelegatablePlatform,
  DelegationErrorCode,
  DelegationList,
  InviteAccepted,
  InviteCreated,
  InvitePreview,
  ModerationAction,
  ModerationCapabilities,
  ModerationPlatform,
  ModeratorGrant,
  ModeratorList,
  UpdateGrantRequest,
} from '@/lib/types/moderation'
import type { ViewItem } from '@/lib/utils/overlayViewModel'

/**
 * Whether a failed moderation action needs the streamer to re-authorize the platform.
 *
 * The moderation-service returns 403 with `requires_reauth: true` whenever the stored
 * broadcaster token can no longer perform the action — the scope was never granted, the
 * grant lapsed, or Helix rejected the token (401) even after a refresh. In every one of
 * those cases the only fix is a fresh opt-in re-consent (force_verify superset), so the
 * monitor view must surface the re-consent CTA rather than a dead-end "action failed".
 *
 * Keyed off the body flag, NOT the status code: a 403 without the flag (or the 422
 * "you are not the broadcaster" case) is a genuine authorization failure that re-consent
 * would not resolve, so it must not trigger a re-auth prompt.
 */
export function isModerationReauthError(err: unknown): boolean {
  return err instanceof ApiError && err.data?.requires_reauth === true
}

/**
 * The machine-readable `code` on a failed moderation ACTION (ADR-0048), or undefined.
 *
 * Distinct from `delegationErrorCode`, which covers the grant-lifecycle endpoints. These describe
 * why a write could not happen, and they differ in who can fix it:
 *
 * - `connect_required` — the actor holds no credential for this platform. For a moderator that is
 *   the deferred-consent state, and the fix is theirs.
 * - `owner_channel_unverified` — the streamer's own account is not connected, so there is nothing
 *   on this channel to delegate. Only the streamer can clear it; the moderator gets no CTA.
 * - `delegation_unsupported` — this platform's delegated path is not built yet.
 * - `not_moderator_on_platform` — the PLATFORM refused: All-Chat allowed the action and Twitch
 *   said this person does not moderate that channel. Re-consent cannot fix it, so this must never
 *   be rendered as a re-authorize prompt; the streamer has to add them in the platform's own tools.
 * - `target_not_actionable` — the platform refused this TARGET for everyone, not this caller
 *   (YouTube protects the chat owner and other moderators). Nobody can clear it, so the copy names
 *   the cause and offers nothing.
 *
 * The last five are Discord's. They exist as separate codes because Discord has no per-user
 * moderation API: the shared bot performs every write, so no platform message comes back to
 * explain a refusal and this code IS the explanation. Only `discord_link_required` is the
 * moderator's own to clear.
 *
 * - `discord_link_required` — the moderator has not linked a Discord account, so their server
 *   permissions cannot be read. Theirs to fix, and NOT the same as `connect_required`: the link
 *   stores no token and runs through a different flow.
 * - `mod_not_in_guild` — they are not a member of the server. The streamer invites them.
 * - `mod_lacks_permission` — their Discord roles do not carry the permission, and All-Chat will
 *   not let them do through the bot what Discord would refuse them directly.
 * - `mod_below_target` — Discord's role hierarchy refused it. Nothing about All-Chat is wrong here;
 *   Discord's own client would refuse it too.
 * - `bot_missing_permission` — the bot was never invited with the permission, so nobody can borrow
 *   it. Cleared by re-inviting the bot, never by an OAuth re-consent.
 * - `automod_not_pending` — Twitch no longer knows the hold as pending (another moderator
 *   resolved it, or it expired). Nothing to fix; the row it belongs to is already closed.
 */
export type ModerationActionErrorCode =
  | 'connect_required'
  | 'owner_channel_unverified'
  | 'delegation_unsupported'
  | 'not_moderator_on_platform'
  | 'target_not_actionable'
  | 'discord_link_required'
  | 'mod_not_in_guild'
  | 'mod_lacks_permission'
  | 'mod_below_target'
  | 'bot_missing_permission'
  | 'automod_not_pending'

export function moderationActionCode(err: unknown): ModerationActionErrorCode | undefined {
  if (!(err instanceof ApiError)) return undefined
  const code = err.data?.code
  return typeof code === 'string' ? (code as ModerationActionErrorCode) : undefined
}

/** Standard success envelope for every moderation POST. */
export interface ModerationResult {
  status: 'ok'
  dry_run?: boolean
}

export interface DeleteMessageRequest {
  platform: ModerationPlatform
  channel_id: string
  native_message_id: string
  target_uuid: string
}

export interface TimeoutUserRequest {
  platform: ModerationPlatform
  channel_id: string
  target_user_id: string
  target_username: string
  duration_seconds: number
  reason?: string
}

export interface BanUserRequest {
  platform: ModerationPlatform
  channel_id: string
  target_user_id: string
  target_username: string
  reason?: string
}

export interface UnbanUserRequest {
  platform: ModerationPlatform
  channel_id: string
  target_user_id: string
}

/** Body for resolving a held Twitch AutoMod message. Owner-only by contract. */
export interface ResolveAutoModRequest {
  platform: 'twitch'
  channel_id: string
  held_message_id: string
  decision: 'approve' | 'deny'
}

/** A fresh idempotency header for one mutating request. */
function idempotencyHeader(): Record<string, string> {
  return { 'Idempotency-Key': crypto.randomUUID() }
}

/** Best available display name for a chat user. */
function targetName(item: ViewItem): string {
  return item.user?.display_name || item.user?.username || ''
}

// Request builders derive a body straight off a rendered ChatMessage. Kept pure so the
// monitor page and its tests construct identical payloads.

export function buildDeleteRequest(item: ViewItem): DeleteMessageRequest {
  // The platform delete API needs the platform-native message id, not our internal
  // UUID (Twitch Helix wants the IRC/EventSub `Tags["id"]`). The Twitch normalizer
  // preserves it at metadata.twitch_message_id on every live message; target_msg_id
  // only appears on deletion-echo events.
  //
  // The `item.id` fallback is load-bearing rather than a last resort on two platforms:
  // Discord and Kick carry the platform's own id AS the message id (the snowflake and
  // the Kick message UUID respectively), so it is already the native id there. That is
  // what makes Kick's delete — DELETE /public/v1/chat/{message_id} — work off this
  // builder unchanged.
  const nativeId =
    (item.metadata?.twitch_message_id as string | undefined) ??
    (item.metadata?.target_msg_id as string | undefined) ??
    item.id
  return {
    platform: item.platform,
    channel_id: item.channel_id,
    native_message_id: nativeId,
    target_uuid: item.id,
  }
}

export function buildTimeoutRequest(item: ViewItem, durationSeconds: number): TimeoutUserRequest {
  return {
    platform: item.platform,
    channel_id: item.channel_id,
    target_user_id: item.user?.id ?? '',
    target_username: targetName(item),
    duration_seconds: durationSeconds,
  }
}

export function buildBanRequest(item: ViewItem): BanUserRequest {
  return {
    platform: item.platform,
    channel_id: item.channel_id,
    target_user_id: item.user?.id ?? '',
    target_username: targetName(item),
  }
}

export function buildUnbanRequest(item: ViewItem): UnbanUserRequest {
  return {
    platform: item.platform,
    channel_id: item.channel_id,
    target_user_id: item.user?.id ?? '',
  }
}

/**
 * Derive the automod-resolve body off a pending AutoMod hold. `channelId` is
 * the Twitch broadcaster login the hold's mod_action frame carried, the same
 * identifier the other Twitch actions send.
 */
export function buildResolveAutoModRequest(
  channelId: string,
  heldMessageId: string,
  decision: 'approve' | 'deny'
): ResolveAutoModRequest {
  return { platform: 'twitch', channel_id: channelId, held_message_id: heldMessageId, decision }
}

/**
 * The machine-readable `code` on a delegation error body (ADR-0048), or undefined.
 *
 * Always branch on this rather than on the human-readable `error` string: the copy
 * differs by role and is free to change. Undefined covers both a non-delegation
 * failure and the deliberately code-less owner-only 403, which is identical for an
 * unauthorized caller, a delegated moderator, and an overlay that does not exist —
 * so it must never be read as evidence of a role.
 */
export function delegationErrorCode(err: unknown): DelegationErrorCode | undefined {
  if (!(err instanceof ApiError)) return undefined
  const code = err.data?.code
  return typeof code === 'string' ? (code as DelegationErrorCode) : undefined
}

/**
 * The account a pre-bound invite belongs to, when acceptance was refused because the
 * signed-in user is someone else. Turns a dead end into an instruction.
 */
export function boundInviteAccount(err: unknown): { account: string; platform: string } | null {
  if (delegationErrorCode(err) !== 'invite_bound_to_other_account') return null
  const data = (err as ApiError).data
  return {
    account: typeof data?.expected_account === 'string' ? data.expected_account : '',
    platform: typeof data?.expected_platform === 'string' ? data.expected_platform : '',
  }
}

/** Response of the moderation re-consent endpoint. */
interface ConsentUrlResponse {
  auth_url: string
}

/**
 * Current stream info for one source, as GET/PATCH channel-info return it.
 * `category_id`/`category_name` are empty on YouTube (no game category there);
 * `description` is YouTube-only (the live broadcast's snippet description).
 */
export interface ChannelInfo {
  platform: ModerationPlatform
  channel_id: string
  title: string
  category_id?: string
  category_name?: string
  language?: string
  description?: string
  /** Dispatch outcome; informational (1 = performed, 0 = dry-run fallback). */
  outcome?: number
}

/** Body for PATCH channel-info. Every field optional; empty body is a 422. */
export interface ChannelInfoUpdateRequest {
  title?: string
  category_id?: string
  language?: string
  description?: string
}

/** One category-search hit (Twitch and Kick only; YouTube has no categories). */
export interface ChannelInfoCategory {
  id: string
  name: string
  box_art_url?: string
}

export interface ChannelInfoCategoryList {
  platform: ModerationPlatform
  query: string
  categories: ChannelInfoCategory[]
}

export const moderationApi = {
  getCapabilities(overlayId: string): Promise<ModerationCapabilities> {
    return apiClient.get<ModerationCapabilities>(
      `/api/v1/moderation/overlays/${overlayId}/capabilities`
    )
  },

  /**
   * Fetch the Twitch OAuth re-consent URL to enable moderation, requesting only the
   * scopes for the given actions (least privilege, ADR-0017). The endpoint is on the
   * auth-service (which applies its own JWT); the caller redirects the browser to the
   * returned auth_url. Twitch-only in Phase 1.
   */
  async getTwitchConsentUrl(overlayId: string, actions: ConsentAction[]): Promise<string> {
    const res = await apiClient.get<ConsentUrlResponse>(
      `/api/v1/auth/twitch/moderation/${overlayId}?actions=${actions.join(',')}`
    )
    return res.auth_url
  },

  /**
   * Fetch the Twitch OAuth re-consent URL for the opt-in moderation log: the channel's
   * `channel.moderate` actions plus AutoMod holds, rendered in the monitor's activity feed.
   *
   * Deliberately NOT part of `getTwitchConsentUrl`'s action list: `modlog` is a read of the
   * channel's own moderation history, not an action a moderator can be delegated, and the
   * scopes behind it (nine, including `moderator:manage:automod` — Twitch offers no
   * read-only way to subscribe to AutoMod holds) are far wider than any single action needs.
   */
  async getTwitchModLogConsentUrl(overlayId: string): Promise<string> {
    const res = await apiClient.get<ConsentUrlResponse>(
      `/api/v1/auth/twitch/moderation/${overlayId}?actions=modlog`
    )
    return res.auth_url
  },

  /**
   * Fetch the Twitch OAuth re-consent URL for the ad-break opt-in: the
   * `channel:read:ads` scope that lets the monitor receive `channel.ad_break.begin`
   * events and raise a notice in the activity feed when a break starts.
   *
   * Like `modlog`, `ads` is not a delegatable moderation action — it reads the
   * broadcaster's own channel — so it rides the owner's overlay-scoped consent endpoint
   * with its own action name rather than joining the ModerationAction union.
   */
  async getTwitchAdBreaksConsentUrl(overlayId: string): Promise<string> {
    const res = await apiClient.get<ConsentUrlResponse>(
      `/api/v1/auth/twitch/moderation/${overlayId}?actions=ads`
    )
    return res.auth_url
  },

  /**
   * Fetch the Kick OAuth re-consent URL to enable moderation. Kick splits moderation
   * across two scopes — `moderation:ban` for timeout/ban/unban and
   * `moderation:chat_message:manage` for single-message delete — and auth-service asks
   * for exactly the scopes the requested actions need (ADR-0017, least privilege).
   */
  async getKickConsentUrl(overlayId: string, actions: ConsentAction[]): Promise<string> {
    const res = await apiClient.get<ConsentUrlResponse>(
      `/api/v1/auth/kick/moderation/${overlayId}?actions=${actions.join(',')}`
    )
    return res.auth_url
  },

  /**
   * Fetch the YouTube OAuth re-consent URL to enable moderation. One scope (force-ssl) covers
   * both supported actions — timeout and ban are the same liveChatBans call with a different ban
   * type — and it is re-added only via this opt-in flow (ADR-0017 amends ADR-0012). Delete and
   * unban are unavailable on YouTube for want of a usable id, not a scope.
   */
  async getYouTubeConsentUrl(overlayId: string, actions: ConsentAction[]): Promise<string> {
    const res = await apiClient.get<ConsentUrlResponse>(
      `/api/v1/auth/youtube/moderation/${overlayId}?actions=${actions.join(',')}`
    )
    return res.auth_url
  },

  deleteMessage(overlayId: string, body: DeleteMessageRequest): Promise<ModerationResult> {
    return apiClient.post<ModerationResult>(
      `/api/v1/moderation/overlays/${overlayId}/delete`,
      body,
      idempotencyHeader()
    )
  },

  timeoutUser(overlayId: string, body: TimeoutUserRequest): Promise<ModerationResult> {
    return apiClient.post<ModerationResult>(
      `/api/v1/moderation/overlays/${overlayId}/timeout`,
      body,
      idempotencyHeader()
    )
  },

  banUser(overlayId: string, body: BanUserRequest): Promise<ModerationResult> {
    return apiClient.post<ModerationResult>(
      `/api/v1/moderation/overlays/${overlayId}/ban`,
      body,
      idempotencyHeader()
    )
  },

  unbanUser(overlayId: string, body: UnbanUserRequest): Promise<ModerationResult> {
    return apiClient.post<ModerationResult>(
      `/api/v1/moderation/overlays/${overlayId}/unban`,
      body,
      idempotencyHeader()
    )
  },

  /**
   * Approve or deny a held Twitch AutoMod message. Owner-only: AutoMod scopes
   * ride the broadcaster credential and are never delegated. A 409 with code
   * `automod_not_pending` means Twitch no longer holds the message pending
   * (resolved elsewhere or expired).
   */
  resolveAutoMod(overlayId: string, body: ResolveAutoModRequest): Promise<ModerationResult> {
    return apiClient.post<ModerationResult>(
      `/api/v1/moderation/overlays/${overlayId}/automod`,
      body,
      idempotencyHeader()
    )
  },

  /**
   * Force the youtube-listener to re-discover the overlay's live stream. Recovers the
   * "platform shows connected but no chat" case where YouTube keeps reporting an
   * ended/crashed stream as live. Owner-only (any owner — not a premium gate); the
   * channel(s) are resolved server-side, so no body is needed. A 429 means the
   * per-channel cooldown is still active.
   */
  forceYouTubeRediscover(overlayId: string): Promise<ModerationResult> {
    return apiClient.post<ModerationResult>(
      `/api/v1/moderation/overlays/${overlayId}/youtube/rediscover`,
      {},
      idempotencyHeader()
    )
  },

  // --- Stream info editing (ADR-0095) ---------------------------------------
  // Owner-credential by construction: no platform offers a delegated channel-edit
  // scope, so every call here acts with the streamer's stored token while the
  // caller (owner or a channel_info-granted moderator) is the audited actor.

  /**
   * The current stream title, category and platform extras for one source.
   * `outcome` mirrors the dispatch outcome; informational only.
   */
  getChannelInfo(overlayId: string, platform: string, channelId: string): Promise<ChannelInfo> {
    const q = new URLSearchParams({ platform, channel_id: channelId })
    return apiClient.get<ChannelInfo>(`/api/v1/moderation/overlays/${overlayId}/channel-info?${q}`)
  },

  /**
   * Change the stream title and/or category. Fields the platform cannot set are
   * rejected server-side with 422 `unsupported_field` - never send them blindly:
   * a fan-out that silently dropped a field would pretend it applied everywhere.
   */
  updateChannelInfo(
    overlayId: string,
    platform: string,
    channelId: string,
    body: ChannelInfoUpdateRequest
  ): Promise<ChannelInfo> {
    const q = new URLSearchParams({ platform, channel_id: channelId })
    return apiClient.patch<ChannelInfo>(
      `/api/v1/moderation/overlays/${overlayId}/channel-info?${q}`,
      body
    )
  },

  /**
   * Category search for the autocomplete field. Twitch and Kick only: YouTube
   * has no game-category search, and the endpoint answers 422 there.
   */
  searchChannelInfoCategories(
    overlayId: string,
    platform: string,
    channelId: string,
    query: string
  ): Promise<ChannelInfoCategoryList> {
    const params = new URLSearchParams({ platform, channel_id: channelId, query })
    return apiClient.get<ChannelInfoCategoryList>(
      `/api/v1/moderation/overlays/${overlayId}/channel-info/categories?${params}`
    )
  },

  // --- Delegated moderators (ADR-0048) ------------------------------------
  // Owner-only. Every one of these answers a non-owner with the same 403 body an
  // unknown overlay gets, so a failure here says nothing about who the caller is.

  /** The overlay's delegation roster, plus `used`/`cap` for the invite button. */
  listModerators(overlayId: string): Promise<ModeratorList> {
    return apiClient.get<ModeratorList>(`/api/v1/moderation/overlays/${overlayId}/moderators`)
  },

  /**
   * Mint an invite. The returned `invite_token` is the ONLY time the secret exists
   * outside the streamer's clipboard — only its digest is stored, so there is no
   * endpoint that can show it again.
   */
  createInvite(overlayId: string, body: CreateInviteRequest): Promise<InviteCreated> {
    return apiClient.post<InviteCreated>(
      `/api/v1/moderation/overlays/${overlayId}/moderators`,
      body,
      idempotencyHeader()
    )
  },

  /**
   * Narrow or widen a grant. Omit a field to leave that dimension alone; `platforms`
   * is a partial map, so one toggle sends one key.
   */
  updateGrant(
    overlayId: string,
    grantId: string,
    body: UpdateGrantRequest
  ): Promise<ModeratorGrant> {
    return apiClient.patch<ModeratorGrant>(
      `/api/v1/moderation/overlays/${overlayId}/moderators/${grantId}`,
      body
    )
  },

  /** Revoke one grant. Takes effect on the moderator's very next request. */
  revokeGrant(overlayId: string, grantId: string): Promise<{ revoked: boolean }> {
    return apiClient.deleteJson<{ revoked: boolean }>(
      `/api/v1/moderation/overlays/${overlayId}/moderators/${grantId}`
    )
  },

  /**
   * The kill switch: revoke every grant on the overlay, unredeemed invites included.
   * Deliberately still available when the delegation gate is closed.
   */
  revokeAllModerators(overlayId: string): Promise<{ revoked: number }> {
    return apiClient.deleteJson<{ revoked: number }>(
      `/api/v1/moderation/overlays/${overlayId}/moderators`
    )
  },

  // --- Moderator side (ADR-0048) -------------------------------------------

  /**
   * The channels this user moderates for other people.
   *
   * `GET /api/v1/overlays` is owner-filtered and there is no shared-with-me listing,
   * so this is the ONLY route a delegated moderator has into an overlay they do not
   * own. Never feature-gated: a moderator must be able to see a delegation even when
   * the streamer's plan has lapsed, which shows up as `available: false` per row.
   */
  listDelegations(): Promise<DelegationList> {
    return apiClient.get<DelegationList>('/api/v1/moderation/delegations')
  },

  /**
   * Read an invite without redeeming it. The secret travels in the BODY, never the
   * path — a moderation credential in a URL lands in access logs, proxy logs and
   * `Referer` headers on the way. The response carries no `overlay_id`; that is
   * disclosed on acceptance.
   */
  previewInvite(token: string): Promise<InvitePreview> {
    return apiClient.post<InvitePreview>('/api/v1/moderation/invites/preview', { token })
  },

  /** Redeem an invite, binding the grant to the signed-in account. */
  acceptInvite(token: string): Promise<InviteAccepted> {
    return apiClient.post<InviteAccepted>(
      '/api/v1/moderation/invites/accept',
      { token },
      idempotencyHeader()
    )
  },

  /**
   * Fetch the OAuth URL for a delegated moderator's OWN consent (ADR-0048).
   *
   * Distinct from `get*ConsentUrl` above in three ways that matter: no overlay id
   * (Twitch/Kick moderation scopes are role-based, so one consent serves every
   * streamer who delegated that platform), no base login scopes on the screen, and
   * the credential lands in the moderator's own store rather than touching their
   * login grant. Twitch and Kick are wired; YouTube answers 400 until its leg lands.
   */
  async getModConsentUrl(platform: DelegatablePlatform, actions: ModerationAction[]) {
    const res = await apiClient.get<ConsentUrlResponse>(
      `/api/v1/auth/${platform}/mod-consent?actions=${actions.join(',')}`
    )
    return res.auth_url
  },
}
