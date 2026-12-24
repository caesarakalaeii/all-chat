// This file is part of All-Chat.
// Copyright (C) 2026 caesarakalaeii
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program. If not, see <https://www.gnu.org/licenses/>.

// Command engagement-service owns All-Chat polls, predictions, and the per-overlay
// viewer points economy (issue #523). Participation is universal: viewers vote and
// wager via native chat commands (resolved through the durable engagement:commands
// stream), via the authenticated web page, or via the extension — no install
// required. Aggregate poll/prediction state is broadcast to overlays; private
// balances are pull-only (the WS is broadcast-per-overlay).
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	sharedAuth "github.com/caesar/all-chat/shared/auth"
	"github.com/caesar/all-chat/shared/database"
	"github.com/caesar/all-chat/shared/featuregates"
	"github.com/caesar/all-chat/shared/logger"
	"github.com/caesar/all-chat/shared/middleware"
	"github.com/caesar/all-chat/shared/ratelimit"
	"github.com/caesar/all-chat/shared/retention"

	"github.com/caesar/all-chat/services/engagement-service/announcer"
	"github.com/caesar/all-chat/services/engagement-service/consumer"
	"github.com/caesar/all-chat/services/engagement-service/handler"
	"github.com/caesar/all-chat/services/engagement-service/publisher"
	"github.com/caesar/all-chat/services/engagement-service/repository"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

