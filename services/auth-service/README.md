# Auth Service

The Auth Service handles multi-platform OAuth authentication (Twitch, YouTube, Kick) and issues JWT tokens for API access. It manages user sessions, OAuth token storage, and token refresh flows.

**Port**: 8081
**Status**: ✅ Production Ready

---

## Features

- **Multi-Platform OAuth**: Twitch, YouTube, Kick OAuth 2.0 authorization flows
- **JWT Token Issuance**: Generate secure JWT tokens for API authentication
- **Token Refresh**: Automatic OAuth token refresh before expiry
- **User Management**: Create/update user accounts linked to platform identities
- **Session Management**: Redis-based session storage with TTL
- **Token Encryption**: Basic encryption for OAuth tokens at rest
- **Health Checks**: Liveness and readiness probes for Kubernetes
- **Metrics**: Prometheus metrics for OAuth flows, token generation, errors
- **Chat Bots (ADR-0081)**: stores custom + All-Chat bot credentials and sends command/timer messages as a bot sender via the internal bot-send route

---

## Architecture

```
Frontend (Login Button)
  ↓ redirect
OAuth Provider (Twitch/YouTube/Kick)
  ↓ authorization code
Auth Service (/oauth/{platform}/callback)
  ↓ exchange code for tokens
OAuth Provider API
  ↓ access token + refresh token
Auth Service (store in database)
  ↓ generate JWT
Frontend (store JWT, redirect to dashboard)
```

---

## Environment Variables

### Required

```bash
# Twitch OAuth
TWITCH_CLIENT_ID=your_client_id
TWITCH_CLIENT_SECRET=your_client_secret

# YouTube OAuth
YOUTUBE_CLIENT_ID=xxx.apps.googleusercontent.com
YOUTUBE_CLIENT_SECRET=GOCSPX-xxxxx
YOUTUBE_API_KEY=AIzaSyXXXXXX  # (optional, for API calls)

# Kick OAuth
KICK_CLIENT_ID=your_client_id
KICK_CLIENT_SECRET=your_client_secret

# JWT Configuration
JWT_SECRET=your-secret-key-min-32-chars
JWT_EXPIRY_HOURS=24  # Token validity duration

# Database connection
DATABASE_HOST=localhost
DATABASE_PORT=5432
DATABASE_USER=allchat
DATABASE_PASSWORD=allchat_dev_password
DATABASE_NAME=allchat

# Redis connection
REDIS_HOST=localhost
REDIS_PORT=6379

# Frontend URL (for OAuth redirects)
FRONTEND_URL=http://localhost:3000
```

### Optional

```bash
# Server configuration
PORT=8081
LOG_LEVEL=info  # debug, info, warn, error

# Extra first-party frontend origins (e.g. the beta deployment), comma-separated.
# OAuth flows started from one of these hosts use its registered callback URI
# and redirect back to it; FRONTEND_URL stays the canonical fallback.
# FRONTEND_URLS=https://allch.at,https://beta.allch.at

# OpenTelemetry tracing
OTEL_ENABLED=false
OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317

# Usage metrics: how often the active-user windows behind
# allchat_active_users{window=...} are re-sampled from the database
USAGE_SAMPLE_INTERVAL_SECONDS=120

# Public base of uploaded media, used for the file URLs in the data export.
# Same value as media-service's; defaults to production's.
MEDIA_PUBLIC_URL=https://media.allch.at/allchat-media

# Application
APP_VERSION=dev
ENVIRONMENT=development
```

---

## Running Locally

### Prerequisites

- Go 1.26+
- PostgreSQL with all-chat schema
- Redis
- OAuth credentials from Twitch, YouTube, Kick

### Get OAuth Credentials

**Twitch**:
1. Go to https://dev.twitch.tv/console/apps
2. Create application
3. Add OAuth redirect: `http://localhost:8080/api/v1/auth/twitch/callback`
4. Copy Client ID and Client Secret

**YouTube**:
1. Go to https://console.developers.google.com/
2. Create project
3. Enable YouTube Data API v3
4. Create OAuth 2.0 credentials
5. Add redirect: `http://localhost:8080/api/v1/auth/youtube/callback`
6. Copy Client ID and Client Secret

