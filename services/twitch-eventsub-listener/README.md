# Twitch EventSub Listener Service

## Overview

The Twitch EventSub Listener connects to Twitch's EventSub WebSocket API to receive real-time events that are not available via IRC, primarily **channel point redemptions**.

**Version:** 1.0.0

**Why a separate service?**
- EventSub uses WebSocket (different from IRC)
- Requires app access tokens (not user OAuth)
- Session-based subscriptions (can't scale horizontally like IRC)
- Optional deployment (only needed if users want channel points displayed)

## Features

- WebSocket connection to `wss://eventsub.wss.twitch.tv/ws`
- App access token authentication (client credentials flow)
- Subscription management for channel point redemptions
- **Leader election** (only one instance creates subscriptions)
- Dynamic channel tracking (syncs from database every 30s)
- Publishes events to Redis Streams (`chat:raw`)
- Automatic reconnection with session resumption
- **Source heartbeat**: bumps `overlay_chat_sources.updated_at` for every channel it holds
  a live `channel.chat.message` subscription for, each sync tick (leader-gated), so the
  source-manager cleanup job never marks an actively-delivered Twitch source stale. This
  honors the heartbeat contract the YouTube/Kick listeners already follow (migration 059,
  ADR-0032); before it, IRC-in-enforce-mode + no EventSub heartbeat meant Twitch sources
  on always-open overlays were deactivated after 24h and their chat silently dropped.
- Health check endpoints

## Supported Events

### Currently Implemented
- ✅ `channel.channel_points_custom_reward_redemption.add` - Channel point redemptions
- ✅ `channel.subscribe` / `channel.subscription.gift` / `channel.subscription.message` - Subscriptions, gifts, resubs
- ✅ `channel.cheer`, `channel.raid`, `channel.follow` - Bits, raids, follows
- ✅ `channel.bits.use` - **Bits Power-ups** (On-Screen Celebrations, Message Effects, Gigantified Emotes, custom Power-ups) as event `power_up`, with `power_up_type` and the bits spent. Cheers on this subscription are skipped because `channel.cheer` already delivers them. Message Effect and Gigantified Emote text is left off the event since it also arrives as a chat message. Same `bits:read` grant as cheers; rides the `enable_twitch_bits` toggle. Twitch sends nothing when the streamer uses a Power-up for free on their own channel.
- ✅ `stream.online` / `stream.offline` - Stream lifecycle (cross-platform discovery + credits)
- ✅ `channel.chat.message` - **Chat reading** (demand-gated; see below)
- ✅ `channel.chat.notification` - **Chat notices** (watch streaks, announcements, and other "events that appear in chat"; see below)
- ✅ `channel.chat.message_delete` / `channel.chat.clear_user_messages` / `channel.chat.clear` - **Chat moderation** (single delete, user timeout/ban, full clear; see below)
- ✅ `channel.moderate` (v2) - **Moderator actions** with the acting moderator's identity (ban, timeout, delete, warn, VIP/mod grants, blocked-term list edits; scope-gated, see below)
- ✅ `automod.message.hold` (v2) - A chat message AutoMod held for review, with its text, category and severity level
- ✅ `automod.message.update` (v2) - How a held message was resolved (`approved` / `denied` / `expired`) and by which moderator
- ✅ `channel.ad_break.begin` (v1) - **Ad breaks**, scheduled by Ads Manager or run by hand, as event `ad_break` for the owner's monitor (scope-gated, see below)

> Transport note: subscriptions use **webhook** transport (HTTP callback at `EVENTSUB_CALLBACK_URL`), not the EventSub WebSocket. Twitch verifies each subscription via a `webhook_callback_verification` challenge before it becomes `enabled`.

### Chat Reading (channel.chat.message)

To relieve the IRC bot's ~100-channel cap, channels whose owner granted the chat scopes
(`user:read:chat` + `user:bot` + `channel:bot`) are read via EventSub instead of IRC.

**Dynamic ownership claim (ADR-0015).** The IRC↔EventSub split is NOT a static scope predicate — it
tracks *actual delivery*. On every delivered `channel.chat.message`, the webhook handler writes a
per-channel claim key `eventsub:chat:owner:{login}` (TTL `EVENTSUB_CHAT_CLAIM_TTL`, default 5m,
throttled to one write per channel per 60s) and releases it on revocation. The IRC listener excludes
only channels that hold a **live claim** (`SCAN eventsub:chat:owner:*`). Any channel EventSub is not
currently serving — never subscribed, verification failed, partial scope, revoked, or during an
outage — has no claim and is read by IRC, the always-on fallback. The brief handoff overlap is made
idempotent by message-processor deduplicating on the native Twitch message id (`tags["id"]`, set
identically by both paths). This eliminated the previous permanent-loss modes where a scope-gated
channel was dropped by IRC yet not delivered by EventSub.

The chat subscription is **demand-gated**: it exists only while an overlay using the channel has a
live WebSocket. When demand arrives, the chat subscription is created *before* the always-on event
subscriptions so chat starts flowing with minimal latency.

### Chat Notices (channel.chat.notification)

`channel.chat.message` carries plain chat and nothing else. Twitch delivers "events that appear in
chat" on a separate subscription, and for some of them **the notice is the only carrier of the
chatter's own message text** — most importantly `watch_streak` (a returning viewer's message plus
their milestone) and `announcement` (a `/announce` body). Without this subscription those messages
never arrive at all; they were silently dropped until ADR-0046.

