# tiktok-signer

Self-hosted TikTok webcast signing service. Replaces **Euler Stream** on the
TikTok signing path — the third-party sign server that capped our concurrent
rooms, paywalled gift enrichment, and sat in the credential path for
authenticated connections (ADR-0052).

## What it does

`tiktok-live-connector` cannot open a TikTok LIVE WebSocket without a signed
`/webcast/im/fetch/` exchange. Where Euler performed that exchange on their
servers, this service does it on ours:

**Signature mode** (`SIGNER_VIEWER_MODE=signature`, the original path):

- a headless Chromium loads a real TikTok page with TikTok's own web SDK
  (`vendor/webmssdk_5.1.3.js`) injected locally,
- the SDK computes `X-Bogus` for the URL we need signed (TikTok's own code, so
  signature churn is mostly survived without changes here),
- the service then executes `/webcast/im/fetch/` itself and returns the
  protobuf body, `Set-Cookie` header and room ID — the exact exchange Euler's
  `/webcast/fetch` returned, which is what the connector expects.

**Page-viewer mode** (`SIGNER_VIEWER_MODE=page`, the post-2026-09-09 path):

- Since 2026-09-09 TikTok gates webcast data on a *browser-grade session*, not
  just a signature (zerodytrash/TikTok-Live-Connector#329): measured the same
  day, the signature mode's fetches receive 200 with an empty body, headless
  or Xvfb browsers receive 403, and the same Chromium on a real display
  receives 200 with the full protobuf. The session, not the signature, is
  what TikTok now judges.
- So in page mode the service *is* a viewer: a non-headless Chromium tab per
  room on the streamer's live page, and the service captures the SDK-signed
  `/webcast/im/fetch/` response the player itself receives, returning the same
  `{fetchResult, fetchResultCookieHeader}` contract the connector expects.
  Tabs stay open between captures (the page keeps the session warm on
  TikTok's side) and are evicted after 5 minutes idle (a once-a-minute
  sweep, so an idle tab does not wait for the next capture).
- Requires a **real rendering stack** — Xvfb was measured insufficient.

> **X-Gnarly is deliberately not attached** (measured 2026-09-15):
> `/webcast/im/fetch/` accepts msToken + X-Bogus and returns 200, while the
> same request carrying the vendored X-Gnarly encoder's output returns 403 —
> TikTok validates that parameter server-side and the encoder has drifted
> from what the live web client computes. The encoder stays vendored behind
> the `attachXGnarly` session option for the day TikTok *requires* the
> parameter; `scripts/verify-gnarly-necessity.mjs` is the harness to
> re-measure with. Until then X-Bogus — computed by TikTok's own SDK — is
> what survives signature churn.

Both vendored files are MIT, from
[carcabot/tiktok-signature](https://github.com/carcabot/tiktok-signature); see
`vendor/PROVENANCE.md`.

## API

| Endpoint | Purpose |
|---|---|
| `POST /v1/sign` | The webcast WebSocket seam. Body `{ roomId, username?, cursor?, cookieHeader? }` — the optional `username` routes the request to a real viewer tab when viewer mode is on. Returns `{ fetchResult (base64 protobuf), fetchResultCookieHeader, fetchResultRoomId? }`. Called by `tiktok-listener`'s `SelfSigner`, and by its pure-node mode as a tab warm: the listener POSTs `{ roomId: 'unused', username }` before attaching the relay for a canary mirror or a premium-fallback promotion — the viewer-path capture registers the target room's tab, the response body is discarded. |
| `POST /v1/sign-url` | The generic HTTP URL seam (gift list). Body `{ url, method? }`, `webcast.tiktok.com` URLs only. Returns `{ response: { signedUrl, userAgent } }`. |
| `GET /v1/identity` | The stable browser identity (User-Agent, platform, screen). The listener pins its connector device presets to this so the fetch and the WebSocket handshake describe the same browser. Under viewer mode this is the viewer identity (Linux Chrome/144) — the browser that captured the session. |
| `GET /v1/session` | Warm WS session lease (pure-Node transport):  the warm classic room's webcast push WS URL + freshly re-read cookie jar, `{ wsUrl, cookieHeader, roomId, room, userAgent, proxyHost, capturedAt }`. The optional `?consumer=` key (the listener's pod name) assigns that consumer its own warm room, so listener pods stop sharing one session's ~15/hour TikTok connect-flag budget: the consumer's current room is preferred, then rooms no consumer holds, then the least-shared ones. It is a preference, not a restriction — a consumer whose room stops serving falls through to the rest and is re-pinned to whatever served, reported in `room`. Without the key the caller gets the first servable room, as before. The listener consumes this in `pure-node` signer mode (`TIKTOK_SIGNER_MODE=pure-node`, `src/sign/pure-node.ts`): it synthesizes the connector's initial fetch result — forwarding the wsUrl's recorded identity params (handshake-load-bearing), cursor `0`, the cookie jar — and enters the target room cross-room. No capture cadence — a capture runs only on request (TikTok request-budget discipline). Flow: the consumer's OWN room serving a non-empty `wsUrl` is returned at once; a servable room belonging to ANOTHER consumer is only remembered, so the capture phase gets its chance to grow this consumer a session first. Then warm rooms are liveness-checked (`user.status === 2`; a probe error fails open) and the first tab-less, live, breaker-eligible room is cold-captured — an offline warm room is skipped in milliseconds instead of burning its ~90s capture timeout; if no capture succeeded, the remembered session is shared after all (more pods than warm sessions are rationed, not refused) and the recovery pass is skipped so a tab serving its own consumer is never closed; otherwise a recovery pass closes unservable tabs (skipping rooms with live relay subscribers) and cold-captures exactly the freed rooms, and failing that a retryable 503 `no_warm_session`. Concurrent lease requests share one resolution (no two cold captures of the same room), and liveness answers are cached for 60s. |
| `GET /v1/stream/:username` | Relay SSE stream of the room's viewer-tab WS frames — opaque base64 `PushFrame`s the listener decodes with its own connector schemas; heartbeat comment every 15s, `state` events (`capture`/`open`/`ws_closed`/`recapture`) alongside `frame` events. Rooms must be in `SIGNER_RELAY_CANARY_ROOMS`, or any warm-tab room when `SIGNER_RELAY_FALLBACK=on` (ADR-0064); 404 otherwise. Requires the room to have a warm tab (run a `/v1/sign` capture first). |
| `GET /health/live` | Liveness. |

All endpoints speak JSON. Auth: `Authorization: Bearer $SIGNER_AUTH_TOKEN`
when the token is set; none when it is empty (cluster-internal deployment
behind the default-deny NetworkPolicy).

## Environment

| Variable | Default | Description |
|---|---|---|
| `PORT` | `8092` | HTTP port. |
| `SIGNER_AUTH_TOKEN` | empty | Bearer token clients must present. |
| `SIGNER_VIEWER_MODE` | `signature` | `signature` (X-Bogus fetch path) or `page` (real viewer tabs; see "What it does"). |
| `SIGNER_DISPLAY` | empty | X display the viewer browser renders on (e.g. `:0`). Page-viewer mode requires a real display stack. |
| `SIGNER_USER_DATA_DIR` | `/tmp/tiktok-signer-profile` | Writable browser profile dir (emptyDir in k8s). |
| `PUPPETEER_EXECUTABLE_PATH` | puppeteer default | Chromium path (set to `/usr/bin/chromium` in the image). |
| `SIGNER_WEBSHARE_TOKEN` | empty | Webshare API token: the proxy list is fetched from the API at startup and refreshed hourly, so dashboard-side rotations propagate without touching the cluster. **Preferred** over the static list. |
| `SIGNER_PROXY_HOSTS` | empty | Static comma-separated residential proxy list (`host:port,...`) for the viewer lanes, used when no webshare token is set. One browser per proxy, rooms pinned to their lane, failing lanes benched for a cooldown. **Required for page mode in production**: TikTok gates the chat bootstrap on IP reputation; the datacenter IP never receives im/fetch. |
| `SIGNER_PROXY_HOST` | empty | Singular proxy for the signature session (X-Bogus fetch path). |
| `SIGNER_RELAY_CANARY_ROOMS` | empty | Comma-separated room list whose viewer tabs can be relayed via `GET /v1/stream/:username` (the transport canary, ADR-0064). Empty disables the endpoint entirely. Canary rooms capture on their own browser profiles (see `SIGNER_CANARY_PROFILE`): a flag TikTok earned on a primary jar cannot blind the canary. |
| `SIGNER_RELAY_FALLBACK` | `off` | `on` opens `GET /v1/stream/:username` to any room with a warm tab, not just the canary set — the listener's premium-fallback tier (ADR-0064) promotes rooms onto the relay after their primary WS exhausts flap retries. The canary set stays the read-only mirror cohort. |
| `SIGNER_WARM_ROOMS` | empty | Comma-separated classic rooms (lowercased) whose captured WS sessions `GET /v1/session` leases; empty disables the endpoint. **Seed list**: with `SIGNER_WARM_AUTOCURATE=on` the curator adds capture-verified rooms on its own when live coverage drops (see that row); without it this list is the whole truth and must list classic, verified-live rooms only — only classic rooms emit the harvestable im/fetch (the page variant is per-room; the curator's capture IS the classic-ness test). Warm tabs are pinned against idle eviction, and the capture breaker paces a dead or live_new room's retries. A room listed both here and in `SIGNER_RELAY_CANARY_ROOMS` is a misconfiguration whose canary jar would be leased as the primary session — the service refuses to start. |
| `SIGNER_WARM_AUTOCURATE` | `off` | `on` runs the warm-room auto-curator (`src/signing/warm-curator.ts`): every 30 min it probes tab-less warm rooms' liveness (api-live user route, fail-open); when live coverage (warm tabs + live rooms) falls below 2 it runs ONE discovery pass on the public live feed (a pool-lane page, same UA and blocking as a capture except fonts: the feed renders no room links without them), filters candidates (never canary, never listed, 6h cooldown after a failed verification), liveness-checks them, and capture-verifies at most 2 — a passing capture both proves the room classic and leaves it warm. Any 403 (discovery or capture) benches all acquisition for an hour — the manual budget rule, encoded. The curator only ever ADDS rooms; removal stays a human call (breaker + `TikTokPureNodeNoWarmSession` alert cover failing rooms). Restart re-seeds from `SIGNER_WARM_ROOMS` and re-curates within minutes. A `no_warm_session` lease also nudges an immediate tick (at most every 5 min; ticks never overlap), and a cycle that acquires nothing logs why (`discovery returned no rooms` / `found no eligible candidate`). |
| `SIGNER_TAB_RECYCLE_HOURS` | `6` | Age limit for pinned warm tabs (`src/signing/tab-recycler.ts`). A live room's page grows for as long as it stays open (about 1.2 GB per renderer after 25 h, measured 2026-10-11), and pinned tabs never idle-evict, so without a limit the pod is eventually OOM-killed and every warm session goes with it. Every 30 min the recycler re-captures the oldest over-age room on a fresh page and closes the old page only once the new one serves; at most one capture per tick, live rooms only (an offline room keeps its tab, the only session it has), rooms with relay subscribers skipped, a failed room retried after a full age window, any 403 benches it for an hour. A fresh page that opens no webcast socket is discarded and the old tab kept. `0` disables. |
| `SIGNER_CANARY_PROFILE` | `$SIGNER_USER_DATA_DIR-viewer-canary` | Profile directory base for canary lanes; the primary lanes use `$SIGNER_USER_DATA_DIR-viewer`. Each proxy hosts one primary and one canary browser, launched lazily, so isolation costs a second browser only while canary rooms are actually captured. |

### Identity invariant

One module (`src/signing/identity.ts`) defines the two identities the
service presents: `SIGNING_IDENTITY` (Safari/macOS, the X-Bogus signing
session) and `VIEWER_IDENTITY` (Linux Chrome/144, the page captures and WS
sessions). TikTok silently empty-200s any request whose User-Agent
disagrees with the URL's self-describing params — measured 2026-09-18, both
a version drift and a platform swap are rejected — so `imFetchParams`
derives `browser_platform`/`browser_version`/`os`/`screen_*` from the
identity it is handed (never hardcoded), the signing session pins its page
UA, viewport and `navigator.platform` to it, and `/v1/identity` reports it
for the listener to pin its connector presets to.

`capturedAt` on a session lease stamps the capture of the served `wsUrl`
(a kept wsUrl keeps its original stamp), so it reports the URL's true age.
A warm tab serves the same URL and stamp for hours, so a consumer must not
key its lease reuse window on it: every lease would be stale on arrival. The
listener's `pure-node` signer (`TIKTOK_SIGNER_MODE=pure-node`) counts its
10-minute reuse window from its own fetch instead.


## Scripts

| Script | Purpose |
|---|---|
| `scripts/smoke-sign-direct.mjs` | Drive the signing session directly and print a signed URL. First-run sanity check on a new host. |
| `scripts/smoke-roomid.mjs <username>` | Resolve a room ID through the connector's direct (Euler-free) routes. |
| `scripts/find-live-room.mjs` | Scan known accounts for a room that is LIVE right now, for end-to-end smokes. |
| `scripts/check-live-status.mjs` | Scrape a profile page for `liveRoomStatus`. |
| `scripts/verify-gnarly-necessity.mjs` | The 403-vs-200 bisect: re-run before ever enabling `attachXGnarly`. |

## Operation

- **Single replica.** One browser session, one sequential sign queue. The
  browser refreshes itself after 500 signatures or 30 minutes, whichever first.
- **Watch the listener's metrics**, not this service's logs:
  `tiktok_sign_attempts_total{signer="self",...}` and
  `tiktok_sign_duration_seconds` already exist (ADR-0052) and are labelled by
  outcome, reason and load-bearing.
- **Signatures stop working?** Pull the latest `javascript/webmssdk_*.js` and
  `xgnarly.mjs` from upstream carcabot/tiktok-signature (MIT), update
  `vendor/PROVENANCE.md` with the commit, redeploy. That is the break-fix
  cycle ADR-0052 warned about — it is ours now.
- **Rate limited by TikTok (429 on /v1/sign)?** Add a residential proxy.

### Pinned Chromium (image reproducibility)

The Dockerfile pins the image end to end: the base images by digest and
Chromium as a fixed version downloaded from snapshot.debian.org, not from
the apt archives. TikTok's session gate scores the browser fingerprint, so a
rebuilt Chromium can take every warm capture down while the source is
unchanged — rebuilding this image is a fingerprint-relevant event, not a
routine bump. (Caveat from 2026-11-20: the warm-capture outage that day,
ALERT-78a0f8c9fcd57179, turned out NOT to be a rebuild — byte-level diffing
of the rolled-out image against its predecessor showed identical Chromium,
libraries and packages, and the failure points to direct-egress IP gating.
The pin exists so the fingerprint can never drift silently, not because that
outage was one.)

**Bumping the pinned Chromium** (deliberate decision only, since the browser
decodes untrusted input and the pin freezes its security updates):

1. Pick the version and confirm it exists on snapshot.debian.org:
   `curl -s "http://snapshot.debian.org/mr/binary/chromium/"` for `*~deb12u1`
   versions, then check the pool listing under the timestamp, e.g.
   `http://snapshot.debian.org/archive/debian-security/<TS>/pool/updates/main/c/chromium/`.
2. Update `SNAPSHOT_TS` and `SNAPSHOT_CHROMIUM_VERSION` in the Dockerfile,
   keeping the comment that names the capture evidence for the choice.
3. Rebuild the image and run one lab capture (~5 s when healthy, see
   `scripts/find-live-room.mjs`) before it reaches production: the capture,
   not the version number, is the test that the new browser passes the gate.
4. Keep the browser in step with `VIEWER_IDENTITY` in
   `src/signing/identity.ts`: TikTok rejects requests whose User-Agent
   version disagrees with the browser (see "Identity invariant"), so a major
   browser bump means a major `VIEWER_IDENTITY` bump and a re-check of the
   listener's pinned connector presets.


## Rollout (ADR-0052 lever 2)

1. Deploy this service. Listener keeps `TIKTOK_SIGNER_MODE=euler` (default).
2. Set `TIKTOK_SIGNER_MODE=shadow`: Euler still signs live connections; ours
   runs in parallel and its success rate is measured. Watch
   `tiktok_sign_attempts_total{signer="self"}`.
3. On a healthy rate, set `TIKTOK_SIGNER_MODE=self` (Euler stays as fallback
   via `TIKTOK_SELF_SIGN_FALLBACK=true`, the default).
4. Finally set `TIKTOK_SELF_SIGN_FALLBACK=false`. That is what retires Euler.

## Capture breaker and canary (ADR-0064)

- **Per-room capture breaker**: 3 consecutive `/v1/sign` viewer-capture
  failures for a room trip a breaker that fast-fails further captures with
  502 `viewer_capture_refused` (measured 2026-09-16: capture failures are
  room-correlated — gated rooms fail on every lane while healthy rooms
  capture first-attempt on the same lanes, so the breaker is per room, not
  per lane). Cooldown escalates 5 min → 10 → 20 → ... capped at 60 min; a
  success resets it. Metrics: `signer_capture_breaker_trips_total`,
* **Canary relay**: with `SIGNER_RELAY_CANARY_ROOMS` set, the listener
  (`TIKTOK_CANARY_ROOMS` on its side) mirrors a canary room's primary WS
  against `GET /v1/stream/:username` and fires
  `tiktok_canary_divergences_total{kind=...}` on divergence
  (`stalled` / `method_set` / `frame_rate` / `decode_failure_rate`).
  The canary is never load-bearing: divergence only logs and counts.
* **Premium fallback tier (ADR-0064)**: with `SIGNER_RELAY_FALLBACK=on`,
  the same relay endpoint serves any warm-tab room, and the listener
  (`TIKTOK_PREMIUM_FALLBACK=on` on its side) promotes premium rooms onto
  it after flap exhaustion — there the relay frames are the *delivered*
  stream, not a mirror. `signer_capture_breaker_*` gates the captures that
  warm the tabs; a capture-refused room cannot be promoted until the
  breaker's cooldown passes.

`TIKTOK_EXTENDED_GIFT_INFO` defaults on under `self` — the gift list request is
signed through `/v1/sign-url`, so it stops hitting the Euler paywall.