**Kick**:
1. Create an app in the Developer tab of your Kick account settings (https://kick.com/settings/developer)
2. Enable the scopes All-Chat requests: `user:read`, `channel:read`, `chat:write`, `moderation:ban`, `moderation:chat_message:manage`. Kick returns only the scopes it grants, and the token exchange records exactly those; a token without `chat:write` leaves the monitor's Kick send pill locked however often the streamer re-consents
3. Add redirect: `http://localhost:8080/api/v1/auth/kick/callback`
4. Copy Client ID and Client Secret

### Development

```bash
# Set environment variables
export TWITCH_CLIENT_ID=your_id
export TWITCH_CLIENT_SECRET=your_secret
export YOUTUBE_CLIENT_ID=your_id
export YOUTUBE_CLIENT_SECRET=your_secret
export JWT_SECRET=your-very-secure-secret-min-32-chars
export DATABASE_HOST=localhost
export REDIS_HOST=localhost

# Run the service
cd services/auth-service
go run ./cmd

# Or build and run
go build -o auth-service ./cmd
./auth-service
```

### With Docker Compose

```bash
# Add to .env file
TWITCH_CLIENT_ID=...
TWITCH_CLIENT_SECRET=...
YOUTUBE_CLIENT_ID=...
YOUTUBE_CLIENT_SECRET=...
JWT_SECRET=...

# Start service
make docker-up
```

---

## API Endpoints

### OAuth Flows

**Twitch OAuth**:
```bash
# 1. Initiate OAuth (redirect to Twitch)
GET /api/v1/auth/twitch/authorize
→ Redirects to: https://id.twitch.tv/oauth2/authorize?client_id=...&redirect_uri=...&scope=user:read:email

# 2. OAuth callback (Twitch redirects here)
GET /api/v1/auth/twitch/callback?code=...&state=...
→ Redirects to: {frontend}/auth/callback?code=<short-lived code>, or with ?error= (see "Login refusals")
```

**YouTube OAuth**:
```bash
# 1. Initiate OAuth (redirect to Google)
GET /api/v1/auth/youtube/authorize
→ Redirects to: https://accounts.google.com/o/oauth2/v2/auth?client_id=...&scope=youtube.readonly

# 2. OAuth callback (Google redirects here)
GET /api/v1/auth/youtube/callback?code=...&state=...
→ Redirects to: {frontend}/auth/callback?code=<short-lived code>, or with ?error= (see "Login refusals")
```

**Kick OAuth** (OAuth 2.1 + PKCE):
```bash
# 1. Initiate OAuth
GET /api/v1/auth/kick/login
→ Returns: { "auth_url": "https://id.kick.com/oauth/authorize?...&code_challenge=..." }

# 2. OAuth callback (Kick redirects here)
GET /api/v1/auth/kick/callback?code=...&state=...
→ Redirects to: {frontend}/auth/callback?code=<short-lived code>, or with ?error= (see "Login refusals")
```

**Login refusals**: a first login (no account has this platform id yet) that may not create an account redirects to the frontend callback page with an error instead of a code. Neither case signs the visitor in.

```bash
# The platform channel is already a source on another account's overlay
{frontend}/auth/callback?error=duplicate_account&existing_username=<that account>&platform=kick
# Another account already uses the handle as its username (unique across platforms, migration 043)
{frontend}/auth/callback?error=username_taken&existing_username=<the visitor's own handle>&platform=kick
```

A matching username is not proof of identity: the same handle on two platforms can belong to two people. `username_taken` therefore creates nothing, links nothing to the account holding the name and reveals nothing about it. The owner signs in the way they did before and connects the platform to an overlay. That add-source records the platform id on the account, so that platform's login reaches it from then on, unless another account already holds the id or the account already has a different one for that platform (ADR-0016). Any other failure to find or create the account answers `500 {"error":"Failed to process user"}`, including an account lookup that fails for a reason other than "not found".

Facebook and Instagram logins have no id column. Their username is the app-scoped Meta user id, the same for both logins, and the account is looked up by it among Facebook and Instagram accounts only (`GetByMetaUserID`), never among other platforms' accounts whose username happens to be the same digits. Migration 005's `users_auth_provider_check` and `users_at_least_one_oauth_id` constraints do not admit an account without a Twitch, Google or Kick id, so these logins cannot create one and answer that 500. Facebook and Instagram are connected through add-source.

Add-source and the advanced-controls re-consent (`GET /api/v1/auth/kick/moderation/:overlay_id`) resolve the streamer's channel **slug**, which is what the source and the linked credential are keyed by. The callback tries the user token first (needs `channel:read`) and falls back to an app access token (`client_credentials`) looking the channel up by broadcaster id, which needs no user scope. Kick slugs are case-insensitive, so a slug that differs only in case from an existing source or `kick_oauth_tokens` row (older rows were keyed by the display name) updates that row instead of adding a second one.

For an account whose login is **not** Kick, the Kick credential lives in `kick_oauth_tokens`, never on the `users` row (which holds the login platform's token). The streamer send endpoint (`POST /api/v1/auth/chat/send`) uses that linked credential, the newest row carrying `chat:write`, and refreshes it in place when it is within 5 minutes of expiry.

Every `type=user` send to Kick (streamer, viewer, custom bot) carries `broadcaster_user_id` as a JSON **number**: Kick types it as an integer and answers a string with 400 "Invalid request". The id is stored as text and parsed in `kickUserChatBody`, which takes unsigned decimal digits only. An id it cannot parse is never sent to Kick. The streamer and bot sends then fail as `reauth_required`, because reconnecting Kick stores the numeric id again. The viewer send answers 422 "The streamer has not configured this platform in All-Chat." instead, because a viewer cannot repair the streamer's id.

A failed single-platform send answers JSON `{ "error", "platform" }`, plus `details` where there is something to say; `streamerSendHTTPResponse` in `handlers/chat_send.go` holds the full mapping. auth-service itself never answers a send with 502 or 504, because Cloudflare replaces the body of an origin 502/504 with its own HTML page and the monitor then has nothing to show. That can still happen one hop earlier: api-gateway answers 502 when it cannot reach auth-service, and that body is replaced the same way.

- Platform 401 is `reauth_required` (401), platform 403 is `missing_scope` (403).
- A failure the phrase rules in `classifySendError` recognise keeps their answer even when it arrived as a platform 4xx: not live or platform not configured is 422 `unavailable`, and a failed token refresh or decrypt is `reauth_required` (401). The rules match on the error text, which includes the platform's response body.
- Any other platform 4xx except 408 and 429 is `send_failed` with 422: the platform refused this message. `details` carries the platform's own message.
- Platform 408, 429 or 5xx, or a network failure, is `send_failed` with 503 and a "try again" text, since trying again is what helps.

On the streamer and bot sends, text a platform put in a response (the `message` of an error body, Twitch's `drop_reason`) is passed on as one line of at most 200 characters (`platformText`): in `details` here and in `detail` on the bot-send results. The viewer send is the exception, see below.

A send to `platform: "all"` reports failures per platform as `error_kind` in a 200 response (ADR-0024).

The viewer send (`POST /api/v1/auth/viewer/chat/send`) classifies by error text only (`classifySendError`), for every platform, and answers 503, not 422, for everything it cannot classify, a platform 4xx included: the platform's status is not known where the response is built, and the browser extension renders any 422 as "streamer offline". Its readable text is `description`; `details` carries the raw error text, platform body included, unbounded by `platformText`.

### Token Management

```bash
# Refresh JWT token
POST /api/v1/auth/refresh
Authorization: Bearer <jwt-token>
→ Returns: { "token": "new-jwt-token" }

# Verify JWT token
POST /api/v1/auth/verify
Body: { "token": "jwt-token" }
→ Returns: { "valid": true, "user_id": "uuid", "expires_at": "..." }

# Logout (invalidate token)
POST /api/v1/auth/logout
Authorization: Bearer <jwt-token>
→ Returns: { "success": true }
```

### User Profile

```bash
# Current user (includes onboarding_completed_at; null = first-run setup guide is shown,
# and tos_accepted; false = the post-login Terms of Service prompt is shown)
GET /api/v1/auth/me
Authorization: Bearer <jwt-token>

# Finish/dismiss the first-run setup guide (true) or re-arm it from Settings (false).
# Rejected with 403 during admin impersonation.
PATCH /api/v1/auth/me/onboarding
Authorization: Bearer <jwt-token>
Body: { "completed": true }
→ Returns: { "onboarding_completed_at": "2026-07-17T12:00:00Z" }

# Accept the current Terms of Service and Privacy Policy (sets users.tos_accepted = TRUE
# and stamps tos_accepted_at). Rejected with 403 during admin impersonation and for
# personal access tokens. There is no API to un-accept. Migration 122 marked every
# existing account as accepted and makes new accounts accept on their first login;
# when the terms change, re-arm the prompt for everyone in the database with
# `UPDATE users SET tos_accepted = FALSE;`.
POST /api/v1/auth/me/tos-acceptance
Authorization: Bearer <jwt-token>
→ Returns: { "tos_accepted": true }

# Delete the account (ADR-0088). Session only: a personal access token is refused (403).
DELETE /api/v1/auth/me
Authorization: Bearer <jwt-token>
→ Returns: { "message": "Account deleted successfully" }
```

### Erasure (ADR-0088)

`DELETE /api/v1/auth/me` runs one transaction (`repository/erasure.go`). It deletes the
`users` row, and the foreign keys take everything keyed to the account or its overlays
with it (`ON DELETE CASCADE`). Where another person's record must survive, the key is
`SET NULL` instead: a ban outlives the admin who issued it (migration 119). The
transaction also erases what has no foreign key to cascade through:

- the user's own viewer identity: every viewer mapped to a platform account the user has
  proven it controls (its login ids, the Twitch, Kick and YouTube accounts it connected,
  the viewer sessions the viewer callback linked to it), with all of that viewer's data
  (see below);
- the overlays' alert history (`alert_events`) and YouTube quota bookkeeping
  (`youtube_quota_audit_log`, `youtube_channel_quota`).

The moderation audit log (`moderation_actions`) is kept: it must survive account
deletion for abuse forensics (ADR-0017). Uploaded media files are removed from the
bucket by media-service's orphan sweep once their `media_objects` rows are gone.

`DELETE /api/v1/auth/viewer/me` erases the signed-in viewer's own data: the `viewers` row
and, through it, every linked platform identity, cosmetics, points balances and ledger,
poll votes, prediction wagers and the viewer Patreon token and subscription, plus every
viewer session (tokens) of those identities and the messages sent through them
(`viewer_message_history`). It also covers a viewer engagement-service created without a
login, for someone who voted, bet or earned points by chat command: viewer login resolves
the same `(platform, platform_user_id)` row. Open polls and predictions are tallied from
the remaining rows. Viewer JWT only (a streamer token is 401); the bearer token is
revoked after the erasure commits, and the `viewer:identity:*` cache is dropped.

```bash
DELETE /api/v1/auth/viewer/me
Authorization: Bearer <viewer-jwt>
→ 200 { "message": "Viewer data deleted" }
```

### Connected platforms (ADR-0090)

Backs the "Connected platforms" card on `/settings`. Both routes are session-only
(a personal access token gets 403); disconnecting is also refused while impersonating.

```bash
# Every platform whose OAuth tokens the account holds: the sign-in platform (users row)
# and each linked one (its token table or mod_oauth_credentials).
GET /api/v1/auth/me/connections
→ Returns: { "connections": [ { "platform": "youtube", "accounts": ["UC…"], "is_login": false } ] }

# Disconnect a linked platform: twitch | youtube | kick | facebook | instagram.
# 409 { "error": "login_platform" } for the platform the account signs in with.
DELETE /api/v1/auth/me/connections/:platform
```

A disconnect deletes, in one transaction, every row the user holds in that platform's
token table and (Twitch, YouTube, Kick) their delegated-moderator credential, and
clears the platform's id on the `users` row (`twitch_id`, `google_id`, `kick_id`) that
linking records, so that platform no longer signs in to the account. It then
revokes the deleted tokens at Twitch, Google or Kick (`oauth/revoke.go`). Revocation is
best effort and never fails the request; Meta has no revoke for the stored Page token.
Facebook and Instagram sources are removed from the user's overlays in the same
transaction, because they cannot run without the token. Twitch, YouTube and Kick
sources stay: Twitch stops receiving chat on the EventSub listener's next sync,
YouTube falls back to InnerTube, Kick subscribes without auth. The sign-in platform's
tokens are deleted only with the account (`DELETE /me`).

Viewer unlink (`DELETE /viewer/linked-platforms/:platform`) also deletes the unlinked
platform's `viewer_sessions` rows, as signing out does, and revokes their tokens with the
viewer OAuth client.

### Viewer Profile

Viewers sign in with a platform account (`/api/v1/auth/viewer/{twitch,youtube,kick}/login`),
not an All-Chat account. Their premium and terms acceptance live on the durable
`viewers` row, which `viewer_sessions.viewer_id` points at.

```bash
# Current viewer session. is_premium is the current viewers.is_premium, not the
# value baked into the viewer JWT at sign-in (FreshViewerPremium re-reads it on every
# /viewer/* request, so an admin grant or a lapse takes effect at once).
# tos_accepted false = the Terms of Service prompt is shown.
GET /api/v1/auth/viewer/me
Authorization: Bearer <viewer-jwt>

# Accept the current Terms of Service and Privacy Policy as a viewer (sets
# viewers.tos_accepted = TRUE and stamps tos_accepted_at). Migration 126 starts every
# viewer at FALSE, existing ones included, so each is asked once; re-arm with
# `UPDATE viewers SET tos_accepted = FALSE;` when the terms change.
POST /api/v1/auth/viewer/me/tos-acceptance
Authorization: Bearer <viewer-jwt>
→ Returns: { "tos_accepted": true }
```

### Admin: viewers (ADR-0034)

```bash
# One row per platform account: viewer sessions full-outer-joined with viewer
# identities, so an identity with no session (a chatter engagement-service created for
# the points economy, or a viewer who logged out) is listed too, with session_id null.
GET /admin/viewers?q=&platform=&is_banned=&is_premium=&limit=&offset=

# Ban, unban and activity act on a session.
GET  /admin/viewers/:session_id/activity
POST /admin/viewers/:session_id/ban        Body: { "reason": "..." }
POST /admin/viewers/:session_id/unban

# Premium acts on the durable viewer (404 when it does not exist). duration_seconds
# is optional and makes the grant time-limited (ADR-0027).
POST /admin/viewers/identities/:viewer_id/premium   Body: { "is_premium": true, "duration_seconds": 2592000 }
```

### Data export (DSGVO Art. 15/20)

```bash
# Everything stored about the streamer account, as one JSON file.
GET /api/v1/auth/me/data-export
Authorization: Bearer <jwt-token>          # session only — a PAT is refused (403)

# Everything stored about the viewer identity in a viewer token.
GET /api/v1/auth/viewer/data-export
Authorization: Bearer <viewer-jwt>
→ 200, Content-Disposition: attachment; filename=allchat-data-export.json
```

The frontend's "Download my data" buttons call these: `/settings` (Data & Privacy
card) and `/settings/viewer` ("Your data" card). Sections are defined in
`handlers/data_export.go`; each is one query whose rows become a JSON list.

Streamer export (`format_version: 2`):

| Key | Contents |
| --- | --- |
| `user` | Profile, platform ids, roles (premium, admin override, beta tester, ambassador, admin), ban status and reason, onboarding date |
| `linked_accounts` | Sign-in grant and every connected platform account (Twitch, YouTube, Kick, TikTok, Facebook, Instagram, Patreon, moderation credentials): account id/name, scopes, expiry |
| `overlays` | Each overlay with its chat sources and settings: config, event settings, alert profiles, goal, list, credit roll, points config, TTS voice |
| `alert_events`, `stream_sessions`, `polls`, `predictions` | Activity on the user's overlays |
| `chat_commands`, `chat_timers`, `chat_bot_settings`, `chat_bot_accounts` | Chat commands and bots (bot login and display name only) |
| `media` | Uploaded files: name, type, size, object key, public URL |
| `api_tokens`, `devices` | Token and paired-device names, scopes, created/last used/expiry/revoked |
| `translations`, `requested_locales` | Strings submitted and languages requested in `/translate` |
| `premium_subscriptions` | Provider, status, tier, amount, period end |
| `ambassador_showcase` | Tagline and homepage consent |
| `moderation_actions` | Actions the user took, and every action on the user's overlays |
| `moderation_delegations` | Moderator grants given and received, including revoked ones |
| `share_requests` | Overlay shares sent and received |
| `impersonations` | When an admin signed in as the user, and which admin |
| `discord_accounts`, `discord_guilds` | Linked Discord identity and connected servers |
| `viewer_sessions`, `messages` | Viewer sessions linked to the account; messages sent through All-Chat (kept 1 h) |
| `viewer_accounts` | The viewer export below, for each viewer identity the user signed in with |

Viewer export: `profile`, `platform_identities`, `sessions`, `cosmetics`, `points`,
`points_transactions`, `poll_votes`, `prediction_entries`, `messages`,
`premium_subscriptions`, `linked_patreon_accounts`.

Deliberate rules:

- **No credentials, ever.** Tokens, token hashes, API keys and signing secrets are
  never selected; tables that hold one are listed column by column. Settings tables
  without one are exported whole-row so new settings appear automatically;
  `TestWholeRowExportTablesHoldNoCredentials` fails if one of them gains a
  credential column.
- **All or nothing.** The export is read in one read-only snapshot with timestamps in
  UTC. A failing section fails the request (500) rather than returning a file that
  silently omits it.
- **Event logs are capped** at their 10,000 most recent rows each (alert events,
  moderation actions, point transactions, votes, prediction entries, messages).
- Bump `exportFormatVersion` when a section is added, removed or reshaped.

### Personal Access Tokens (ADR-0051)

Long-lived bearer credentials for clients that are not a browser — the Stream Deck /
StreamController desktop plugins, a CLI, a phone remote. Presented as
`Authorization: Bearer allchat_pat_<secret>` and resolved by `shared/middleware`
against `api_tokens` (migration 086) instead of being parsed as a JWT.

**The plaintext token is returned exactly once**, by the create call. Only its SHA-256
is stored (`token_hash BYTEA`, the same convention as `invite_token_hash` in migration
080), so it cannot be retrieved, re-shown or recovered afterwards — by anyone, including
us. If it is lost, revoke it and create another.

```bash
# Create a token. The `token` field of this response is the only time the plaintext
# exists outside the client. Scopes are a closed set: chat:write, engagement:write.
# expires_at is optional; omit it (or send null) for "valid until revoked".
POST /api/v1/auth/me/api-tokens
Authorization: Bearer <jwt-token>          # session only — a PAT may not manage PATs
Body: { "name": "Stream Deck (studio PC)",
        "scopes": ["engagement:write"],
        "expires_at": null }
→ 201 { "id": "uuid", "name": "...", "scopes": [...], "created_at": "...",
         "token": "allchat_pat_..." }

# List metadata only — never the token or its hash.
GET /api/v1/auth/me/api-tokens
Authorization: Bearer <jwt-token>
→ 200 { "tokens": [ { "id": "uuid", "name": "...", "scopes": [...],
                      "created_at": "...", "last_used_at": "...",
                      "expires_at": null, "revoked_at": null } ] }

# Revoke. Takes effect within one request (the resolver reads revoked_at live).
DELETE /api/v1/auth/me/api-tokens/:id
Authorization: Bearer <jwt-token>
→ 200 { "token": { "id": "uuid", "revoked_at": "..." } }
```

Things that are deliberate rather than incidental:

- **Authentication only.** A resolved PAT populates the same request identity a session
  JWT does, so every ownership check and premium gate applies unchanged. Scopes narrow
  what a token may do and are enforced *in addition to* those gates — e.g. a PAT with
  `engagement:write` belonging to a non-premium user is still refused by
  `RequirePremium` when it tries to open a poll.
- **Management is session-only.** All three calls above refuse a PAT-authenticated
  request (403), so a leaked token can neither mint more tokens nor revoke the owner's.
  They also refuse an admin impersonation session, which would otherwise be able to
  mint a credential outliving the impersonation.
- **A ban cuts a token off immediately.** The resolver requires `users.is_banned = FALSE`
  on every request — stricter than a session JWT, whose 24 h expiry is its own backstop.
  A PAT has none by default, so without this a banned account would keep acting through a
  pre-ban token indefinitely.
- **Admin routes are session-only**: `AdminOnly()` refuses a PAT even for an admin.
- **Cap**: 20 live tokens per user (revoking one frees a slot).
- Every end-user-facing service wires the resolver at startup
  (`middleware.SetAPITokenResolver`), because api-gateway forwards the client's
  `Authorization` header verbatim and each backend re-validates independently.

### Internal service routes

Registered only when `SERVICE_JWT_SECRET_V1` is set, authenticated with a service JWT
from `engagement-service`, and not proxied by the gateway (pod-to-pod only).

```bash
# Post a message to chat AS the streamer on the given platforms (poll/prediction
# round-start announcements, ADR-0028; chat command replies, ADR-0079). Reuses the
# streamer send path: scope checks, YouTube quota accounting, echo dedup.
POST /internal/chat/announce
Body: { "user_id": "uuid", "message": "...", "platforms": ["twitch"] }
→ 200 { "success": true|false, "results": [{ "platform", "success", "error_kind" }] }

# Clip the streamer's live Twitch stream (chat commands, ADR-0079). Needs a Twitch
# login with clips:edit, granted through the opt-in re-consent with ?actions=clip.
POST /internal/twitch/clip
Body: { "user_id": "uuid" }
→ 200 { "url": "https://clips.twitch.tv/..." }
→ 409/502 { "error_kind": "twitch_not_connected|stream_offline|missing_scope|reauth_required|send_failed" }

# Post a chat-command reply or a timer message AS a bot sender (ADR-0081).
# Sender per platform is resolved per-user: the streamer's own account, their
# custom bot, or the All-Chat Bot — see "Chat bots (ADR-0081)" below.
POST /internal/chat/bot-send
Body: { "user_id": "uuid", "message": "...", "platforms": ["twitch","kick","youtube"],
        "purpose": "command" | "timer" }
→ 200 { "success": true|false,
        "results": [{ "platform", "success", "sender": "allchat_bot"|"custom_bot"|"self",
                      "error_kind", "detail" }] }
# detail: the platform's own explanation when it gave one (Twitch's drop reason,
# or the message of a 401/403), for the streamer.
```

The opt-in Twitch re-consent `GET /api/v1/auth/twitch/moderation/:overlay_id?actions=…`
accepts `delete`, `timeout`, `ban`, `unban`, `engagement`, `modlog`, `clip`
(`clips:edit`) and `ads` (`channel:read:ads`, ad break notices in the monitor), and
always folds in `user:write:chat`. A request carrying `ads` must clear the
`twitch_ad_breaks` feature gate (`RequirePremium`; seeded free by migration 127).
`&return=commands` sends the user back to `/commands` instead of the overlay monitor.

### Chat bots (ADR-0081)

Chat-command replies and timer messages (engagement-service) are sent by a *bot
sender* rather than the streamer's own account. Auth-service stores bot credentials
in `chat_bot_accounts` (migration 115): one row per (owner, platform); a NULL owner
is the global All-Chat Bot, a user owner is that streamer's *custom bot*
(premium, gate `custom_chat_bot`).

Connections:

| Action | Endpoint | Gating |
|---|---|---|
| List my bots + the global ones | `GET /api/v1/auth/chat-bots` | any JWT user |
| Start a bot consent (returns `auth_url`) | `GET /api/v1/auth/{twitch,kick,youtube}/bot-connect?scope=custom` | EarlyAccess + Premium (`custom_chat_bot`) |
| Same, for the global All-Chat Bot | `GET /api/v1/auth/{twitch,youtube}/bot-connect?scope=allchat` | admin only (Kick → 400) |
| Remove my custom bot | `DELETE /api/v1/auth/chat-bots/custom/:platform` | the bot's owner |
| Remove the global bot | `DELETE /api/v1/auth/chat-bots/allchat/:platform` | admin only |

Consent scopes: Twitch `user:bot user:write:chat`, Kick `chat:write user:read`,
YouTube `youtube.force-ssl` (+ identity). The callback stores the credential row and
never logs the bot account in (same pattern as the delegated-moderator consent).
Re-consenting replaces the row. The Twitch re-consent that grants the *broadcaster*
side is the existing moderation re-consent with `actions=bot&return=commands` — the
`bot` action folds in `channel:bot`, the grant a streamer must hold for ANY bot
identity (All-Chat or custom) to send into their chat.

Sender resolution for each bot-send call, per platform, first match wins:

1. The streamer's per-user setting (`chat_bot_settings`, written by
   engagement-service) says `self` → the streamer's own account.
2. The streamer is premium and has a custom row for the platform → their
   custom bot (`custom_bot`).
3. Otherwise the All-Chat Bot (`allchat_bot`): Twitch and YouTube need a global
   row, Kick needs none — its bot is the one configured on our Kick app.

Fallback to self (reported as `sender:"self"`): the streamer lacks the Twitch
`channel:bot` grant, or the needed bot row is missing. Platforms without a
sendable streamer identity are skipped, like `/internal/chat/announce`.

Platform mechanics: a Twitch bot send goes through Helix `chat/messages` with our
**app access token** (client-credentials, cached pre-expiry) and `sender_id` set to
the bot's platform user id. Twitch answers a message it will not deliver (AutoMod,
the channel's chat settings, an unverified sender) with 200 and `is_sent=false`; every
Helix send treats that as a failure with `error_kind` `message_dropped` and logs the
`drop_reason`. Kick: All-Chat Bot posts with the streamer's own Kick
token and `type=bot`; a custom bot posts with the bot account's own token and
`type=user` addressed to the streamer's Kick id, sent as a JSON number. The streamer's Kick token and id
come from the users row for a Kick-login account and from the linked
`kick_oauth_tokens` row (with `chat:write`) for everyone else, the same resolution
the streamer send uses; without one, Kick is skipped. YouTube: `liveChatMessages.insert`
with the bot's own OAuth token (refreshed proactively and rotated back into the
row); timer sends resolve the live chat id **only** from the Redis stream state
(`youtube:stream:state:{channel}`) so an offline channel costs no quota.