func main() {
	log := logger.NewLogger("engagement-service", getEnv("LOG_LEVEL", "info"))
	defer log.Sync()
	middleware.SetLogger(log)
	log.Info("Starting Engagement Service", zap.String("version", getEnv("APP_VERSION", "0.1.0")))

	cfg := loadConfig()
	if cfg.DatabasePassword == "" {
		log.Fatal("DATABASE_PASSWORD must be set")
	}

	keyChain, err := sharedAuth.NewKeyChainFromEnv("JWT_SECRET")
	if err != nil {
		log.Fatal("JWT key chain init failed (JWT_SECRET_V1 must be set)", zap.Error(err))
	}

	// Bound server-side query time and lock waits on THIS service's pool so a runaway
	// query or a contended row lock (Wager's SELECT … FOR UPDATE) fails fast instead
	// of pinning a connection and serializing a consumer batch (M6). pgx forwards
	// unrecognized DSN query params as startup runtime params, so these apply per
	// session — scoped to engagement-service, not the shared pool helper (used by many
	// services with different needs). Values in ms, env-tunable.
	connString := fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable&statement_timeout=%d&lock_timeout=%d",
		cfg.DatabaseUser, cfg.DatabasePassword, cfg.DatabaseHost, cfg.DatabasePort, cfg.DatabaseName,
		cfg.StatementTimeoutMs, cfg.LockTimeoutMs)
	dbPool, err := database.NewPostgresPool(connString)
	if err != nil {
		log.Fatal("Failed to connect to database", zap.Error(err))
	}
	defer dbPool.Close()
	log.Info("Connected to PostgreSQL")

	// Personal access tokens (migration 086). This wiring is NOT optional here even
	// though api-gateway wires one too: the gateway's copyHeaders forwards the client's
	// Authorization header verbatim and this service re-validates independently, so
	// without a resolver JWTAuthWithRevocation below would reject every `allchat_pat_`
	// bearer as a malformed JWT and the desktop plugins' poll/prediction actions would
	// all 401.
	//
	// Authentication only: a resolved PAT lands the same user_id a session JWT would, so
	// the RequirePremium gate on opening a round applies to it identically.
	// Paired device tokens (migration 088, ADR-0049) travel the SAME seam: the dispatcher
	// hands each digest to the resolver that owns its table, so `allchat_dev_` and
	// `allchat_pat_` are one authentication path with two row shapes rather than two paths.
	// A device token additionally carries an overlay binding, enforced by
	// middleware.RequireDeviceTokenOverlay on overlay-keyed routes.
	middleware.SetAPITokenResolver(middleware.NewTokenResolverDispatch(
		middleware.NewPgxAPITokenResolver(dbPool),
		middleware.NewPgxDeviceTokenResolver(dbPool),
	))

	redisClient := redis.NewClient(&redis.Options{
		Addr:     fmt.Sprintf("%s:%s", getEnv("REDIS_HOST", "localhost"), getEnv("REDIS_PORT", "6379")),
		Password: getEnv("REDIS_PASSWORD", ""),
	})
	defer redisClient.Close()
	if err := redisClient.Ping(context.Background()).Err(); err != nil {
		log.Warn("Redis ping failed; engagement broadcasts/commands buffer until Redis recovers", zap.Error(err))
	} else {
		log.Info("Connected to Redis")
	}

	repo := repository.New(dbPool)
	pub := publisher.New(redisClient, log)

	// Feature-gate cache (ADR-0008): gates STARTING a poll/prediction behind premium,
	// because opening a round posts to chat and consumes send quota (GateEngagement, seeded
	// premium in migration 076; flip to free via the admin endpoint with no redeploy). The
	// cache refreshes from the feature_gates table via Pub/Sub + a 60s ticker — zero DB hits
	// at request time. Started under bgCtx so it stops on shutdown.
	gateCache := featuregates.NewFeatureGateCache(dbPool, redisClient, log)

	// Chat announcer (issue #523, H4-2): posts round-start messages to chat via
	// auth-service's internal send endpoint, authenticated with a service JWT. Both
	// the key chain and the auth-service URL are optional — a missing one disables the
	// announce (no-op) rather than failing round creation.
	var serviceKeys *sharedAuth.KeyChain
	if kc, err := sharedAuth.NewKeyChainFromEnv("SERVICE_JWT_SECRET"); err != nil {
		log.Warn("SERVICE_JWT_SECRET not set; chat announce disabled", zap.Error(err))
	} else {
		serviceKeys = kc
	}
	announce := announcer.New(repo, getEnv("AUTH_SERVICE_URL", "http://auth-service:8081"),
		getEnv("ENGAGEMENT_PUBLIC_BASE_URL", "https://allch.at"), serviceKeys, log)

	h := handler.New(repo, pub, announce, log)

	// Background consumers + auto-lock/close sweep share one cancellable context,
	// stopped on shutdown before the HTTP server drains.
	bgCtx, cancelBg := context.WithCancel(context.Background())
	defer cancelBg()

	exclusions, err := retention.Start(bgCtx, dbPool, log)
	if err != nil {
		log.Fatal("Failed to load retention exclusions", zap.Error(err))
	}
	repo.SetExclusions(exclusions)

	// Start the feature-gate cache (initial DB load + Pub/Sub/ticker refresh). Non-fatal on
	// error — the cache fails closed (unknown key ⇒ premium-required), so a load failure keeps
	// engagement premium-gated rather than opening it to everyone.
	if err := gateCache.Start(bgCtx); err != nil {
		log.Warn("feature-gate cache start failed; engagement stays premium-gated (fail-closed)", zap.Error(err))
	}

	hostname, _ := os.Hostname()
	consumerName := fmt.Sprintf("engagement-%s-%d", hostname, os.Getpid())
	cmdConsumer := consumer.NewCommandConsumer(redisClient, repo, pub, consumerName, log)
	earnConsumer := consumer.NewEarnConsumer(redisClient, repo, log)
	nativeConsumer := consumer.NewNativeConsumer(redisClient, repo, pub, consumerName, log)
	// Streamer-defined chat commands (ADR-0079): channelSync publishes which channels
	// message-processor forwards to chatcmd:jobs; chatCmdConsumer runs the commands and
	// replies/clips through auth-service via the announcer's service-JWT client.
	channelSync := consumer.NewChannelSync(redisClient, repo, log)
	// Replies and timer posts both go through sendStatus, which remembers the last
	// undelivered post per platform for the commands editor.
	sendStatus := consumer.NewSendStatus(redisClient, announce, log)
	chatCmdConsumer := consumer.NewChatCommandConsumer(redisClient, repo, sendStatus, consumerName, log)
	// Streamer-defined chat timers (ADR-0081): every replica ticks and fires due timers
	// (the claim is a conditional DB UPDATE, so replicas race harmlessly); the posts
	// take the same bot-send path replies take.
	timerScheduler := consumer.NewTimerScheduler(redisClient, repo, sendStatus, chatCmdConsumer, log, 15*time.Second)
	// Track the background workers so shutdown can wait for them (and their PEL drains) to
	// stop before the deferred dbPool/redisClient closes run — otherwise SIGTERM closes the
	// pool out from under an in-flight consumer, logging spurious "closed pool" errors (P3-13).
	var bgWG sync.WaitGroup
	runBG := func(fn func(context.Context)) {
		bgWG.Add(1)
		go func() { defer bgWG.Done(); fn(bgCtx) }()
	}
	runBG(cmdConsumer.Run)
	runBG(earnConsumer.Run)
	runBG(nativeConsumer.Run)
	runBG(channelSync.Run)
	runBG(chatCmdConsumer.Run)
	runBG(timerScheduler.Run)
	runBG(func(ctx context.Context) {
		runSweeper(ctx, repo, pub, log, time.Duration(cfg.SweepIntervalSeconds)*time.Second,
			time.Duration(cfg.NativeStaleTTLSeconds)*time.Second)
	})

	if cfg.GinMode == "release" {
		gin.SetMode(gin.ReleaseMode)
	}
	router := gin.New()
	router.Use(gin.Recovery())
	router.Use(middleware.GinAccessLog())

	router.GET("/health/live", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "alive"}) })
	router.GET("/health/ready", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := dbPool.Ping(ctx); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable", "reason": "database"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	})
	router.GET("/metrics", gin.WrapH(promhttp.Handler()))

	rl := ratelimit.NewRateLimiter(ratelimit.Config{
		RequestsPerMinute: cfg.RateLimitPerMin,
		KeyPrefix:         "engrl",
		RedisClient:       redisClient,
		Logger:            log,
	})
	idemTTL := time.Duration(cfg.IdempotencyTTLSeconds) * time.Second

	// Public read endpoints (OBS overlay + web page render aggregate state; no auth).
	// These two overlay-keyed reads are an intentional render seam: the OBS/render path
	// holds no token, so they are deliberately NOT gated on is_public_for_viewers (that
	// would black out the streamer's own widget when they flip the toggle off). The overlay
	// UUID is a bearer capability withheld from viewers; viewer gating lives on the
	// authenticated group below (requireViewerParticipation) and on the username-keyed
	// GetStreamerActive read. See #3.
	pubGroup := router.Group("/api/v1/engagement")
	pubGroup.GET("/overlays/:id/active-poll", h.GetActivePoll)
	pubGroup.GET("/overlays/:id/active-prediction", h.GetActivePrediction)
	// Streamer-keyed public aggregate (ADR-0031): the extension / no-install viewer
	// page resolve by username, never learning the overlay id.
	pubGroup.GET("/streamers/:username/active", h.GetStreamerActive)

	// Authenticated routes. The shared middleware accepts either a streamer (owner)
	// or viewer token; handlers enforce which one each route needs.
	auth := router.Group("/api/v1/engagement")
	auth.Use(middleware.JWTAuthWithRevocation(keyChain, redisClient))
	auth.Use(rl.Middleware())
	auth.Use(handler.IdempotencyMiddleware(redisClient, idemTTL))

	// Owner-only management. STARTING a round is premium-gated (GateEngagement): opening a
	// poll/prediction posts to chat + consumes send quota, so a non-premium owner gets 403
	// here (defense in depth — the dashboard also hides the control). Managing an
	// already-open round (close/lock/resolve/cancel) and the earn config are NOT gated.
	requireEngagementPremium := middleware.RequirePremium(dbPool, gateCache, featuregates.GateEngagement, log)
	// Scope check for personal access tokens (desktop plugins). It is ADDITIVE and sits
	// BESIDE requireEngagementPremium, never in place of it: a PAT must clear exactly
	// the same premium gate a browser session does, so starting a round stays
	// premium-only and close/lock/resolve/cancel stay deliberately ungated (see above).
	// Scopes only narrow a token; they never authorize anything the session could not do.
	// A browser session passes through untouched — it is not scope-limited.
	requireEngagementScope := middleware.RequireAPITokenScope(middleware.ScopeEngagementWrite)
	// Per-overlay binding for PAIRED DEVICES (ADR-0049). A device token is bound at pairing
	// time to one overlay, so a compromised Stream Deck cannot drive a different one — the
	// property a PAT structurally cannot have, since ADR-0051 tokens are user-scoped.
	//
	// It sits BESIDE requireEngagementScope and requireEngagementPremium, never in place of
	// either: the three narrow independently (which credential, what it may do, whether the
	// owner is premium) and dropping any one of them would be a hole. A browser session and a
	// PAT pass through untouched — a streamer may drive any overlay they own.
	//
	// Note the honest limit: this narrows overlay-keyed routes only. POST /api/v1/auth/chat/send
	// in auth-service has no overlay dimension (it fans out to the account's connected
	// platforms), so there the SCOPE SET is what limits a device, not the binding.
	requireDeviceOverlay := middleware.RequireDeviceTokenOverlay("id")
	auth.POST("/overlays/:id/polls", requireEngagementScope, requireDeviceOverlay, requireEngagementPremium, h.CreatePoll)
	auth.POST("/overlays/:id/polls/:pollId/close", requireEngagementScope, requireDeviceOverlay, h.ClosePoll)
	auth.POST("/overlays/:id/predictions", requireEngagementScope, requireDeviceOverlay, requireEngagementPremium, h.CreatePrediction)
	auth.POST("/overlays/:id/predictions/:pid/lock", requireEngagementScope, requireDeviceOverlay, h.LockPrediction)
	auth.POST("/overlays/:id/predictions/:pid/resolve", requireEngagementScope, requireDeviceOverlay, h.ResolvePrediction)
	auth.POST("/overlays/:id/predictions/:pid/cancel", requireEngagementScope, requireDeviceOverlay, h.CancelPrediction)
	auth.GET("/overlays/:id/points/config", requireDeviceOverlay, h.GetConfig)
	// Write to the earn config needs the same scope; the read does not (a token that can
	// authenticate may look at the overlay's own config).
	auth.PUT("/overlays/:id/points/config", requireEngagementScope, requireDeviceOverlay, h.PutConfig)

	// Chat commands editor (ADR-0079). Account-level, so there is no overlay in the path:
	// RequireDeviceTokenOverlay("id") therefore refuses every paired device (a Stream Deck
	// has no business editing commands) while a scoped PAT and a browser session pass.
	// Writes are gated by GateChatCommands on both dimensions: early access (seeded on, so
	// beta testers and ambassadors only until it graduates) and premium (seeded off);
	// delete never is.
	cmdH := handler.NewChatCommands(repo, sendStatus, channelSync.Trigger, log)
	requireChatCommandsEarlyAccess := middleware.RequireEarlyAccess(dbPool, gateCache, featuregates.GateChatCommands, log)
	requireChatCommands := middleware.RequirePremium(dbPool, gateCache, featuregates.GateChatCommands, log)
	auth.GET("/chat-commands", requireDeviceOverlay, cmdH.List)
	auth.POST("/chat-commands", requireEngagementScope, requireDeviceOverlay, requireChatCommandsEarlyAccess, requireChatCommands, cmdH.Create)
	auth.POST("/chat-commands/preview", requireDeviceOverlay, cmdH.Preview)
	auth.PUT("/chat-commands/:cid", requireEngagementScope, requireDeviceOverlay, requireChatCommandsEarlyAccess, requireChatCommands, cmdH.Update)
	auth.DELETE("/chat-commands/:cid", requireEngagementScope, requireDeviceOverlay, cmdH.Delete)

	// Chat timers and the bot-sender setting (ADR-0081). The same account-level shape
	// as the commands editor above: no overlay in the path so paired devices are
	// refused, writes behind the chat_commands gate, the GETs and delete not gated.
	timerH := handler.NewChatTimers(repo, channelSync.Trigger, log)
	auth.GET("/chat-commands/settings", requireDeviceOverlay, timerH.GetSender)
	auth.PUT("/chat-commands/settings", requireEngagementScope, requireDeviceOverlay, requireChatCommandsEarlyAccess, requireChatCommands, timerH.PutSender)
	auth.GET("/chat-timers", requireDeviceOverlay, timerH.List)
	auth.POST("/chat-timers", requireEngagementScope, requireDeviceOverlay, requireChatCommandsEarlyAccess, requireChatCommands, timerH.Create)
	auth.PUT("/chat-timers/:tid", requireEngagementScope, requireDeviceOverlay, requireChatCommandsEarlyAccess, requireChatCommands, timerH.Update)
	auth.DELETE("/chat-timers/:tid", requireEngagementScope, requireDeviceOverlay, timerH.Delete)

	// Viewer participation (web page / extension).
	auth.POST("/overlays/:id/polls/:pollId/vote", h.WebVote)
	auth.POST("/overlays/:id/predictions/:pid/wager", h.WebWager)
	auth.GET("/viewers/me/points", h.GetBalance)
	auth.GET("/viewers/me/engagement", h.GetEngagement)
	auth.POST("/viewers/me/heartbeat", h.Heartbeat)

	// Streamer-keyed viewer participation (ADR-0031): the browser extension knows the
	// streamer username, not the overlay id. These resolve username -> public overlay
	// server-side and reuse the overlay-keyed vote/wager/balance logic above.
	auth.GET("/streamers/:username/me", h.StreamerEngagement)
	auth.POST("/streamers/:username/vote", h.StreamerVote)
	auth.POST("/streamers/:username/wager", h.StreamerWager)
	auth.POST("/streamers/:username/heartbeat", h.StreamerHeartbeat)

	srv := &http.Server{
		Addr:         ":" + cfg.Port,
		Handler:      router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	go func() {
		log.Info("Engagement Service listening", zap.String("port", cfg.Port))
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal("Failed to start server", zap.Error(err))
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Info("Shutting down...")
	cancelBg()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Error("Server forced to shutdown", zap.Error(err))
	}

	// Wait (bounded) for the background consumers + sweeper + PEL drains to stop before the
	// deferred dbPool.Close()/redisClient.Close() run, so nothing is mid-query/-XAutoClaim
	// when the clients close (P3-13). bgCtx was already cancelled above, so they're unwinding.
	bgDone := make(chan struct{})
	go func() { bgWG.Wait(); close(bgDone) }()
	select {
	case <-bgDone:
		log.Info("Background workers stopped")
	case <-time.After(10 * time.Second):
		log.Warn("Timed out waiting for background workers to stop; proceeding with shutdown")
	}
	log.Info("Server exited")
}

// runSweeper periodically locks predictions past their auto_lock_at and closes
// polls past their ends_at, then broadcasts the new state and clears the active
// flags. It also force-closes mirrored twitch_native rounds stranded live past
// nativeStaleTTL (a never-delivered terminal EventSub would otherwise 409-block
// All-Chat rounds on that overlay forever, M1). Restart-safe: state lives in the DB,
// not in-memory timers.
func runSweeper(ctx context.Context, repo *repository.Repository, pub *publisher.Publisher, log *zap.Logger, interval, nativeStaleTTL time.Duration) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			locked, err := repo.LockExpired(ctx)
			if err != nil {
				log.Warn("auto-lock sweep failed", zap.Error(err))
			}
			for _, ref := range locked {
				if pred, err := repo.GetPrediction(ctx, ref.PredictionID); err == nil {
					pub.PublishPrediction(ctx, pred)
				}
				pub.ClearActive(ctx, ref.PredictionID)
			}
			closed, err := repo.CloseExpired(ctx)
			if err != nil {
				log.Warn("auto-close sweep failed", zap.Error(err))
			}
			for _, ref := range closed {
				if poll, err := repo.GetPoll(ctx, ref.PollID); err == nil {
					pub.PublishPoll(ctx, poll)
				}
				pub.ClearActive(ctx, ref.PollID)
			}
			reconcileActiveFlags(ctx, repo, pub, log)
			sweepStaleNative(ctx, repo, pub, log, nativeStaleTTL)
		}
	}
}

