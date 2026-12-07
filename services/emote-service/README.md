# Emote Service

**Version**: 1.0.0
**Port**: 8083
**Status**: ✅ Production Ready

## Overview

The Emote Service fetches and caches third-party emotes from multiple providers (7TV, BTTV, FFZ) to enrich chat messages with emote metadata and image URLs.

### Features

- ✅ **Multi-Provider Support**: Twitch, 7TV, BTTV (BetterTTV), FFZ (FrankerFaceZ)
- ✅ **Twitch Global Emotes**: Cross-platform support for Twitch global emotes (PogChamp, Kappa, etc.)
- ✅ **Redis Caching**: 1-hour TTL for channel emotes, 30-day TTL for Twitch global emotes
- ✅ **Graceful Degradation**: Continues if one provider fails
- ✅ **Health Checks**: Kubernetes-ready liveness/readiness probes
- ✅ **Structured Logging**: JSON logs with request/response details
- ✅ **Graceful Shutdown**: 25-second timeout for in-flight requests
- ✅ **Input Validation & Throttling**: Channel identifiers are sanitized and requests are rate limited

## API Endpoints

### Emote Endpoints

#### GET `/emotes/channel/:channel?platform=<platform>&user_id=<user_id>`
**Description**: Fetch all emotes for a channel from all providers (aggregated). For non-Twitch platforms (YouTube, Kick, TikTok), automatically includes Twitch global emotes to enable cross-platform emote usage.

**Query Parameters**:
- `platform` (optional): Platform name (twitch, youtube, kick, tiktok). When set to non-Twitch platform, Twitch global emotes are included.
- `user_id` (optional): the chatter's id, to add their 7TV personal emote set (the set with the PERSONAL flag; not the set active in the chatter's own channel). The channel's 7TV set comes from the same cache entry as a request without `user_id`; only the personal set is looked up, in parallel, and cached per chatter (`7tv:user:{platform}:{user_id}`). A failed chatter lookup still returns the channel's emotes (ADR-0095).

**Example**:
```bash
# Twitch channel (standard emotes)
curl http://localhost:8083/emotes/channel/xqc

# YouTube channel (includes Twitch global emotes like Kappa, PogChamp)
curl "http://localhost:8083/emotes/channel/somechannel?platform=youtube"

# With the chatter's 7TV personal emotes
curl "http://localhost:8083/emotes/channel/xqc?platform=twitch&user_id=123456"
```

**Response**:
```json
{
  "channel": "xqc",
  "emotes": [
    {
      "code": "xqcL",
      "url": "https://cdn.7tv.app/emote/60ae7316f7c927fad14e6ca2/1x.webp",
      "provider": "7tv",
      "channel": "xqc"
    },
    {
      "code": "xqcT",
      "url": "https://cdn.betterttv.net/emote/5e4b3e186b9f0f6c6d3b9e3a/1x",
      "provider": "bttv",
      "channel": "xqc"
    },
    {
      "code": "WideHard",
      "url": "https://cdn.frankerfacez.com/emote/246878/1",
      "provider": "ffz",
      "channel": "xqc"
    }
  ]
}
```

A 7TV emote with the `ZeroWidth` flag (overlay emotes meant to sit on top of the
previous emote) also carries `"zero_width": true`. The field is omitted for every
other emote.

#### GET `/emotes/7tv/:channel`
**Description**: Fetch 7TV emotes only (includes channel-specific emotes + global emotes)

**Note**: For channels, this returns both the channel's personal emote set and 7TV's global emotes. For the special channel "global", only global emotes are returned.

**Example**:
```bash
curl http://localhost:8083/emotes/7tv/xqc
```

#### GET `/emotes/bttv/:channel`
**Description**: Fetch BTTV emotes only (includes channel + shared emotes)

**Example**:
```bash
curl http://localhost:8083/emotes/bttv/shroud
```

#### GET `/emotes/ffz/:channel`
**Description**: Fetch FFZ emotes only (all emote sets)

**Example**:
```bash
curl http://localhost:8083/emotes/ffz/lirik
```

### Health Endpoints

#### GET `/health/live`
**Description**: Liveness probe (always returns 200 if service is running)

**Response**:
```json
{"status": "alive"}
```

#### GET `/health/ready`
**Description**: Readiness probe (checks Redis connection)

**Response** (healthy):
```json
{"status": "ready"}
```