Operator prerequisite: an admin must connect the All-Chat Bot accounts for Twitch
and YouTube from `/admin/chat-bots` (Kick's bot is configured on the Kick
developer app instead — no connection step here).

### Health Checks

```bash
# Liveness probe
GET /health/live

# Readiness probe (checks DB + Redis)
GET /health/ready
```

### Metrics

```bash
# Prometheus metrics
GET /metrics
```

Besides the HTTP/OAuth metrics, auth-service owns the platform's user-growth
series:

| Metric | Type | Meaning |
|--------|------|---------|
| `allchat_user_registrations_total{platform}` | counter | New streamer sign-ups |
| `allchat_viewer_registrations_total{platform}` | counter | New viewer sign-ups |
| `allchat_total_users_by_platform{platform}` | gauge | Cumulative sign-ups, seeded from the DB at startup |
| `allchat_active_users{window="24h"\|"7d"\|"30d"}` | gauge | DAU/WAU/MAU of **actual overlay usage** |

`allchat_active_users` is polled from the database by the sampler in `usage/`
(every `USAGE_SAMPLE_INTERVAL_SECONDS`) rather than incremented in-process:
"streamers who used an overlay in the last 24h" is a fleet-wide property of a
window that outlives any pod. The definition of "active" lives in
`repository/usage_repository.go` and is shared with the admin dashboard's
active-user tiles. Graphed by the *All-Chat: User Growth & Actual Usage* dashboard
(provisioned from the GitOps repo, see
`deployments/k8s/monitoring/grafana-dashboards/README.md`); each replica reports
the same fleet-wide value, so queries must use `max(...)`, never `sum(...)`.

