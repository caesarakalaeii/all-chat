# Alert Processor

The Alert Processor consumes event-typed messages from the `chat:raw` Redis
Stream (with its own consumer group) and routes them to alert-capable overlays
(`overlay_type` IN `alerts`, `goal`, `list`): it normalizes each event with the
message-processor's platform normalizers, publishes an alert envelope to the
overlay's Pub/Sub channel, persists it to `alert_events`, and feeds `list`
overlay leaderboards and `goal` overlay counts (ADR-0072).

It is a **read-only sibling** of the message-processor: the chat pipeline's
filter/demote path is untouched, and this service's consumer group never sees
the message-processor's pending entries (ADR-0002 consumer-group pattern).

**Port**: 8098
**Deployment**: GitOps repo (`caesar-deployment/apps/workloads/all-chat/alert-processor-deployment.yaml`), two replicas, Prometheus-scraped metrics

---

## Features

- **Redis Streams Consumer**: consumes from `chat:raw` with consumer group
  `alert-processors` (distinct from the message-processor's group)
- **At-least-once delivery**: entries are ACKed only after persist + publish
  succeed; failed alerts are redelivered via a periodic pending-entry reclaim
- **Only alert event types enter the alert path**: an allowlist
  (`isAlertEvent` in `consumer/consumer.go`) passes the event types that have an
  alert profile (`shared/alerts`) plus a short list of public events alert
  overlays render without one (Twitch chat notices like `watch_streak`, YouTube
  `member_joined`, TikTok `like_aggregate`/`treasure_chest`/...). Everything
  else is ACKed and dropped: pure chat, `message_deletion`, the owner-only
  moderation log (`mod_action`, including AutoMod-held text), system warnings,
  and any event type nobody has declared. Whatever passes is published to every
  alerts/goal/list socket, anonymous OBS sources and shared-overlay recipients
  included, so a new event type stays off alert overlays until it is added
  there or given a profile
- **Normalization reuse**: imports the message-processor's platform normalizers
  (Twitch, YouTube, TikTok) instead of duplicating EventData parsing
- **Alert routing**: direct `overlay_chat_sources` UNION `share_requests`
  fan-out (an accepted share to the recipient overlay's owner), filtered to
  alert-capable overlay types
- **Exclusions**: alerts of an account in `retention_exclusions` play and count towards
  goals, but are neither persisted nor ranked (ADR-0096)
- **History**: every other routed alert is persisted to `alert_events`, idempotent on
  `alert_id`
- **Leaderboards**: `list` overlays get Redis sorted sets of summed
  amount-bearing events (bits, gifts, super chats) with a 30-day rolling TTL,
  pushed as debounced `list_update` frames
- **Goals**: bits/Super Chat goals counted once per alert; follower (Twitch) and
  subscriber (YouTube) goals polled only while the overlay is connected
- **Health checks**: `/health/live` and `/health/ready` (Postgres + Redis)
- **Metrics**: Prometheus counters by platform and event_type

---

## Architecture

```
Redis Streams (chat:raw)
  ↓ XREADGROUP (consumer group: alert-processors)
Consumer
  ↓ pass only alert event types (isAlertEvent); ACK the rest
Message-processor normalizers (shared import, one direction only)
  ↓ EventInfo + user
Routing (overlay_type IN ('alerts','goal','list'))
  ↓ direct sources UNION share_requests fan-out
Per overlay:
  1. INSERT alert_events ... ON CONFLICT (id) DO NOTHING
  2. PUBLISH overlay:{overlay_id}:alerts
  3. 'list' overlays: ZINCRBY overlay:{overlay_id}:leaderboard:{category}
     → mark board dirty → list_update (debounced, listpush)
     'goal' overlays: INCRBYFLOAT overlay:{overlay_id}:goal:{metric} → goal frame

Goal poller (every GOAL_POLL_SECONDS, both replicas):
  goal overlays with followers/subscribers goals
  ↓ only if overlay:connected:{id} exists (gateway demand key)
  ↓ only if SET overlay:{id}:goal-poll-lock NX wins (one replica per interval)
  Helix channels/followers | YouTube channels.list (reserve/confirm quota)
  ↓ SET overlay:{id}:goal:{metric}, PUBLISH goal frame
```

---

## Stream and consumer group

| Constant        | Value             | Notes                                        |
|-----------------|-------------------|----------------------------------------------|
| Stream key      | `chat:raw`        | Shared with the message-processor (ADR-0002) |
| Consumer group  | `alert-processors`| Own PEL; ACKs only after the alert lands      |

The group is created with `XGROUP CREATE` (offset `0`, never `MKSTREAM`): a
deployment where no listener has published yet must not have its consumer
fabricate the stream. Until `chat:raw` exists the create failure is logged once
and retried lazily — the pod stays healthy.

Messages are ACKed only after the handler succeeds. A failure leaves the entry
in the group's pending-entries list; a sweep every minute reclaims entries idle
for more than 5 minutes (a processor that died mid-batch) and reprocesses them.
Re-delivery is expected: the alert may reach subscribers twice, and the
`alert_events` write is idempotent so history is not doubled.

---

## Alert envelope

Published as JSON to `overlay:{overlay_id}:alerts` (the same payload is stored
in `alert_events.event_data` as the normalized event):

```json
{
  "alert_id": "2f1c1e2a-...-uuidv5",
  "overlay_id": "overlay-uuid",
  "platform": "twitch",
  "event_type": "bits",
  "event_data": {
    "type": "bits",
    "tier": "high",
    "value": { "amount": 100, "currency": "bits", "display_text": "100 bits" },
    "duration": 0,
    "is_update": false,
    "metadata": { }
  },
  "user": {
    "id": "12345678",
    "name": "SomeChatter",
    "avatar_url": ""
  },
  "message": "Cheer100 great stream",
  "occurred_at": "2026-03-01T12:00:00Z"
}
```

`message` is the event's chat text (`RawChatMessage.text`); it feeds the
`{message}` placeholder of alert profiles (ADR-0070) and is not persisted.
The api-gateway forwards this envelope to the overlay as a `type: "alert"`
WebSocket frame with the overlay's resolved alert profile attached
(see `services/api-gateway/README.md`).

`user.avatar_url` is empty for Twitch events: the message-processor's avatar
enricher runs in the chat pipeline only, and this service does not re-run it.
TikTok, YouTube and Discord events carry the avatar the platform supplies.
Alert overlays should render a fallback rather than assume a URL is present.

`alert_id` is a **deterministic UUIDv5** of (platform, channel id, message id,
overlay id) — stable across at-least-once re-deliveries so `ON CONFLICT (id) DO
NOTHING` dedupes history, unique per target overlay so one event routed to N
overlays stores N rows (migration `106_alert_events`).

`event_data` is the message-processor's normalized `EventInfo`, so alerts
interpret EventData exactly as the chat pipeline renders the same event.

---

## Leaderboards (`list` overlays only)

| Item    | Value                                                    |
|---------|----------------------------------------------------------|
| Key     | `overlay:{overlay_id}:leaderboard:{category}`            |
| Type    | sorted set, score = summed amount, member = `{platform}:{user_id}` |
| TTL     | 30 days, refreshed on every write                        |

Categories (amount-bearing events only):

| Category     | Event types                                        |
|--------------|----------------------------------------------------|
| `bits`       | `bits`                                             |
| `gifts`      | `mystery_gift`, `gift_subscription`, `membership_gift`, `gift` |
| `super_chat` | `super_chat`                                       |

The scoring script also keeps `overlay:{overlay_id}:leaderboard:{category}:names`
(hash member → latest display name, same TTL) so the list renders names.

Every changed board is marked dirty; a flush every second claims
`SET overlay:{id}:list-push:{category} NX PX 2000` and, if won, publishes the
board's top 25 as `{"type":"list_update","overlay_id","category","entries":[{rank,name,platform,amount}]}`.
A replica that loses the window keeps the board dirty, so the cluster sends at
most one frame per board per 2s and never drops the last change (ADR-0072).

---

## Goals (`goal` overlays, ADR-0072)

The goal is the overlay's `goal_configs` row (overlay-manager owns it).

| Metric | Platform | Source |
|---|---|---|
| `bits` | twitch | counted: `INCRBYFLOAT overlay:{id}:goal:bits`, once per alert (claim `overlay:{id}:goal-counted:{alert_id}`) |
| `super_chat` | youtube | counted, same pattern |
| `followers` | twitch | polled: Helix `GET /channels/followers?broadcaster_id=` `total`, the owner's token (`moderation-service/tokens`, ADR-0016) |
| `subscribers` | youtube | polled: `channels.list?part=statistics&id=` (1 unit) through `shared/quota` reserve/confirm/rollback |

Counted goals push `{"type":"goal","overlay_id","goal","current","target","title"}`
with `current = starting_value + counted`; only events matching the configured
metric count. Polls run every `GOAL_POLL_SECONDS` only for overlays whose
`overlay:connected:{id}` key exists, behind a per-overlay lock
(`overlay:{id}:goal-poll-lock`, interval − 1s), and store the count in
`overlay:{id}:goal:{metric}`. A missing/revoked credential stores
`overlay:{id}:goal-status = reconnect`, a hidden YouTube count `hidden`
(TTL 3 intervals); the editor shows it. YouTube rounds public subscriber counts.

---

## Environment variables

### Required

```bash
DATABASE_PASSWORD          # Postgres password
```

### Optional (defaults shown)

```bash
PORT=8098                  # HTTP port (health + metrics)
LOG_LEVEL=info
DATABASE_HOST=localhost
DATABASE_PORT=5432
DATABASE_NAME=allchat
DATABASE_USER=allchat
REDIS_HOST=localhost
REDIS_PORT=6379
REDIS_PASSWORD=            # empty = AUTH disabled
APP_VERSION=0.1.0
ENVIRONMENT=development
OTEL_ENABLED=false         # OpenTelemetry tracing opt-in
OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317
GOAL_POLL_SECONDS=60       # follower/subscriber goal poll interval
TOKEN_ENCRYPTION_KEY_V1=   # token cipher; without it no goal is polled
TWITCH_CLIENT_ID= TWITCH_CLIENT_SECRET=     # follower goals (token refresh + Helix)
YOUTUBE_CLIENT_ID= YOUTUBE_CLIENT_SECRET=   # subscriber goals (token refresh)
YOUTUBE_QUOTA_LIMIT_DAILY= # default shared/quota.DefaultDailyLimit
```

---

## Metrics

The event counters are labelled by `platform` and `event_type` (`event_type` is `chat` for chat
lines, so the consumed/routed delta is the volume the alert path skips):

| Metric                                       | Meaning                                  |
|----------------------------------------------|------------------------------------------|
| `alert_processor_events_consumed_total`      | stream entries parsed and accepted       |
| `alert_processor_events_routed_total`        | alerts fanned out (one per event × overlay) |
| `alert_processor_events_persisted_total`     | `alert_events` write attempts            |
| `alert_processor_publish_errors_total`       | failed publishes (alert is redelivered)  |
| `alert_processor_goal_poll_total{platform,result}` | goal polls: `ok`, `reconnect`, `hidden`, `quota_skipped`, `error` |
| `alert_processor_goal_api_errors_total{platform}`  | goal polls that failed at the API/token layer |

YouTube goal polls are also counted in the shared `youtube_quota_usage` table,
so `listener_quota_usage_percentage` (youtube-quota-monitor, ADR-0023) includes them.

---

## Deployment

Compose: `alert-processor` in `deployments/docker-compose.yml` (port 8098).

Kubernetes manifests live in the GitOps repo
(`caesarakalaeii/caesar-deployment`,
`apps/workloads/all-chat/alert-processor-deployment.yaml`) — deliberately not in
this repository. The pod runs the migrations init container like the
message-processor, so `alert_events` is created idempotently on start.