**Response** (unhealthy):
```json
{
  "status": "not ready",
  "error": "redis connection failed"
}
```

## Configuration

### Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `PORT` | `8083` | HTTP server port |
| `LOG_LEVEL` | `info` | Log level (debug, info, warn, error) |
| `REDIS_HOST` | `localhost` | Redis host (used for caching **and** the distributed rate limiter) |
| `REDIS_PORT` | `6379` | Redis port |
| `RATE_LIMIT_REQUESTS` | `60` | Requests allowed per window for a single IP/API key |
| `RATE_LIMIT_WINDOW_SECONDS` | `60` | Window size used by the limiter |
| `EMOTE_SERVICE_API_KEY` | _empty_ | Optional shared secret; when set, clients must send it via the `X-API-Key` header |
| `TWITCH_CLIENT_ID` | _required_ | Twitch application client ID used for Helix lookups |
| `TWITCH_CLIENT_SECRET` | _required_ | Twitch application client secret used to mint app tokens |

### Rate Limiting & Authentication

- **Limiter defaults**: 60 requests per 60 seconds per identifier.
  - If the `X-API-Key` header is provided, the limiter buckets requests by that token.
  - Otherwise, the caller's IP address is used.
- **Redis-backed limiter**: The throttling state lives in Redis so multiple pods share the same counters and can scale horizontally without double-counting requests.
  - Fixed window: each bucket is one counter key (`rate:ip:<ip>` or `rate:api:<key>`). `INCR` and `EXPIRE NX` run in one `MULTI`/`EXEC`, so the key always carries the window as its TTL and Redis deletes it when the window ends. This is what keeps the privacy policy's promise that the full IP lives only as a short counter key. `EXPIRE NX` needs Redis 7.0 or newer.
- **HTTP 429**: Clients receive `Retry-After` metadata when throttled.
- **API keys**: When `EMOTE_SERVICE_API_KEY` is set, every request must include `X-API-Key: <value>`.
  - Keys are validated before the handlers run, and unauthorized requests receive `401` responses.

Example request with auth:

```bash
curl \
  -H "X-API-Key: $EMOTE_SERVICE_API_KEY" \
  http://localhost:8083/emotes/channel/xqc
```

### Cache Configuration

- **TTL**:
  - Channel emotes: 1 hour (emotes change occasionally)
  - Twitch global emotes: 30 days (rarely change, preloaded on startup)
- **Key Format**: `emotes:v2:{provider}:{channel}`
- **Strategy**: Cache-aside (check cache first, fetch on miss, then store)
- **Preloading**: Twitch global emotes are fetched and cached on service startup

## Cross-Platform Twitch Emote Support

The emote service enables users on **YouTube, Kick, and TikTok** to use Twitch's global emotes (e.g., `Kappa`, `PogChamp`, `LUL`) in their chat messages. This feature provides a familiar emote experience across all streaming platforms.

### How It Works