---

## OAuth Flow Details

### Twitch OAuth Flow

```
1. User clicks "Login with Twitch" on frontend
   ↓
2. Frontend redirects to: /api/v1/auth/twitch/authorize
   ↓
3. Auth Service redirects to Twitch authorization URL
   ↓
4. User authorizes on Twitch
   ↓
5. Twitch redirects to: /api/v1/auth/twitch/callback?code=abc123
   ↓
6. Auth Service exchanges code for access token
   ↓
7. Auth Service fetches user info from Twitch API
   ↓
8. Auth Service creates/updates user in database
   ↓
9. Auth Service generates JWT token
   ↓
10. Auth Service returns JWT to frontend
```

**Scopes Requested**:
- `user:read:email` - Read user email address

**Token Storage**:
- Access token encrypted and stored in `oauth_tokens` table
- Refresh token encrypted and stored (for token refresh)
- JWT Secret never stored (in-memory only)

### YouTube OAuth Flow

**Scopes Requested**:
- `https://www.googleapis.com/auth/youtube.readonly` - Read YouTube data
- `https://www.googleapis.com/auth/userinfo.profile` - User profile info
- `https://www.googleapis.com/auth/userinfo.email` - User email

**Token Storage**:
- Per-user OAuth tokens stored in `youtube_oauth_tokens` table
- Used by YouTube Listener to poll Live Chat API