It shares the chat subscription's condition, scopes and lifecycle, so it is created on
`subscribe_chat` and removed on `unsubscribe_chat` alongside the deletion subscriptions. A delivered
notice refreshes the ownership claim and the connected indicator, exactly like a delivered message
(but a *revoked* notification subscription does not release the claim — losing notices does not mean
chat is dead).

**Self-healing.** `reconcileChat` only fires on the demand transition, so a subscription that failed
at creation or was later revoked used to stay dead until demand cycled or the pod restarted — silent
for the companions, since nothing logs "no watch streaks arriving". Two mechanisms fix that: a
revocation evicts the cached subscription id (`ForgetSubscription`, without calling Twitch — the
subscription is already gone, and a stale cache entry would make every re-subscribe a silent no-op),
and a leader-gated repair pass (`ensure_chat`, every `ChatSubscriptionReconcileInterval` = 5m)
re-asserts the set for every chat-active channel. The pass checks `HasSubscription` first, so a
healthy channel costs a map lookup and no API call, and only genuine recreations are logged.

**Scope failures are errors, not quiet fallbacks.** When Twitch rejects `channel.chat.message` with a
403 (the owner's chat-scope grant was revoked or never existed Twitch-side, e.g. after disconnecting
the app in Twitch settings), `subscribe_chat`/`ensure_chat` return an error and log the raw Twitch
response. A channel that fails at creation stays `ChatActive = false`: the sync tick
(`ChannelSyncInterval`) keeps retrying — the `ensure_chat` repair pass only re-asserts chat-active
channels — no ownership claim is written, and an `offline` platform:status carrying an OAuth re-auth
hint is published so the overlay shows the red "Auth Required" indicator. A channel revoked
mid-life (already `ChatActive` when the grant died) is caught by the same sentinel on the repair
pass: it is flipped back to `ChatActive = false`, its ownership claim released, and the re-auth
hint published — so `refreshClaims`/heartbeat stop asserting liveness for a channel whose
subscription cannot exist, and the sync tick owns the bounded retry. Returning `nil` here — with
IRC in enforce mode (ADR-0026) as the only fallback — was the prod incident behind overlay
`36847b00`: the channel looked chat-active, claimed ownership, and silently dropped all Twitch
chat for days while the repair pass suppressed its own error.

Notices are routed by `notice_type` (any `shared_chat_` prefix is stripped first, since the payload
arrives under a prefixed key too):

