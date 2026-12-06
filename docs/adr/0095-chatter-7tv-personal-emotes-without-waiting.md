# ADR-0095: A chatter's 7TV personal emotes, looked up without holding the message

**Date**: 2026-12-06
**Status**: Accepted
**Deciders**: caesarakalaeii

## Context

Twitch and Kick chatters get their 7TV personal emotes on top of the channel's.
emote-service looks the chatter up at `/v3/users/{platform}/{id}` and merges the result
into the channel's set. Message-processor caches the two halves under separate keys
(channel and per-user, see `services/message-processor/README.md`).

That lookup used the wrong set. It took `emote_set_id`, the set active in the chatter's
**own channel**, often hundreds of emotes. 7TV never shows that set on the chatter's
messages in other channels. Anyone who ran a 7TV channel therefore had ordinary words
turned into emotes in every chat they typed in. 7TV's personal emotes are a separate,
small set (5 slots, a subscriber perk). It is listed in the same response under
`user.emote_sets` with the PERSONAL flag (4). message-processor's `seventv.Manager`
had the same bug: it subscribed to each chatter's channel set for live updates.

Users reported that messages show up slowly. Production numbers from 2026-12-06:

- `emote_enrichment` was the slowest message-processor stage: p50 22ms, p95 383ms,
  p99 1.85s. About 6% of messages took 250ms or longer, which matched the 6% cache-miss
  rate. Almost every miss was a chatter whose per-user key was missing: a new chatter,
  or one whose entry had expired.
- emote-service `/emotes/channel/:channel` took p50 400ms, p95 1.83s and p99 2.38s.
  Its 3s per-provider timeout capped the slowest requests.

A request with a user id went through `FetchCombinedEmotes`. That call fetched the
channel's 7TV user, the channel's emote set, the 7TV globals, the chatter's 7TV user and
the chatter's set, one after another. Its cache key included the user id, so the channel
half was never reused between chatters. Each 7TV call takes ~0.2s (404) to ~1s, and
message-processor waited for all of them before it could publish the message.

## Decision

1. **A chatter's set is their 7TV personal set**: the entry in `user.emote_sets` with
   the PERSONAL flag, fetched from `/v3/emote-sets/{id}`. A chatter without one has no
   set of their own. `emote_set_id` is only ever used as a *channel's* set. This applies
   to emote-service (`personalEmoteSetID` in `clients/seventv.go`) and to
   message-processor's live-update subscriptions (`PersonalEmoteSetID` in
   `seventv/manager.go`).
2. **emote-service splits the request in two.** A request with a user id and no 7TV
   override reads the channel half from the same cache entry as a request without a user
   id, and fetches only the chatter's own set (`FetchUserEmotes`), cached per chatter
   under `user:{platform}:{user_id}`. The two halves run in parallel. If the chatter
   lookup fails, the channel half is still served, and the failure is not cached. A new
   chatter now costs one 7TV lookup instead of a chain of four or five.
   (`fetchChannelPlusUser` in `services/emote-service/handlers/emote.go`.)
3. **message-processor does not wait for that lookup.** When the chatter's per-user key
   is missing and the channel key is cached, the message is enriched with the channel's
   set right away. The chatter's own set is fetched in the background and cached for their
   next message. Only a cold channel, with no channel entry cached, still fetches inline.
4. **Background fetches are bounded** to `maxBackgroundFetches` (16) per pod, the same
   limit the consumer's concurrency used to put on these lookups when they ran inline. If
   all slots are busy the fetch is skipped, and the chatter's next message tries again. A
   raid's burst of new chatters therefore cannot flood emote-service and 7TV.

## Consequences

- A personal set is shown whenever the chatter owns one. Whether they are still entitled
  to it (an active 7TV subscription) is visible only through 7TV's authenticated
  entitlements API (`entitlements.traverse` returns `LACKING_PRIVILEGES`). The owned set
  is also what the public v4 `User.personalEmoteSet` field returns. So a chatter whose
  subscription lapsed may keep showing their (at most 5) personal emotes in All-Chat
  while 7TV's own clients hide them. Matching 7TV exactly would mean following
  entitlement events on the 7TV EventAPI, which arrive only for chatters whose 7TV client
  announces their presence.

- A chatter's first message, and their first message after the per-user entry expires
  (1h fresh, 13h servable), renders only the channel's emotes. Their own 7TV set renders
  from the next message on. The maintainer accepted this trade on 2026-12-06 over
  holding about 6% of messages for 0.2 to 1s.
- The cache-hit path is unchanged and costs roughly 10ms per channel-key read, mostly
  moving and decoding a JSON blob of up to ~200 KB (Redis itself answers in ~11µs). An
  in-process cache of decoded entries would remove most of that. It was not built here,
  because invalidation from the 7TV EventAPI (`seventv/manager.go`) only clears Redis,
  so an in-process copy would stay stale on every pod.
- emote-service no longer writes a full combined set per chatter (`{channel}:{user}::`
  keys). It writes only the chatter's own set, which for most chatters is an empty list.