---

## JWT Token Format

**Claims**:
```json
{
  "sub": "user-uuid",               // Subject (user ID)
  "username": "viewer123",          // Platform username
  "platform": "twitch",             // OAuth platform
  "platform_user_id": "12345678",   // Platform-specific user ID
  "iat": 1706400000,                // Issued at (Unix timestamp)
  "exp": 1706486400,                // Expires at (Unix + 24 hours)
  "iss": "allchat-auth-service",    // Issuer
  "aud": "allchat-api"              // Audience
}
```

**Example JWT** (for testing):
```
eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1c2VyLWlkIiwidXNlcm5hbWUiOiJ0ZXN0dXNlciIsInBsYXRmb3JtIjoidHdpdGNoIiwiaWF0IjoxNzA2NDAwMDAwLCJleHAiOjE3MDY0ODY0MDB9.signature
```

**Decode** (for debugging):
```bash
# Use jwt.io or jwt-cli
echo "eyJ..." | jwt decode -
```

---

## Testing

```bash
# Run all tests
go test ./... -v

# Run with coverage
go test ./... -cover

# Run specific package tests
go test ./oauth -v
go test ./handlers -v
go test ./repository -v

# Erasure tests (ADR-0088) against a real Postgres with every migration applied
# (CI's integration job does this):
TEST_DATABASE_URL=postgres://allchat:allchat_dev_password@localhost:5432/allchat \
  go test -tags=integration -run TestErase ./repository/
```

