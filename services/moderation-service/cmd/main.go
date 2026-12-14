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

// Command moderation-service exposes the chat-moderation write endpoints (ADR-0017).
// It authorizes each command (owner-only) against the shared database, performs the
// platform action (Phase 0: dry-run / reflect-back only), audits it, and publishes a
// message_deletion onto chat:raw so overlays and the dashboard update live.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	sharedAuth "github.com/caesar/all-chat/shared/auth"
	"github.com/caesar/all-chat/shared/database"
	"github.com/caesar/all-chat/shared/encryption"
	"github.com/caesar/all-chat/shared/featuregates"
	"github.com/caesar/all-chat/shared/logger"
	"github.com/caesar/all-chat/shared/middleware"
	"github.com/caesar/all-chat/shared/quota"
	"github.com/caesar/all-chat/shared/ratelimit"

	"github.com/caesar/all-chat/services/moderation-service/audit"
	"github.com/caesar/all-chat/services/moderation-service/clients"
	"github.com/caesar/all-chat/services/moderation-service/dispatch"
	"github.com/caesar/all-chat/services/moderation-service/handler"
	"github.com/caesar/all-chat/services/moderation-service/models"
	"github.com/caesar/all-chat/services/moderation-service/publisher"
	"github.com/caesar/all-chat/services/moderation-service/repository"
	"github.com/caesar/all-chat/services/moderation-service/tokens"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