// reconcileActiveFlags re-arms the hot-path active flag for every live All-Chat round.
// CreatePoll/CreatePrediction set the flag AFTER committing the round, and SetActive only
// logs (and now counts) on a Redis failure — so a transient blip at create time can leave
// a round live and visible while its engagement:active:{platform}:{channel} SET was never
// written, silently dropping every chat vote for the round. This periodic, idempotent
// re-SetActive self-heals that (mirroring the DB-is-source-of-truth auto-lock/close sweep),
// also covers the sub-millisecond commit→markActive crash window, and refreshes the 24h
// active-flag TTL so a round living longer than a day never loses its gate (P2-2). It only
// ARMS flags for ACTIVE rounds; ClearActive + the TTL handle teardown.
func reconcileActiveFlags(ctx context.Context, repo *repository.Repository, pub *publisher.Publisher, log *zap.Logger) {
	rounds, err := repo.ActiveAllChatEngagements(ctx)
	if err != nil {
		log.Warn("active-flag reconcile: list live rounds failed", zap.Error(err))
		return
	}
	for _, ref := range rounds {
		channels, err := repo.SourceChannelsForOverlay(ctx, ref.OverlayID)
		if err != nil {
			log.Warn("active-flag reconcile: source channels failed",
				zap.String("overlay", ref.OverlayID.String()), zap.Error(err))
			continue
		}
		if len(channels) == 0 {
			continue
		}
		pub.SetActive(ctx, ref.EngagementID, channels)
	}
}