The data-export tests apply the full migration set to a fresh database on a
testcontainer, or, without Docker, on any Postgres you point them at (they create
and drop their own database there):

```bash
TEST_DATABASE_URL=postgres://user@localhost:5432/postgres go test ./handlers -run 'DataExport|Delegations|WholeRow'
```

---

## Troubleshooting

### OAuth Callback Fails (Code Exchange Error)

**Symptom**: `GET /oauth/{platform}/callback` returns 500 error

**Common Causes**:
1. **Invalid client secret**: Check `{PLATFORM}_CLIENT_SECRET` env var
2. **Redirect URI mismatch**: Must match exactly in OAuth app settings
3. **Expired authorization code**: Code valid for 30-60 seconds only
4. **Network error**: Cannot reach OAuth provider API

**Solution**:
```bash
# Check logs for specific error
kubectl logs -n allchat deployment/auth-service | grep "OAuth exchange failed"

# Verify credentials
kubectl get deploy auth-service -n allchat \
  -o jsonpath='{range .spec.template.spec.containers[?(@.name=="auth-service")].env[*]}{.name}{"\n"}{end}' \
  | grep CLIENT

# Test OAuth provider reachability
curl https://id.twitch.tv/oauth2/token  # Should return 400 (missing params), not timeout
```

**File**: `oauth/twitch.go:ExchangeCode()`, `oauth/youtube.go:ExchangeCode()`, `oauth/kick.go:ExchangeCode()`

