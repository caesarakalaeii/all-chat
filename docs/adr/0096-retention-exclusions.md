# ADR-0096: Excluding a platform account from being recorded

**Date**: 2026-12-24
**Status**: Accepted
**Deciders**: caesarakalaeii

## Context

Chatters who never used All-Chat still end up in our records: the alert log, list-overlay
leaderboards, credit-roll session boards, and a viewer record with votes or points when
they use a chat command or earn points. That rests on legitimate interest, so they can
object (Art. 21 GDPR). Erasure (ADR-0088) removes what exists but says itself that the
next message creates a new record. Constraints: the streamer's overlay must not lose chat
or alerts, the message hot path must not gain a database round trip, and the affected
person's IDs must never appear in this public repository.

## Considered options

- Drop the account's messages at the listeners: also removes them from live chat, which
  nobody asked for, and hides them from streamers and moderators who use the monitor while
  they stay visible on the platform, so a troll could ask for exactly that. Has to be built
  once per listener. Rejected.
- Query the database before every write: one round trip per message on the hot path.
  Rejected.
- A table that each writing service holds in memory. Chosen.

## Decision

`retention_exclusions` (migration 132) lists `(platform, platform_user_id)`. There are no
foreign keys, so an objection outlives account and viewer deletion. `shared/retention`
loads it at startup and every 60 seconds. A service does not start when the first load
fails, and keeps the last list when a refresh fails. A missing table counts as empty,
because a service can start before the migration during a rollout.

For a listed account:

| Writer | Effect |
|---|---|
| alert-processor | no `alert_events` row, no list leaderboard entry; the alert still plays, and goals still count it because they hold only a total |
| message-processor | no credit-roll session entry; no avatar, pronoun or personal emote lookup, and nothing about the account in the avatar, pronoun, emote or viewer identity caches. The fallback username color is computed from the ID, never stored |
| engagement-service | chat activity resolves no viewer, so no vote, prediction or points. `exclude_engagement = FALSE` turns this part off for someone who wants to keep them |
| retention-sweeper | deletes existing `alert_events` of the account within 15 minutes |

Not covered, on purpose:

- **Short-lived queues and buffers** (`chat:raw`, replay buffer, command and failed-message
  queues): live chat needs them and they expire on their own.
- **Channel avatars**: the picture and name of a channel a shared-chat message came from are
  cached for 24 hours, also when that channel belongs to an excluded account.
- **What a person does while signed in to All-Chat**: signing in, voting on the
  participation page or earning watch time there is their own use of the service.
- **Moderation log and bans**: kept for abuse forensics (ADR-0017).

Entries are added by hand in the database, following the
[privacy request runbook](../runbooks/privacy-request.md). There is no admin UI: requests
are rare, and each needs an identity check first.

## Consequences

- An exclusion takes effect within a minute, without a deploy.
- We keep the platform ID of someone who asked not to be recorded, because it is the only
  way to honour that. The privacy policy says so.
- Someone who writes under a new platform account has to object again.
- A new feature that stores data about chatters has to ask `shared/retention` too.

## Implementation

`migrations/132_retention_exclusions.sql`; `shared/retention`; alert-processor
`processor/`; message-processor `sessions/capture.go` and
`UserInfo.NoStore`, which the enrichers in `enricher/` respect; engagement-service
`repository.GetOrCreateViewerByPlatform`; auth-service `cmd/retention-sweeper`.