| Notice type | Handling |
|---|---|
| `sub`, `resub`, `sub_gift`, `community_sub_gift`, `raid` | **skipped** — already delivered by `channel.subscribe` / `channel.subscription.message` / `channel.subscription.gift` / `channel.raid` with richer data. Emitting them here would double-render every sub and raid |
| `watch_streak` | event `watch_streak`; text = the viewer's message. Toggle: `enable_twitch_watch_streaks` (off ⇒ the message still renders as plain chat, only the milestone row is suppressed) |
| `announcement` | event `announcement`; text = the announcement body. Not toggleable (it is chat) |
| `bits_badge_tier` | event `bits_badge_tier` — its own type, **not** `bits`: a lifetime badge unlock must not render as "Bits Cheered!" for a cheer that never happened. Rides the bits toggle |
| `gift_paid_upgrade` / `prime_paid_upgrade` / `pay_it_forward` | events of the same name (gift-sub toggle) |
| `unraid` | event `unraid` (raid toggle) |
| `charity_donation` / `modiversary` | events of the same name |
| anything else, incl. Twitch's `unknown` | event `twitch_notice` off `system_message`, logged at Info so a new Twitch notice type degrades instead of vanishing |

Notice tags are built by delegating to the chat path's own `buildChatTags`, so a notice-borne message
enriches identically to ordinary chat (first-party emote positions, badges, colour, `room-id`,
shared-chat provenance) and is registered in the message-ID registry — a moderator can delete a
watch-streak message like any other. Because the notice carries the same native message id a
`channel.chat.message` would, the message-processor's native-id dedup collapses the two should Twitch
ever send both.

### Chat Moderation (deletions)

A claimed channel is read *only* by EventSub, so IRC's `CLEARMSG`/`CLEARCHAT` handling no longer
runs for it. To keep moderation working, the listener subscribes to the three chat-deletion events
**alongside** `channel.chat.message` (same `user:read:chat` scope, same condition, same demand-gated
lifecycle — created on `subscribe_chat`, removed on `unsubscribe_chat`):

| EventSub event | `deletion_type` | Overlay effect |
|----------------|-----------------|----------------|
| `channel.chat.message_delete` | `single` | removes one message (resolved via the message-ID registry) |
| `channel.chat.clear_user_messages` | `batch` | removes all messages from a user (timeout/ban) |
| `channel.chat.clear` | `clear` | removes all messages for the channel |

These are normalized into the same `message_deletion` raw-event shape `twitch-listener` emits, so the
message-processor and overlay handle EventSub- and IRC-sourced deletions identically.