---

### JWT Token Invalid or Expired

**Symptom**: API requests return 401 Unauthorized

**Check token validity**:
```bash
# Decode JWT to check expiry
echo "eyJ..." | jwt decode -

# Verify signature with correct JWT_SECRET
# (must match across all services)
```

**Solutions**:
1. **Token expired**: Use `/api/v1/auth/refresh` to get new token
2. **Wrong JWT_SECRET**: Ensure all services use same secret (Kubernetes Secret)
3. **Token corrupted**: Client must re-login

**File**: `shared/auth/jwt.go:ValidateToken()`

---

### User Not Created in Database

**Symptom**: OAuth succeeds but user not found in database

**Check database**:
```bash
kubectl exec -n allchat allchat-cluster-1 -- psql -U allchat -c "SELECT * FROM users WHERE platform='twitch';"
```

**Solutions**:
1. Check database connection (auth-service logs)
2. Verify migrations applied (`users` table exists)
3. Check OAuth handler creates user: `repository/user_repo.go:CreateOrUpdateUser()`

**File**: `handlers/oauth.go:handleCallback()`, `repository/user_repo.go:CreateOrUpdateUser()`

---

## Batch jobs

The image ships two more binaries next to `auth-service`, each run by a Kubernetes CronJob
in caesar-deployment (`apps/workloads/all-chat/`):

- **`/app/key-rotator`** (`cmd/key-rotator`, `key-rotator-cronjob.yaml`, weekly):
  re-encrypts token columns to the current encryption key.