// sweepStaleNative force-closes mirrored twitch_native rounds that have been live
// past nativeStaleTTL and broadcasts their now-terminal state so overlays clear.
// Native rounds never set All-Chat active flags (they run on Twitch) and never move
// viewer_points, so there is nothing to un-flag or refund. Disabled when
// nativeStaleTTL <= 0.
func sweepStaleNative(ctx context.Context, repo *repository.Repository, pub *publisher.Publisher, log *zap.Logger, nativeStaleTTL time.Duration) {
	if nativeStaleTTL <= 0 {
		return
	}
	stalePolls, err := repo.ForceCloseStaleNativePolls(ctx, nativeStaleTTL)
	if err != nil {
		log.Warn("native stale-poll sweep failed", zap.Error(err))
	}
	for _, ref := range stalePolls {
		if poll, err := repo.GetPoll(ctx, ref.PollID); err == nil {
			pub.PublishPoll(ctx, poll)
		}
	}
	stalePreds, err := repo.ForceCloseStaleNativePredictions(ctx, nativeStaleTTL)
	if err != nil {
		log.Warn("native stale-prediction sweep failed", zap.Error(err))
	}
	for _, ref := range stalePreds {
		if pred, err := repo.GetPrediction(ctx, ref.PredictionID); err == nil {
			pub.PublishPrediction(ctx, pred)
		}
	}
}