func main() {
	log := logger.NewLogger("moderation-service", getEnv("LOG_LEVEL", "info"))
	defer log.Sync()
	// Surface JWT revocation (logout-blacklist) check failures from the shared
	// middleware instead of dropping them to a no-op logger (PR #478 review L3).
	middleware.SetLogger(log)
	log.Info("Starting Moderation Service", zap.String("version", getEnv("APP_VERSION", "0.1.0")))

	cfg := loadConfig()
	if cfg.DatabasePassword == "" {
		log.Fatal("DATABASE_PASSWORD must be set")
	}

	// JWT key chain for validating user tokens forwarded by the API gateway.
	userKeyChain, err := sharedAuth.NewKeyChainFromEnv("JWT_SECRET")
	if err != nil {
		log.Fatal("JWT key chain init failed (JWT_SECRET_V1 must be set)", zap.Error(err))
	}
	log.Info("JWT key chain initialized", zap.String("latest_kid", userKeyChain.LatestKid()))

	// PostgreSQL (overlay ownership, source membership, audit log).
	connString := fmt.Sprintf(
		"postgres://%s:%s@%s:%s/%s?sslmode=disable",
		cfg.DatabaseUser, cfg.DatabasePassword, cfg.DatabaseHost, cfg.DatabasePort, cfg.DatabaseName,
	)
	dbPool, err := database.NewPostgresPool(connString)
	if err != nil {
		log.Fatal("Failed to connect to database", zap.Error(err))
	}
	defer dbPool.Close()
	log.Info("Connected to PostgreSQL")

	// Redis for publishing reflect-back deletion events to chat:raw.
	redisClient := redis.NewClient(&redis.Options{
		Addr:     fmt.Sprintf("%s:%s", getEnv("REDIS_HOST", "localhost"), getEnv("REDIS_PORT", "6379")),
		Password: getEnv("REDIS_PASSWORD", ""),
	})
	defer redisClient.Close()
	if err := redisClient.Ping(context.Background()).Err(); err != nil {
		// The ring-buffer publisher tolerates transient failures, but a persistent
		// outage means deletions won't propagate — surface it loudly.
		log.Warn("Redis ping failed; reflect-back deletions will buffer until Redis recovers", zap.Error(err))
	} else {
		log.Info("Connected to Redis")
	}

	deletionPublisher := publisher.NewDeletionPublisher(redisClient, log)
	defer deletionPublisher.Stop()

	repo := repository.New(dbPool)
	auditStore := audit.New(dbPool)

	// Feature-gate cache (ADR-0008): gates the moderation write-path to a rollout
	// cohort. Seeded premium-only (migration 061); flip the gate to is_premium=false
	// to graduate to all users with no redeploy. Refreshed via Redis Pub/Sub + 60s
	// TTL. Unknown keys default to premium-required (safe).
	gateCache := featuregates.NewFeatureGateCache(dbPool, redisClient, log)
	if err := gateCache.Start(context.Background()); err != nil {
		log.Fatal("Failed to start feature gate cache", zap.Error(err))
	}

	// Per-platform moderation is wired into a router (dispatch.Multi) and a matching
	// capability scope-checker (handler.MultiScopeChecker). A platform that is not
	// configured for this deployment is simply absent from both maps: dispatch falls
	// back to dry-run (reflect-back only, no platform API call) and capabilities report
	// it as missing_scope. This keeps local / minimal deployments working; production
	// configures the credentials and gets real platform calls.
	dispatchers := map[string]dispatch.PlatformDispatcher{}
	scopeCheckers := map[string]handler.ScopeChecker{}
	// modLogChecker answers whether the owner already completed the Twitch mod-log opt-in, so
	// the monitor stops offering it (#815). Stays NoModLogChecker unless the Twitch credential
	// source is wired below: with no credential to read, capabilities report the grant as absent
	// and the CTA stays on screen.
	var modLogChecker handler.ModLogChecker = handler.NoModLogChecker{}
	// adBreaksChecker does the same for the Twitch ad break opt-in (channel:read:ads).
	var adBreaksChecker handler.AdBreaksChecker = handler.NoAdBreaksChecker{}
	// sendCheckers parallels scopeCheckers: the same per-platform checker instances
	// also report the chat-send capability (can_send) for the monitor view's send bar.
	sendCheckers := map[string]handler.SendChecker{}
	// chinfoDispatchers/chinfoCheckers parallel the moderation maps above for the
	// stream title/category write-path (ADR-0095). A platform absent from both
	// falls back to dry-run / not-editable the same way.
	chinfoDispatchers := map[string]models.ChannelInfoDispatcher{}
	chinfoCheckers := map[string]models.ChannelInfoScopeChecker{}

	// Twitch (delete/timeout/ban/unban) needs the token cipher (to decrypt broadcaster
	// tokens) AND the Twitch app credentials (Client-Id header + refresh grant).
	cipher, cipherErr := encryption.NewMultiKeyEncryptorFromEnvWithLogger(log)
	switch {
	case cipherErr != nil:
		log.Warn("Token cipher unavailable (set TOKEN_ENCRYPTION_KEY_V1); Twitch moderation runs in dry-run", zap.Error(cipherErr))
	case cfg.TwitchClientID == "" || cfg.TwitchClientSecret == "":
		log.Warn("TWITCH_CLIENT_ID/TWITCH_CLIENT_SECRET not set; Twitch moderation runs in dry-run")
	default:
		twitchSource := tokens.NewTwitchSource(dbPool, cipher, cfg.TwitchClientID, cfg.TwitchClientSecret)
		twitchClient := clients.NewTwitchClient(cfg.TwitchClientID)
		twitchDispatcher := dispatch.NewTwitch(twitchSource, twitchClient, log)
		// Delegated moderation (ADR-0048): a moderator acts with their OWN credential, read from
		// mod_oauth_credentials and never from the streamer's rows. Without this the dispatcher
		// refuses delegated Twitch actions outright rather than falling back to the owner's
		// token — the refusal, not the fallback, is the invariant.
		twitchDispatcher.SetModSource(tokens.NewModTwitchSource(dbPool, cipher, cfg.TwitchClientID, cfg.TwitchClientSecret))
		dispatchers["twitch"] = twitchDispatcher
		twitchScopes := tokens.NewTwitchScopeChecker(twitchSource)
		scopeCheckers["twitch"] = twitchScopes
		sendCheckers["twitch"] = twitchScopes
		chinfoDispatchers["twitch"] = dispatch.NewTwitchChannelInfo(twitchSource, twitchClient, log)
		chinfoCheckers["twitch"] = twitchScopes
		// Same checker again for the mod-log opt-in: it reads the same broadcaster credential,
		// asking whether the nine mod-log scopes are all present rather than which actions the
		// scopes allow. Twitch-only, so there is no per-platform map to route through.
		modLogChecker = twitchScopes
		adBreaksChecker = twitchScopes
		log.Info("Twitch moderation enabled (real Helix calls, owner + delegated moderator)")
	}

	// Kick (delete/timeout/ban/unban, across two scopes) uses the acting human's own OAuth
	// token, so it needs the cipher AND the Kick app credentials (refresh grant).
	switch {
	case cipherErr != nil:
		// The cipher warning already fired in the Twitch block; Kick also stays dry-run.
	case cfg.KickClientID == "" || cfg.KickClientSecret == "":
		log.Warn("KICK_CLIENT_ID/KICK_CLIENT_SECRET not set; Kick moderation runs in dry-run")
	default:
		kickSource := tokens.NewKickSource(dbPool, cipher, cfg.KickClientID, cfg.KickClientSecret)
		kickDispatcher := dispatch.NewKick(kickSource, clients.NewKickClient(), log)
		// Delegated moderation (ADR-0048), same invariant as Twitch: the moderator's own
		// credential from mod_oauth_credentials, and the owner's channel from the anchor. Without
		// this the dispatcher refuses delegated Kick actions outright.
		kickDispatcher.SetModSource(tokens.NewModKickSource(dbPool, cipher, cfg.KickClientID, cfg.KickClientSecret))
		dispatchers["kick"] = kickDispatcher
		kickScopes := tokens.NewKickScopeChecker(kickSource)
		scopeCheckers["kick"] = kickScopes
		chinfoDispatchers["kick"] = dispatch.NewKickChannelInfo(kickSource, clients.NewKickClient(), log)
		chinfoCheckers["kick"] = kickScopes
		sendCheckers["kick"] = kickScopes
		log.Info("Kick moderation enabled (delete/timeout/ban/unban, owner + delegated moderator)")
	}

	// YouTube (ban-only) uses the broadcaster's own token (cipher + Google OAuth creds);
	// the liveChatId comes from the youtube-listener's Redis cache and quota is reserved
	// against the shared youtube_quota_usage table (ADR-0006). force-ssl scope-gated.
	switch {
	case cipherErr != nil:
		// The cipher warning already fired in the Twitch block; YouTube also stays dry-run.
	case cfg.YouTubeClientID == "" || cfg.YouTubeClientSecret == "":
		log.Warn("YOUTUBE_CLIENT_ID/YOUTUBE_CLIENT_SECRET not set; YouTube moderation runs in dry-run")
	default:
		ytSource := tokens.NewYouTubeSource(dbPool, cipher, cfg.YouTubeClientID, cfg.YouTubeClientSecret)
		ytQuota := quota.NewReserver(dbPool, getEnvInt("YOUTUBE_QUOTA_LIMIT_DAILY", quota.DefaultDailyLimit))
		ytDispatcher := dispatch.NewYouTube(ytSource, clients.NewYouTubeClient(), clients.NewYouTubeLiveChatResolver(redisClient), ytQuota, log)
		// Delegated moderation (ADR-0048): the moderator's own force-ssl credential, and YouTube
		// re-checking their live-chat moderator status on every call. Without this the dispatcher
		// refuses delegated YouTube actions outright.
		ytDispatcher.SetModSource(tokens.NewModYouTubeSource(dbPool, cipher, cfg.YouTubeClientID, cfg.YouTubeClientSecret, ""))
		dispatchers["youtube"] = ytDispatcher
		ytScopes := tokens.NewYouTubeScopeChecker(ytSource)
		scopeCheckers["youtube"] = ytScopes
		chinfoDispatchers["youtube"] = dispatch.NewYouTubeChannelInfo(ytSource, clients.NewYouTubeClient(), clients.NewYouTubeLiveChatResolver(redisClient), ytQuota, log)
		chinfoCheckers["youtube"] = ytScopes
		sendCheckers["youtube"] = ytScopes
		log.Info("YouTube moderation enabled (timeout/ban, owner + delegated moderator)")
	}

	// Discord (delete/timeout/ban/unban) authenticates with the shared bot token — no
	// per-user OAuth, so no cipher or re-consent. The bot's authority is its GUILD
	// permissions (granted at invite time): capabilities report exactly what the bot can
	// do there, and a missing permission surfaces as a 403 → "re-invite the bot" rather
	// than a false reflect-back. The guild for a channel is resolved (and Redis-cached)
	// from the channel id, since member ops (ban/timeout) are guild-scoped.
	if cfg.DiscordBotToken != "" {
		discordClient := clients.NewDiscordClient(cfg.DiscordBotToken)
		discordGuilds := clients.NewDiscordGuildResolver(discordClient, redisClient)
		// The repository answers the owner-reach anchor and the Discord account links. It is a
		// constructor argument rather than an opt-in setter because on Discord nothing external
		// re-checks a delegated moderator (ADR-0048): without the store the dispatcher can check
		// nothing, and "cannot check" must never degrade into acting with the streamer's full
		// guild authority.
		dispatchers["discord"] = dispatch.NewDiscord(discordClient, discordGuilds, repo, log)
		// The resolver caches both the channel→guild map AND the per-guild effective
		// permissions, so the capability endpoint stays cheap on dashboard load.
		scopeCheckers["discord"] = handler.NewDiscordScopeChecker(discordGuilds, discordGuilds, log)
		log.Info("Discord moderation enabled (delete/timeout/ban/unban, bot REST, owner + delegated moderator)")
	} else {
		log.Warn("DISCORD_BOT_TOKEN not set; Discord moderation runs in dry-run")
	}

	var dispatcher handler.Dispatcher = dispatch.NewMulti(dispatchers)
	var scopeChecker handler.ScopeChecker = handler.MultiScopeChecker(scopeCheckers)

	gate := moderationGate{gates: gateCache, repo: repo}

	modHandler := handler.New(repo, deletionPublisher, auditStore, scopeChecker, dispatcher, log)
	// Surface the cohort decision on the capabilities endpoint so the dashboard hides
	// controls for users outside the rollout (the action routes are gated separately).
	modHandler.SetFeatureGate(gate)
	// Wire the chat-send capability checker so capabilities report can_send per source.
	modHandler.SetSendChecker(handler.MultiSendChecker(sendCheckers))
	// Wire the channel-info dispatcher/scope checker/gate so the stream title/category
	// endpoints and capabilities report real state (ADR-0095).
	modHandler.SetChannelInfoDispatcher(models.MultiChannelInfoDispatcher(chinfoDispatchers))
	modHandler.SetChannelInfoScopeChecker(models.MultiChannelInfoScopeChecker(chinfoCheckers))
	modHandler.SetChannelInfoGate(gate)
	// Wire the mod-log grant checker so capabilities report mod_log_granted for the owner.
	modHandler.SetModLogChecker(modLogChecker)
	// Wire the ad break grant checker so capabilities report ad_breaks_granted for the owner.
	modHandler.SetAdBreaksChecker(adBreaksChecker)
	// Wire the YouTube stream re-discovery publisher (owner-triggered recovery from /view).
	modHandler.SetRediscoverPublisher(publisher.NewRediscoverPublisher(redisClient, log))

	// Delegated-moderator grant lifecycle (ADR-0048): invite, accept, revoke.
	grantHandler := handler.NewGrantHandler(repo, repo, log)
	grantHandler.SetFeatureGate(gate)

	if cfg.GinMode == "release" {
		gin.SetMode(gin.ReleaseMode)
	}
	router := gin.New()
	router.Use(gin.Recovery())
	router.Use(middleware.GinAccessLog())

	router.GET("/health/live", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "alive"})
	})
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

	// Per-user rate limit + idempotency guard these powerful write endpoints.
	rl := ratelimit.NewRateLimiter(ratelimit.Config{
		RequestsPerMinute: getEnvInt("MODERATION_RATE_PER_MIN", 30),
		KeyPrefix:         "modrl",
		RedisClient:       redisClient,
		Logger:            log,
	})
	idempotencyTTL := time.Duration(getEnvInt("MODERATION_IDEMPOTENCY_TTL_SECONDS", 60)) * time.Second

	// All moderation routes require a valid user JWT (forwarded by the gateway).
	api := router.Group("/api/v1/moderation")
	api.Use(middleware.JWTAuthWithRevocation(userKeyChain, redisClient)) // sets user_id + impersonation provenance
	api.Use(rl.Middleware())                                             // per-user rate limit (keys on user_id)
	api.Use(handler.IdempotencyMiddleware(redisClient, idempotencyTTL))

	// Capabilities is ungated: owners outside the cohort still need it to learn the
	// feature is gated (it reports enabled:false) so the dashboard shows the right UX.
	api.GET("/overlays/:id/capabilities", modHandler.HandleCapabilities)
	// Stream title/category editing (ADR-0095). Role and gate enforced in the handler,
	// same pattern as the write actions below.
	api.GET("/overlays/:id/channel-info", modHandler.HandleGetChannelInfo)
	api.PATCH("/overlays/:id/channel-info", modHandler.HandlePatchChannelInfo)
	api.GET("/overlays/:id/channel-info/categories", modHandler.HandleSearchChannelInfoCategories)

	// Stream re-discovery is a reliability recovery (not a moderation action): it is
	// owner-gated only — available to every overlay owner, not just the premium
	// moderation cohort — so it lives on the base group, outside the premium `actions`
	// group below. Ownership is verified in the handler; the per-channel cooldown lives
	// in the publisher.
	api.POST("/overlays/:id/youtube/rediscover", modHandler.HandleYouTubeRediscover)

	// The write actions are gated to the moderation rollout cohort (ADR-0008), but the check
	// lives inside the handler's authorize() rather than in middleware here (ADR-0048).
	// RequirePremium keys on the CALLER, which is the exact inverse of what delegation needs:
	// entitlement belongs to the overlay OWNER, so a premium streamer's moderators moderate
	// for free. Enforcing it after role resolution also means the denial is audited like every
	// other denial, and the copy can differ for an owner versus a delegated moderator.
	// Still defense in depth: server-side, before any dispatch, and capabilities agrees with it.
	actions := api.Group("")
	{
		actions.POST("/overlays/:id/delete", modHandler.HandleDelete)
		actions.POST("/overlays/:id/timeout", modHandler.HandleTimeout)
		actions.POST("/overlays/:id/ban", modHandler.HandleBan)
		actions.POST("/overlays/:id/unban", modHandler.HandleUnban)
		// AutoMod resolve: Twitch-only, owner-only (refused in the handler for a
		// delegated moderator), scope moderator:manage:automod — one of the nine
		// the mod-log opt-in already grants, so no new consent round.
		actions.POST("/overlays/:id/automod", modHandler.HandleAutoMod)
	}

	// Delegation grant lifecycle (ADR-0048). Owner-only, enforced in the handler against the same
	// role resolution the action path uses, so an unknown overlay and an unauthorized one are
	// indistinguishable here too. Only invite creation is gated: listing, narrowing and revoking a
	// grant must keep working after a rollback, or a streamer could be left with moderators they
	// cannot remove.
	api.GET("/overlays/:id/moderators", grantHandler.HandleListModerators)
	api.POST("/overlays/:id/moderators", grantHandler.HandleCreateInvite)
	api.PATCH("/overlays/:id/moderators/:grant_id", grantHandler.HandleUpdateGrant)
	api.DELETE("/overlays/:id/moderators/:grant_id", grantHandler.HandleRevokeGrant)
	api.DELETE("/overlays/:id/moderators", grantHandler.HandleRevokeAll)

	// Invite redemption is keyed on the SECRET, not on any role: the holder has no relationship to
	// the overlay yet. The secret travels in the request body rather than the path so it never
	// lands in an access log, a proxy log or a Referer header.
	api.POST("/invites/preview", grantHandler.HandlePreviewInvite)
	api.POST("/invites/accept", grantHandler.HandleAcceptInvite)

	// "Channels I moderate" — the moderator's own delegations. Ungated and keyed on nothing but
	// the caller's own id: /api/v1/overlays is owner-filtered, so this is the only route an
	// accepted moderator has into an overlay they do not own (ADR-0048).
	api.GET("/delegations", grantHandler.HandleListDelegations)

	srv := &http.Server{
		Addr:         ":" + cfg.Port,
		Handler:      router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		log.Info("Moderation Service listening", zap.String("port", cfg.Port))
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal("Failed to start server", zap.Error(err))
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Info("Shutting down...")

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Error("Server forced to shutdown", zap.Error(err))
	}
	log.Info("Server exited")
}