1. **Preloading**: On startup, the service fetches all Twitch global emotes and caches them for 30 days.
2. **Platform Detection**: When the message processor requests emotes with `?platform=youtube` (or kick/tiktok), the service automatically includes Twitch global emotes.
3. **No Duplication**: For Twitch channels, global emotes are included only once (not fetched twice).
4. **Global Twitch emotes for everyone**: The Twitch **global** set is always included for non-Twitch platforms (channel/subscription emotes still require the viewer's own Twitch entitlements).
5. **Twitch-keyed providers via the linked account**: BTTV, FFZ, and Twitch channel emotes are keyed by *Twitch* identity, so a platform channel id (e.g. a YouTube channel id) can't resolve them. For a non-Twitch platform the service uses the overlay's linked `twitch_channel` hint to fetch those providers; when there is no linked Twitch account it fetches the provider's **global set** instead — channel emotes are unavailable, but global ones (BTTV's `:tf:`, FFZ's `BeanieHipster`) apply everywhere. (7TV, being multi-platform, is resolved via its own platform connections.) Additionally, every provider (7TV, BTTV, FFZ) always merges its global set into channel results, so global emotes render in every channel, including Twitch channels without that provider account.

### Example Flow

```
YouTube Viewer (overlay linked to twitch.tv/BLVTumi): "amazing Kappa PogChamp"
                        ↓
Message Processor: GET /emotes/channel/UC...ytChannelId?platform=youtube&twitch_channel=BLVTumi
                        ↓
Emote Service Returns:
  - 7TV emotes           (resolved via the YouTube platform connection / linked Twitch)
  - BTTV + FFZ emotes    (resolved via the linked twitch_channel BLVTumi; provider globals if unlinked)
  - Twitch global emotes (Kappa, PogChamp, etc.)
                        ↓
Message displayed with all emote images rendered
```

### Benefits

- **Unified Experience**: Users can use familiar Twitch emotes on any platform
- **No API Overhead**: Twitch global emotes cached for 30 days (only ~300 emotes)
- **Automatic Updates**: Cache refreshes when emotes expire or service restarts
- **Fair Usage**: Only free global emotes are included (respects Twitch's paid subscription model)

## Observability

**`emote_api_calls_total{service, provider, result}`** counts upstream provider calls. The
`result` label distinguishes three outcomes — do **not** read `not_found` as a failure:

- `success` — emotes returned.
- `not_found` — a nonexistent Twitch channel (the Twitch user lookup is the one
  path that still surfaces a 404; BTTV/FFZ/7TV fall back to their global sets).
  A high `not_found` rate is expected and benign. It scales with lookup volume
  (unique channels/users), not with provider health.
- `error` — a real failure (5xx, timeout, network). This is the only label worth alerting on.

(Before this split, 404s were counted as `error`, which made a healthy service look like it was
failing during a busy multistream — see the 2026-07-17 message-processor lag investigation.)

## Development

### Prerequisites

- Go 1.24+
- Redis 7+
- Make (optional, for convenience)

### Setup

```bash
# Clone repository
cd services/emote-service

# Download dependencies
go mod download

# Run tests
go test ./... -v -cover

# Run locally
export REDIS_HOST=localhost
export REDIS_PORT=6379
go run ./cmd/
```

### Running Tests

```bash
# All tests
go test ./... -v

# With coverage
go test ./... -cover

# Specific package
go test ./clients -v
go test ./handlers -v
go test ./cache -v
go test ./models -v
```

### Test Coverage

```
cache:    81.8% coverage | 10 tests
clients:  91.8% coverage | 24 tests
handlers: 60.0% coverage | 8 tests
models:  100.0% coverage | 20 tests
━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
TOTAL:   81.8% coverage | 62 tests
```

## Docker

### Build

```bash
# Build from project root
docker build -f services/emote-service/Dockerfile -t allchat/emote-service:latest .
```

### Run

```bash
# Run standalone
docker run -d \
  --name emote-service \
  -p 8083:8083 \
  -e REDIS_HOST=redis \
  -e REDIS_PORT=6379 \
  allchat/emote-service:latest

# Or with docker-compose
cd deployments
docker-compose up -d emote-service
```

### Docker Compose

```yaml
emote-service:
  build:
    context: ../
    dockerfile: services/emote-service/Dockerfile
  container_name: allchat-emote
  environment:
    PORT: "8083"
    LOG_LEVEL: "info"
    REDIS_HOST: redis
    REDIS_PORT: "6379"
  ports:
    - "8083:8083"
  depends_on:
    redis:
      condition: service_healthy
  restart: unless-stopped
```

## Architecture

### Directory Structure

```
services/emote-service/
├── cmd/
│   └── main.go              # Application entry point
├── handlers/
│   ├── emote.go             # Emote HTTP handlers
│   ├── emote_test.go        # Handler tests
│   └── health.go            # Health check handlers
├── clients/
│   ├── client.go            # EmoteClient interface
│   ├── seventv.go           # 7TV API client
│   ├── seventv_test.go
│   ├── bttv.go              # BTTV API client
│   ├── bttv_test.go
│   ├── ffz.go               # FFZ API client
│   └── ffz_test.go
├── cache/
│   ├── emote_cache.go       # Redis caching layer
│   └── emote_cache_test.go
├── models/
│   ├── emote.go             # Emote domain models
│   └── emote_test.go
├── go.mod
├── go.sum
├── Dockerfile
└── README.md
```

### Request Flow

```
1. HTTP Request → Handler
2. Handler → Cache.Get(provider, channel)
3. If cache HIT → Return cached emotes
4. If cache MISS:
   a. Handler → Client.FetchEmotes(channel)
   b. Client → External API (7TV/BTTV/FFZ)
   c. Handler → Cache.Set(provider, channel, emotes)
   d. Return emotes
```

### Caching Strategy

```mermaid
graph LR
    A[Request] --> B{Cache Hit?}
    B -->|Yes| C[Return Cached]
    B -->|No| D[Fetch from API]
    D --> E[Store in Cache]
    E --> F[Return Fresh Data]
```

## External APIs

### 7TV API

- **Endpoint**: `GET https://7tv.io/v3/users/twitch/{channel}` (channel emotes) + `GET https://7tv.io/v3/emote-sets/global` (global emotes)
- **Rate Limit**: ~10 req/s
- **Response**: Emote sets with metadata (channel emotes are merged with global emotes)
- **Docs**: https://7tv.io/docs

### BTTV API

- **Endpoints**: `GET https://api.betterttv.net/3/cached/users/twitch/{channel}` (channel + shared emotes) + `GET https://api.betterttv.net/3/cached/emotes/global` (global emotes, always merged in)
- **Rate Limit**: ~20 req/s
- **Response**: Channel emotes + shared emotes, merged with global emotes
- **Docs**: https://betterttv.com/developers

### FFZ API

- **Endpoints**: `GET https://api.frankerfacez.com/v1/room/{channel}` (room emote sets) + `GET https://api.frankerfacez.com/v1/set/global` (global emotes, always merged in)
- **Rate Limit**: ~10 req/s
- **Response**: Multiple emote sets, merged with global emotes
- **Docs**: https://www.frankerfacez.com/developers

## Monitoring

### Metrics

The service exposes the following observability endpoints:

- `GET /health/live` - Liveness probe (200 if running)
- `GET /health/ready` - Readiness probe (checks Redis)

### Logs

All logs are structured JSON with the following fields:

```json
{
  "level": "info",
  "ts": "2025-11-12T22:30:50.278Z",
  "caller": "handlers/emote.go:45",
  "msg": "Fetching emotes for channel",
  "service": "emote-service",
  "channel": "xqc",
  "provider": "7tv"
}
```

### Kubernetes Deployment

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: emote-service
spec:
  replicas: 3
  template:
    spec:
      containers:
      - name: emote-service
        image: allchat/emote-service:latest
        ports:
        - containerPort: 8083
        livenessProbe:
          httpGet:
            path: /health/live
            port: 8083
          initialDelaySeconds: 5
          periodSeconds: 10
        readinessProbe:
          httpGet:
            path: /health/ready
            port: 8083
          initialDelaySeconds: 5
          periodSeconds: 5
```

## Troubleshooting

### Common Issues

**1. Connection Refused**
```bash
# Check if Redis is running
docker ps | grep redis
redis-cli ping

# Check service logs
docker logs allchat-emote
```

**2. Empty Emote Lists**
```bash
# Check external API connectivity
curl https://7tv.io/v3/users/twitch/xqc
curl https://api.betterttv.net/3/cached/users/twitch/xqc
curl https://api.frankerfacez.com/v1/room/xqc

# Check cache
redis-cli
> KEYS emotes:*
> GET emotes:7tv:xqc
```

**3. Slow Responses**
```bash
# Check cache hit rate in logs
grep "Cache hit" /var/log/emote-service.log | wc -l
grep "Cache miss" /var/log/emote-service.log | wc -l

# Check Redis latency
redis-cli --latency

# Monitor external API response times
curl -w "@curl-format.txt" https://7tv.io/v3/users/twitch/xqc
```

## Performance

### Benchmarks

- **Cache Hit**: < 10ms p95
- **Cache Miss (7TV)**: < 500ms p95
- **Cache Miss (BTTV)**: < 400ms p95
- **Cache Miss (FFZ)**: < 600ms p95
- **Aggregated Endpoint**: < 2s p95 (first request), < 10ms p95 (cached)

### Scaling

- **Vertical**: Handles 1000+ req/s per instance
- **Horizontal**: Stateless, scales linearly with Redis as bottleneck
- **Recommended**: 3+ replicas for high availability

## License

Part of the All-Chat project. See main repository for license details.

## Related Services

- [Auth Service](../auth-service/README.md) - Twitch OAuth & JWT
- [Overlay Manager](../overlay-manager/README.md) - Overlay CRUD & configuration
- [API Gateway](../api-gateway/README.md) - HTTP proxy & WebSocket hub (Phase 2)
- [Message Processor](../message-processor/README.md) - Message normalization (Phase 3)