// Config holds runtime configuration.
type Config struct {
	Port                  string
	GinMode               string
	DatabaseHost          string
	DatabasePort          string
	DatabaseUser          string
	DatabasePassword      string
	DatabaseName          string
	RateLimitPerMin       int
	IdempotencyTTLSeconds int
	SweepIntervalSeconds  int
	NativeStaleTTLSeconds int
	StatementTimeoutMs    int
	LockTimeoutMs         int
}

func loadConfig() *Config {
	return &Config{
		Port:                  getEnv("PORT", "8093"),
		GinMode:               getEnv("GIN_MODE", "debug"),
		DatabaseHost:          getEnv("DATABASE_HOST", "localhost"),
		DatabasePort:          getEnv("DATABASE_PORT", "5432"),
		DatabaseUser:          getEnv("DATABASE_USER", "allchat"),
		DatabasePassword:      getEnv("DATABASE_PASSWORD", ""),
		DatabaseName:          getEnv("DATABASE_NAME", "allchat"),
		RateLimitPerMin:       getEnvInt("ENGAGEMENT_RATE_PER_MIN", 120),
		IdempotencyTTLSeconds: getEnvInt("ENGAGEMENT_IDEMPOTENCY_TTL_SECONDS", 60),
		SweepIntervalSeconds:  getEnvInt("ENGAGEMENT_SWEEP_INTERVAL_SECONDS", 10),
		// 4h: comfortably longer than any real Twitch round (predictions cap ~30m of
		// open + resolution window) yet well below "stranded forever" (M1).
		NativeStaleTTLSeconds: getEnvInt("ENGAGEMENT_NATIVE_STALE_TTL_SECONDS", 14400),
		StatementTimeoutMs:    getEnvInt("ENGAGEMENT_STATEMENT_TIMEOUT_MS", 5000),
		LockTimeoutMs:         getEnvInt("ENGAGEMENT_LOCK_TIMEOUT_MS", 3000),
	}
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getEnvInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