// moderationGate combines the feature-gate cache with the per-user premium lookup to
// decide whether moderation is enabled for a user (ADR-0008). It mirrors the logic in
// shared/middleware.RequirePremium so the capabilities endpoint and the enforced
// action routes agree on cohort membership: when the gate has graduated to free
// (is_premium=false) everyone is in; otherwise only premium users are.
type moderationGate struct {
	gates *featuregates.FeatureGateCache
	repo  *repository.Repository
}

func (g moderationGate) ModerationEnabled(ctx context.Context, userID string) (bool, error) {
	if !g.gates.IsPremium(featuregates.GateModeration) {
		return true, nil
	}
	return g.repo.IsUserPremium(ctx, userID)
}

// ChannelInfoEnabled gates stream title/category editing (ADR-0095). Same shape as
// DelegationEnabled: it needs the base moderation gate AND its own key, so `channel_info`
// can be rolled back independently, and closing `moderation` closes it too.
func (g moderationGate) ChannelInfoEnabled(ctx context.Context, userID string) (bool, error) {
	if !g.gates.IsPremium(featuregates.GateChannelInfo) {
		return true, nil
	}
	return g.repo.IsUserPremium(ctx, userID)
}

// DelegationEnabled gates handing the write-path to someone else (ADR-0048). Delegation requires
// the base moderation gate AND its own key, so `delegated_moderation` can be closed to roll
// delegation back without taking owner moderation away — and closing `moderation` necessarily
// closes delegation too, since there is nothing left to delegate.
func (g moderationGate) DelegationEnabled(ctx context.Context, userID string) (bool, error) {
	enabled, err := g.ModerationEnabled(ctx, userID)
	if err != nil || !enabled {
		return false, err
	}
	if !g.gates.IsPremium(featuregates.GateDelegatedModeration) {
		return true, nil
	}
	return g.repo.IsUserPremium(ctx, userID)
}