**Message-ID registry.** Single-message deletes carry only the *native* Twitch message id, so the
listener registers `native id → internal UUID` for every delivered chat message (shared
`message-processor/registry`, 1h TTL — identical to IRC's capture-point registration). For
chat-scoped channels EventSub is the sole writer; without this the message-processor can't resolve
which displayed message to remove and buffers the deletion until it expires.

> **Limitation:** `channel.chat.clear_user_messages` carries no duration, so a timeout is reported as
> a ban (the messages are removed either way; only the moderation-log label differs). See ADR-0015.
> When the mod-log scopes are granted, the `channel.moderate` timeout frame supplies the duration
> and the monitor folds the pair into one correctly labeled row (see below).

### Moderation Log (channel.moderate + AutoMod)

**Three subscriptions, not one.** `channel.moderate` v2 is the moderator *action* feed, and its
`automod_terms` action is an edit to a blocked/permitted **term list** — it carries no message. A
message AutoMod actually held is delivered only by `automod.message.hold` v2, and its resolution
only by `automod.message.update` v2. Subscribing to `channel.moderate` alone would produce a
moderation log with the word "automod" in the title and no held message in it.

All three use the condition `broadcaster_user_id == moderator_user_id == the streamer`: this
iteration reads a channel's own log for its owner, who moderates their own channel. Twitch rejects
a condition carrying only `broadcaster_user_id` with a 400.

**Scope requirement.** The subscriptions are created with the app access token, but Twitch validates
the *broadcaster's* grant at creation time, so a channel whose owner has not consented fails with a
4xx scope error — logged at Info and counted as a scope error, not a failure. The grant is the nine
scopes behind the owner's `?actions=modlog` re-consent (auth-service): the eight `moderator:read:*`
scopes `channel.moderate` v2 requires, plus **`moderator:manage:automod`**. That last one looks
wrong on a read-only service and it is not an oversight: Twitch requires it to create an
`automod.message.hold` subscription and offers no read-only alternative. This service only reads —
the approve/deny write path lives in moderation-service (`POST /api/v1/moderation/overlays/:id/automod`).

Like every event subscription here, these are created once when a channel is first tracked, so a
grant made afterwards takes effect on the next channel (re)sync — a leader change, pod restart, or
the channel being re-added (ADR-0030 known limitation).

**Every action pairs with a deletion frame; the monitor folds them.** A single-message
delete, a timeout/ban, and a full clear each reach the monitor view as two frames: the
`channel.moderate` mod_action (who acted) and the matching `channel.chat.*` deletion
event (what was removed). The `delete` action's payload includes the removed message's
`message_id` (EventData key `message_id`) — the same native id
`channel.chat.message_delete` reports as `target_msg_id` — and the `timeout`/`ban`
actions carry `target_user_id`, the same id `channel.chat.clear_user_messages`
reports. The monitor uses these ids to fold each pair into one attributed log row;
without the fold one action renders as two rows (a timeout even mislabels its second
row as a ban, since the deletion frame carries no duration).

### Ad Breaks (channel.ad_break.begin)

Fires when a mid-roll ad break starts, whether Ads Manager scheduled it or the broadcaster or an
editor ran it by hand. It becomes an `ad_break` event (`buildAdBreak` in `webhooks/handler.go`) with
`duration_seconds`, `is_automatic`, `started_at` and, on manual breaks only, `requester_login`. Twitch
fills the requester on scheduled breaks too, so it is dropped there. Twitch's reference types
`duration_seconds`/`is_automatic` as integer/boolean while its example payload quotes both; the
decoder accepts either.

**Scope requirement.** The broadcaster's `channel:read:ads`, granted through the owner's
`?actions=ads` re-consent (auth-service). A missing grant is a scope error at Info level, like the
moderation log, and the same resync limitation applies. The api-gateway delivers `ad_break` to
owner sockets only and never replays it. See
[docs/features/twitch-ad-breaks.md](../../docs/features/twitch-ad-breaks.md).

### Platform Status Indicators

The listener publishes the chat channel's connection state to the `platform:status` Redis Pub/Sub
channel (consumed by api-gateway → overlay indicators), keyed by the lowercased login. api-gateway
compares that key to `overlay_chat_sources.channel_id` for an exact match.

- **`connected`** is published by the webhook handler when Twitch verifies the
  `channel.chat.message` subscription (it is then `enabled` and will deliver), and again on
  delivered chat, at most once per channel per 60s. The second one is what brings the indicator
  back after an api-gateway or listener restart, since existing subscriptions are not verified
  again.
- **`offline`** is published by the channel manager when the chat subscription is torn down
  (demand lost or channel removed), and by the webhook handler on subscription revocation.

A verification or revocation carries only the broadcaster id and can land on any pod, so the
handler looks the login up in the database by Twitch id (`queryLoginByBroadcasterID` in
`webhooks/handler.go`): the Twitch-login `users` row, else the linked credential in
`twitch_oauth_tokens` (ADR-0016). The linked lookup is what gives an account that logged in with
Kick or YouTube its `connected` before the first chat message; a quiet channel would otherwise sit
at "Inactive" in the monitor.

Two limits: a `users` row wins even when its username predates a Twitch rename the account has not
logged in since, and linked rows are ordered by when each login was first linked. A channel renamed
and linked under a new login resolves to the new one; a channel renamed back to a login it linked
before resolves to the other one, because re-linking does not move `created_at`.

Without this, channels moved off IRC to EventSub would show no Twitch indicator.

### Resolving Channel Logins

A Twitch source stores the channel login and every subscription needs the broadcaster id, so
`SyncChannels` resolves each demanded login through Helix `GET /users` (`resolveBroadcasterID` in
`channels/manager.go`). A channel that does not resolve gets no subscriptions at all.

- A resolved id is cached for the life of the process (a Twitch user id never changes).
- A verdict on the login is cached for that login for 1 hour: "no such user" (deleted or renamed
  account), a 400 (Get Users' answer to malformed input) or a 404.
- Anything else (rejected app token, 403, timeout, 429, 5xx, network error) is a condition of Helix
  or of the app, so it holds for every login at once. It is not cached per channel. It pauses all
  resolves for 1 minute, and the first resolve after the pause is the probe: if it fails the pause
  starts again, if it succeeds the rest of the pass goes through.

A Twitch outage therefore costs one resolve call to Helix per pod per pause, plus one app token
request when the failure is a 401, however many channels are unresolved, and a sync pass stays
short. Probes land 60 to 90s apart: the 60s pause, then the next 30s sync tick. The pause covers
resolves only; subscribe and delete calls for channels that are already resolved are not paused and
keep their own retries. The case this is for is a pod restarted during the outage: every active
login is unresolved then, and retrying each would add load to the outage and, with timeouts, keep
one pass busy past the next. A channel added during the outage comes up within about 90s of Helix
answering again.

One bad login cannot keep the pause going on its own answers: a 400 or 404 for it is a verdict and
stays with that channel, and the login is query-escaped, so a malformed one reaches Helix and gets
its 400 instead of failing before the request is sent. A login whose lookup times out or gets a
5xx re-arms the pause like any outage.

The failed probe is logged at warn with the channel it was for and the cause, once per pause. A
verdict and the channels skipped during a pause log at debug. A resolve cut off by shutdown is
neither: it is not logged, cached or counted as a failed probe.

## Architecture

```
┌─────────────────────────────────────┐
│ Twitch EventSub WebSocket           │
│ wss://eventsub.wss.twitch.tv/ws     │
└──────────────┬──────────────────────┘
               │
               │ WebSocket messages
               │ (Welcome, Notification, Keepalive, Reconnect)
               ↓
┌─────────────────────────────────────┐
│ EventSub Client                     │
│ - Session management                │
│ - Message parsing                   │
│ - Notification handling             │
└──────────────┬──────────────────────┘
               │
               │ onNotification()
               ↓
┌─────────────────────────────────────┐
│ Event Handler                       │
│ - Parse channel points redemption   │
│ - Create RawChatMessage             │
└──────────────┬──────────────────────┘
               │
               ↓
┌─────────────────────────────────────┐
│ Stream Publisher                    │
│ - Publish to Redis Stream           │
│ - Stream: chat:raw                  │
└──────────────┬──────────────────────┘
               │
               ↓
      Message Processor
      (same flow as IRC events)
```

## Leader Election

A single leader manages all EventSub subscriptions (one webhook callback serves the cluster), so
only one pod may create/delete subscriptions at a time. Leadership is a single `shard:0` lease
acquired through the shared `LeadershipCoordinator` (source-manager), per ADR-0007.

- **Leader:** Its subscription callback creates/deletes subscriptions and reads chat.
- **Standby:** The channel manager still runs (started by `LeadershipListener.Start`) but its
  callback is a no-op; it keeps trying to acquire leadership.
- **Acquisition:** `EnsureLeadership` is called **repeatedly** (every ~10s) until acquired, and
  re-acquired after loss. A one-shot attempt is wrong — after a rolling deploy the new pods race
  the outgoing leader's still-held lease, and without retry no pod ever becomes leader.
- **On acquire:** the manager's tracking map is reset (`ResetTracking`) and a sync is triggered,
  so a freshly promoted pod (re)creates every subscription rather than skipping stale entries.

The webhook handler runs on every pod (any pod may receive Twitch's callback); only subscription
*management* is leader-gated.

## Event Flow

1. **Channel Manager** syncs active Twitch channels from database (every 30s)
2. **Subscription Manager** creates EventSub subscription for each channel
3. **EventSub Client** receives notification when user redeems channel points
4. **Event Handler** parses redemption and creates `RawChatMessage`
5. **Publisher** publishes to Redis Stream `chat:raw`
6. **Message Processor** consumes, normalizes, enriches, publishes to overlay Pub/Sub
7. **API Gateway** broadcasts to WebSocket clients
8. **Frontend** displays redemption on overlay

## Configuration

### Environment Variables

```bash
# Twitch Application (required)
TWITCH_CLIENT_ID=your_client_id
TWITCH_CLIENT_SECRET=your_client_secret

# Database (required)
DATABASE_HOST=localhost
DATABASE_PORT=5432
DATABASE_USER=allchat
DATABASE_PASSWORD=allchat_dev_password
DATABASE_NAME=allchat

# Redis (required)
REDIS_HOST=localhost
REDIS_PORT=6379

# Service
PORT=8090
LOG_LEVEL=info  # debug, info, warn, error
```

### Twitch Application Setup

1. Go to https://dev.twitch.tv/console/apps
2. Create or select your application
3. Copy Client ID and Client Secret
4. **No redirect URI needed** (app access token doesn't require user auth)

## Deployment

### Local Development

```bash
# Set environment variables
export TWITCH_CLIENT_ID=your_client_id
export TWITCH_CLIENT_SECRET=your_client_secret

# Build
go build -o bin/twitch-eventsub-listener ./cmd

# Run
./bin/twitch-eventsub-listener
```

### Docker

```bash
docker build -t twitch-eventsub-listener:latest .

docker run -e TWITCH_CLIENT_ID=... \
           -e TWITCH_CLIENT_SECRET=... \
           -e DATABASE_HOST=... \
           -e REDIS_HOST=... \
           twitch-eventsub-listener:latest
```

### Kubernetes

```bash
# Create secret with Twitch credentials
kubectl create secret generic twitch-eventsub-creds \
  --from-literal=client-id=your_client_id \
  --from-literal=client-secret=your_client_secret \
  -n allchat

# Deploy service
kubectl apply -f deployments/k8s/base/twitch-eventsub-listener/
```

## Health Checks

### Liveness Probe
```
GET /health/live
→ 200 OK (always)
```

### Readiness Probe
```
GET /health/ready
→ 200 OK if leader AND connected to EventSub
→ 503 otherwise
```

### Status Endpoint
```
GET /status
→ {
  "is_leader": true,
  "connected": true,
  "session_id": "AQoQexAW..."
}
```

## Monitoring

### Logs

**Leadership Acquired:**
```json
{
  "level": "info",
  "message": "Acquired leadership",
  "instance_id": "uuid"
}
```

**Channel Points Redemption:**
```json
{
  "level": "info",
  "message": "Published channel points redemption",
  "channel": "xqc",
  "username": "viewer123",
  "reward": "Hydrate",
  "cost": 500
}
```

**Session Established:**
```json
{
  "level": "info",
  "message": "EventSub session established",
  "session_id": "AQoQ..."
}
```

### Metrics

- `eventsub_notifications_received{type}` - Notifications received
- `eventsub_subscriptions_active` - Active subscriptions
- `eventsub_websocket_reconnects` - Reconnection count
- `listener_eventsub_revocations_total{platform,service,broadcaster_id,type}` - Twitch-initiated
  subscription revocations. `AllChatTwitchSubscriptionMassRevocation` (caesar-deployment) rates this
  per broadcaster: a burst on one `broadcaster_id` is the user disconnecting the app, which with
  enforce-mode IRC (ADR-0026) stops that channel's chat entirely until re-consent. This alert did
  not exist during the 2026-09-26 silent-chat-loss incident and the same event produced nothing
  but a log line.
- `listener_eventsub_helix_responses_total{operation,code}` - every Helix call the subscription
  manager makes (`create`, `delete`, `get_existing`, `get_user`), by HTTP status (`error` for a
  transport failure). `code="401"` means Twitch rejected the app access token; the manager then
  discards the cached token and the next call requests a new one. `AllChatTwitchEventSubAppTokenRejected`
  (caesar-deployment, critical) fires when 401s keep coming anyway.
- `listener_eventsub_app_token_requests_total{result}` - client-credentials token requests, `success`
  or `failure`. `AllChatTwitchEventSubAppTokenUnavailable` (critical) fires when no request
  succeeded for 10m, which is what a rotated or wrong client secret looks like.

Neither condition shows up in chat volume: subscriptions that already exist keep delivering, so
only channels that are new, re-linked or revoked go silent. On 2026-11-03 the cached app token was
invalidated by Twitch well before its expiry, every create and delete returned 401 for hours, and
the only signal was user reports.

## Troubleshooting

### WebSocket Connection Fails

**Check credentials:**
```bash
curl -X POST "https://id.twitch.tv/oauth2/token?client_id=YOUR_ID&client_secret=YOUR_SECRET&grant_type=client_credentials"
```

Should return:
```json
{
  "access_token": "...",
  "expires_in": 5184000,
  "token_type": "bearer"
}
```

### Subscriptions Not Created

**Check logs:**
```bash
kubectl logs -n allchat -l app=twitch-eventsub-listener | grep subscription
```

**`status 401` / `Invalid OAuth token` on every call:** Twitch rejected the app access token. The
manager discards it and fetches a new one on the next call, so persistent 401s mean the new token
is rejected too: check whether the client secret was rotated, then restart the deployment.

**Verify leader election:**
```bash
kubectl exec -n allchat redis-0 -- redis-cli GET leader:twitch-eventsub
```

### Channel Points Not Appearing

1. **Verify event settings enabled:**
   ```sql
   SELECT enable_twitch_channel_points
   FROM overlay_event_settings
   WHERE overlay_id = '{id}';
   ```

2. **Check Redis Stream:**
   ```bash
   kubectl exec -n allchat redis-0 -- redis-cli \
     XREAD COUNT 10 STREAMS chat:raw 0 | grep channel_points
   ```

3. **Check EventSub session:**
   ```bash
   curl http://localhost:8090/status
   ```

## Event Message Format

**Channel Points Redemption:**
```json
{
  "message_id": "uuid",
  "platform": "twitch",
  "channel_id": "xqc",
  "user_id": "12345",
  "username": "viewer123",
  "text": "Redeemed Hydrate",
  "timestamp": "2026-01-25T...",
  "tags": {...},
  "event_type": "channel_points",
  "event_data": {
    "reward_id": "uuid",
    "reward_title": "Hydrate",
    "reward_cost": 500,
    "reward_prompt": "Drink some water!",
    "user_input": "I'm hydrating!",
    "status": "unfulfilled"
  }
}
```

## Performance

- **Memory:** ~50MB baseline
- **CPU:** <5% under normal load
- **Network:** WebSocket kept alive with periodic keepalives
- **EventSub Limits:** Max 3 WebSocket connections per app (we use 1)

## References

- [Twitch EventSub WebSocket Documentation](https://dev.twitch.tv/docs/eventsub/handling-websocket-events/)
- [EventSub Subscription Types](https://dev.twitch.tv/docs/eventsub/eventsub-subscription-types/)
- [App Access Tokens](https://dev.twitch.tv/docs/authentication/getting-tokens-oauth/#client-credentials-grant-flow)
