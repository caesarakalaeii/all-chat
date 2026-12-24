# ADR-0095: Channel info edits act with the streamer's credential

**Date**: 2026-12-08
**Status**: Accepted
**Deciders**: caesarakalaeii

## Context

Streamers want to switch their stream's title and category from the chat monitor,
including handing that job to a moderator ("change the title to X, I'm playing Y now").
The moderation write-path (ADR-0017) is built on ADR-0048's delegation model: a moderator
acts with their OWN platform credential, and the platform re-checks their moderator role
on every call. ADR-0048's audit invariant encodes that in the audit log: for a delegated
row `credential_user_id` must equal `actor_user_id`, never the owner the action was done
for.

Channel-info editing cannot follow that model. No platform offers a delegated
"edit someone else's channel" scope:

| Platform | Endpoint | Required scope | Settable |
| --- | --- | --- | --- |
| Twitch | `PATCH /helix/channels` | `channel:manage:broadcast` | title, category, language, tags, classification labels |
| Kick | `PATCH /public/v1/channels` | `channel:write` (read needs `channel:read`) | `stream_title`, `category_id` |
| YouTube | `videos.update` (`part=snippet`) | `youtube.force-ssl` (already granted by ADR-0017 consent) | title, description of the live broadcast video |

Every one of these endpoints accepts only the broadcaster's own token. A moderator's
credential physically cannot perform the call, so there is no platform-side re-check of
moderator status available — All-Chat's grant check would be the ONLY authority, and the
change lands in the streamer's name on the platform's own log.

## Decision

Channel-info editing ships as a deliberate, narrow exception to ADR-0048's invariant
(moderation-service implements it; the write path lives in the channelinfo domain):

- **Whose credential runs**: always the streamer's stored platform token, resolved by the
  existing owner-anchored token sources. Never the caller's.
- **Who is authorized**: the overlay owner, or a delegated moderator whose grant carries
  the `channel_info` flag. The flag is a separate column on `overlay_moderators`
  (migration 130, `BOOLEAN NOT NULL DEFAULT FALSE`), NOT an entry in the delegatable
  action allowlist — it never widens a moderator's own consent screen, because the
  scopes behind it belong to the broadcaster.
- **How it is audited**: every write records `actor_user_id` = the caller and
  `credential_user_id` = the owner. That inversion of the ADR-0048 invariant is the
  machine-visible signature of this exception, not a bug; anything else reading the audit
  log must expect it for `channel_info` rows.
- **How it is consented**: the streamer's existing "advanced controls" re-consent gains
  the `channel_info` pseudo-action, which adds `channel:manage:broadcast` (Twitch) or
  `channel:read` + `channel:write` (Kick) to the grant. YouTube needs nothing new. The
  new scopes join `preservableScopes`, so a plain login never drops the grant.
  `channel_info` is deliberately absent from `delegatableActions` (the moderator consent
  flow): branding is owner-only at the credential level.
- **How it is gated**: the `channel_info` feature gate (ADR-0008, `is_premium=TRUE`),
  keyed on the overlay owner like moderation itself — a premium streamer's moderators get
  it for free.
- **Platform scope**: v1 ships title + category on Twitch and Kick, and title +
  description on YouTube (a partial snippet update; there is no game category to set on
  YouTube). Twitch language/tags and Kick's `custom_tags` are deliberately excluded from
  v1: Kick's PATCH does accept `custom_tags`, so that is a product narrowing, not a
  platform limit. YouTube's write costs 50 quota units and goes through the existing
  reserve/confirm/rollback accounting (ADR-0006), with the broadcast id read from the
  cached `youtube:stream:state:<channel>` payload.

## Consequences

- The ADR-0048 invariant keeps its general force: for every delegated moderation action
  `credential_user_id` still equals `actor_user_id`. ADR-0095 carves out exactly one
  action class, and the audit row's owner `credential_user_id` is how a reader tells them
  apart.
- A moderator granted `channel_info` changes the stream in the streamer's name with no
  platform-side role re-check. The streamer grants it per moderator, off by default, and
  can revoke it (or the whole grant) at any time from the Moderators panel; every such
  write is attributable in the moderation log.
- Owners who consented to moderation before this feature must run the re-consent once to
  gain the new Twitch/Kick scopes; until then the panel offers the enable action instead
  of a dead-end.