// Config holds runtime configuration.
type Config struct {
	Port                string
	GinMode             string
	DatabaseHost        string
	DatabasePort        string
	DatabaseUser        string
	DatabasePassword    string
	DatabaseName        string
	TwitchClientID      string
	TwitchClientSecret  string
	KickClientID        string
	KickClientSecret    string
	YouTubeClientID     string
	YouTubeClientSecret string
	DiscordBotToken     string
	FacebookAppID       string
	FacebookAppSecret   string
}

func loadConfig() *Config {
	return &Config{
		Port:                getEnv("PORT", "8092"),
		GinMode:             getEnv("GIN_MODE", "debug"),
		DatabaseHost:        getEnv("DATABASE_HOST", "localhost"),
		DatabasePort:        getEnv("DATABASE_PORT", "5432"),
		DatabaseUser:        getEnv("DATABASE_USER", "allchat"),
		DatabasePassword:    getEnv("DATABASE_PASSWORD", ""),
		DatabaseName:        getEnv("DATABASE_NAME", "allchat"),
		TwitchClientID:      getEnv("TWITCH_CLIENT_ID", ""),
		TwitchClientSecret:  getEnv("TWITCH_CLIENT_SECRET", ""),
		KickClientID:        getEnv("KICK_CLIENT_ID", ""),
		KickClientSecret:    getEnv("KICK_CLIENT_SECRET", ""),
		YouTubeClientID:     getEnv("YOUTUBE_CLIENT_ID", ""),
		YouTubeClientSecret: getEnv("YOUTUBE_CLIENT_SECRET", ""),
		DiscordBotToken:     getEnv("DISCORD_BOT_TOKEN", ""),
		FacebookAppID:       getEnv("FACEBOOK_APP_ID", ""),
		FacebookAppSecret:   getEnv("FACEBOOK_APP_SECRET", ""),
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