- **`/app/retention-sweeper`** (`cmd/retention-sweeper`, `retention-sweeper-cronjob.yaml`,
  every 15 minutes, ADR-0089): deletes rows past the retention periods the privacy policy
  promises. It is the only thing that enforces them. Needs only `DATABASE_URL`; opens one
  connection, retrying a failed connect for up to a minute (a fresh pod's IP is not yet in
  the Postgres NetworkPolicy allow-set when it starts); deletes in batches (`--batch-size`,
  default 1000, `--batch-delay-ms`, default 100) with `FOR UPDATE SKIP LOCKED`, so it is
  safe to re-run and to overlap; logs
  `rows_deleted` per table and exits non-zero if any table failed.

  | Table | Deleted when |
  |---|---|
  | `viewer_message_history` | `created_at` more than 1 hour ago |
  | `youtube_quota_audit_log` | `timestamp` more than 30 days ago |
  | `alert_events` | `created_at` more than 30 days ago |
  | `alert_events` | sender listed in `retention_exclusions`, at any age (ADR-0096) |
  | `moderation_actions` | `created_at` more than 90 days ago |
  | `device_link_requests` | expired more than 1 hour ago and never minted a device token |
  | `tiktok_oauth_tokens` | `expiry` more than 7 days ago (legacy table, nothing refreshes it) |
  | `kick_oauth_tokens` | `kick_user_id IS NULL` and `expiry` more than 7 days ago (legacy listener rows nothing refreshes) |
  | `instagram_oauth_tokens` | `expires_at` more than 7 days ago (no refresh grant; NULL never expires) |

  Every other credential table is left alone: an expired access token is still renewable
  while a refresh token works, and those rows are still keyed on. ADR-0089 has the
  per-table reasoning.

  Its tests run the binary against a fully migrated Postgres:
  `TEST_DATABASE_URL=postgres://... go test -tags=integration ./cmd/retention-sweeper/`.

---

## Production Considerations

1. **JWT Secret**: Use strong, random secret (min 32 characters). Store in Kubernetes Secret.
2. **OAuth Credentials**: Store in Kubernetes Secrets (not ConfigMaps or environment variables)
3. **Token Encryption**: AES-256-GCM via `shared/encryption/` (versioned key rotation supported in `shared/encryption/versioned.go`)
4. **Session Storage**: Redis sessions expire after 24 hours (matches JWT expiry)
5. **Rate Limiting**: Consider adding rate limits to OAuth endpoints (prevent abuse)
6. **HTTPS Only**: OAuth callbacks must use HTTPS in production (Twitch/Google requirement)
7. **CORS**: Configure allowed origins (currently allows `*` in dev)

---

## Database Schema

### users Table

```sql
CREATE TABLE users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    username VARCHAR(255) NOT NULL,
    platform VARCHAR(50) NOT NULL,             -- 'twitch', 'youtube', 'kick'
    platform_user_id VARCHAR(255) NOT NULL,    -- Platform-specific user ID
    email VARCHAR(255),
    avatar_url TEXT,
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW(),
    UNIQUE(platform, platform_user_id)
);
```

### oauth_tokens Table

```sql
CREATE TABLE oauth_tokens (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID REFERENCES users(id) ON DELETE CASCADE,
    platform VARCHAR(50) NOT NULL,
    access_token TEXT NOT NULL,            -- Encrypted
    refresh_token TEXT,                    -- Encrypted
    token_type VARCHAR(50) DEFAULT 'Bearer',
    expiry TIMESTAMP,
    scope TEXT,
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW(),
    UNIQUE(user_id, platform)
);
```

---

## Monitoring

### Key Metrics

```promql
# OAuth success rate
rate(auth_oauth_requests_total{result="success"}[5m]) / rate(auth_oauth_requests_total[5m])

# JWT generation rate
rate(auth_jwt_tokens_issued_total[5m])

# OAuth errors
rate(auth_oauth_requests_total{result="error"}[5m])

# Token refresh success rate
rate(auth_token_refresh_total{result="success"}[5m]) / rate(auth_token_refresh_total[5m])
```

### Alerts

**High OAuth Error Rate**:
```yaml
alert: AuthOAuthErrors
expr: rate(auth_oauth_requests_total{result="error"}[5m]) > 0.1
for: 5m
severity: warning
```

**Token Refresh Failures**:
```yaml
alert: AuthTokenRefreshFailed
expr: rate(auth_token_refresh_total{result="error"}[5m]) > 0.05
for: 10m
severity: warning
```

---

## Related Services

- **API Gateway**: Routes OAuth requests to Auth Service
- **YouTube Listener**: Uses stored YouTube OAuth tokens to poll Live Chat API
- **Overlay Manager**: Requires JWT authentication for CRUD operations
- **Token Refresh Service**: Background job to refresh expiring OAuth tokens

---

## Further Reading

- **[05-SECURITY.md](../../docs/architecture/05-SECURITY.md)** - Security architecture, OAuth security
- **[ADR-0005](../../docs/adr/0005-react-nextjs-frontend.md)** - Frontend OAuth integration
- **Twitch OAuth Docs**: https://dev.twitch.tv/docs/authentication/
- **YouTube OAuth Docs**: https://developers.google.com/youtube/v3/guides/auth/server-side-web-apps
- **JWT Best Practices**: https://tools.ietf.org/html/rfc8725

---

## License

Copyright © 2025 All-Chat. All rights reserved.
