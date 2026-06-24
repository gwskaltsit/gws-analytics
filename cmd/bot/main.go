package main

import (
	"bufio"
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gws-prod/internal/accounts"
	gwsapi "gws-prod/internal/api"
	"gws-prod/internal/auth"
	"gws-prod/internal/crypto"
	"gws-prod/internal/fees"
	"gws-prod/internal/importtoken"
	"gws-prod/internal/sda"
	"gws-prod/internal/server"
	"gws-prod/internal/session"
	gwssync "gws-prod/internal/sync"
	"gws-prod/internal/telegram"
)

// loadEnv loads variables from a .env file (KEY=VALUE, # comments, blank lines).
func loadEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return // file not found is not an error
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if os.Getenv(k) == "" { // real env vars take precedence over .env
				os.Setenv(k, v)
			}
		}
	}
}

func main() {
	loadEnv(".env")

	// Structured logger — level from env LOG_LEVEL (debug/info/warn/error), default: info
	logLevel := slog.LevelInfo
	if v := os.Getenv("LOG_LEVEL"); v != "" {
		switch strings.ToLower(v) {
		case "debug":
			logLevel = slog.LevelDebug
		case "warn", "warning":
			logLevel = slog.LevelWarn
		case "error":
			logLevel = slog.LevelError
		}
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: logLevel,
	})))

	if err := server.LoadAndMinifyStatic("web"); err != nil {
		slog.Error("failed to load static files", "err", err)
		os.Exit(1)
	}

	// Pre-bind cleanup: if a previous instance of ours is still holding :9999 (a
	// restart via `go run` without graceful shutdown), kill it. Foreign processes
	// are left alone.
	if err := server.EnsurePortFree(":9999"); err != nil {
		slog.Error("port cleanup", "err", err)
		os.Exit(1)
	}

	// Trusted-proxy validation. Without the env config, XFF/X-Real-IP is ignored.
	if err := auth.InitIPExtractor(); err != nil {
		slog.Error("init IP extractor", "err", err)
		os.Exit(1)
	}

	// === Crypto bootstrap ===
	// Master secrets (KEK + per-install salt) load from env, NOT from data/.
	masterSecrets, err := crypto.LoadMasterSecrets()
	if err != nil {
		slog.Error("master secrets: " + err.Error())
		os.Exit(1)
	}
	// appCrypto encrypts users.enc with the master KEK directly (no envelope — it's a global list).
	appCrypto, err := crypto.NewCryptoManagerFromKey(masterSecrets.KEK)
	if err != nil {
		slog.Error("appCrypto init", "err", err)
		os.Exit(1)
	}
	// DEKCache — envelope encryption for per-user data (Argon2id KEK_user → DEK).
	// dek.enc files live at data/users/{sid}/dek.enc.
	dekCache := crypto.NewDEKCache(masterSecrets, filepath.Join("data", "users"), 15*time.Minute)
	// Once the cache has copied KEK+Salt, we can wipe the original.
	masterSecrets.Wipe()

	// === Background lifecycle ===
	// One shared ctx for all cleanup goroutines; cancel() on graceful shutdown.
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	dekCache.StartEviction(bgCtx, 5*time.Minute)

	// Telegram — from env, no defaults (we don't hardcode secrets).
	tgBotToken := os.Getenv("GWS_TG_BOT_TOKEN")
	tgAdminChatID := int64(0)
	if v := os.Getenv("GWS_TG_ADMIN_CHAT_ID"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			tgAdminChatID = n
		}
	}

	if tgBotToken == "" {
		slog.Warn("GWS_TG_BOT_TOKEN is not set — Telegram bot disabled")
	}

	// Platform user registry (encrypted, data/users.enc).
	users, err := auth.NewUserManager("data", appCrypto, tgAdminChatID)
	if err != nil {
		slog.Error("failed to initialize users", "err", err)
		os.Exit(1)
	}

	// Session store (encrypted persistence under the master KEK, data/sessions.enc).
	sessions, err := session.New(appCrypto, filepath.Join("data", "sessions.enc"))
	if err != nil {
		slog.Error("failed to initialize sessions", "err", err)
		os.Exit(1)
	}
	// Extension import tokens (scope:import, DEK under master KEK, data/import_tokens.enc).
	importTokens, err := importtoken.New(appCrypto, filepath.Join("data", "import_tokens.enc"))
	if err != nil {
		slog.Error("failed to initialize import tokens", "err", err)
		os.Exit(1)
	}
	// Periodically flush LastSeen/LastUsed and evict expired entries.
	go func() {
		t := time.NewTicker(2 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-bgCtx.Done():
				return
			case <-t.C:
				sessions.FlushIfDirty()
				sessions.EvictExpired()
				importTokens.FlushIfDirty()
				importTokens.EvictExpired()
			}
		}
	}()

	// HTTPS detection: in prod behind a reverse proxy, HTTPS=on or X-Forwarded-Proto=https.
	if os.Getenv("GWS_FORCE_SECURE_COOKIE") == "1" {
		auth.EnableSecureCookies()
		slog.Info("auth: Secure cookies enabled")
	}

	// SDA — per-user Steam account stores (data/sda/{storeID}/).
	sdaRegistry := sda.NewStoreRegistry(filepath.Join("data", "sda"))

	// One-time migration of the global SDA store → per-user (no-op if already migrated).
	if err := sda.MigrateGlobalStore(filepath.Join("data", "sda"), appCrypto, users, sdaRegistry); err != nil {
		slog.Error("SDA migration failed", "err", err)
		os.Exit(1)
	}

	// Telegram notifier (login alerts). The command bot is created below — it needs a
	// StoreCoordinator over all registries, which are set up further down.
	tgNotifier := telegram.NewNotifier(tgBotToken)

	// Background cleanup of the rate-limit and login-cooldown maps.
	auth.StartAuthCleanup(bgCtx)
	sda.StartLoginCleanup(bgCtx)

	// Trading — per-user encrypted stores (data/trading/{storeID}/).
	acctRegistry := accounts.NewAccountRegistry(filepath.Join("data", "trading"))
	tradeRegistry := gwssync.NewTradeStoreRegistry(filepath.Join("data", "trading"))
	feesRegistry := fees.NewRegistry(filepath.Join("data", "trading"))

	// StoreCoordinator — single entry point for key rotation and tenant wipe across ALL
	// registries (SDA + accounts + trades + fees). Previously package-global migrators in
	// sda; now injected.
	storeCoord := auth.NewStoreCoordinator(users, dekCache, sdaRegistry, acctRegistry, tradeRegistry, feesRegistry)

	// Step-up confirmation for logins from a new IP (long-poll + Telegram buttons).
	loginChallenges := auth.NewLoginChallenges()
	loginChallenges.StartEviction(bgCtx)

	// Telegram command bot (user management + login confirmation). Key rotation via /newkey.
	var tgBot *telegram.Bot
	if tgBotToken != "" {
		tgBot = telegram.NewBot(tgBotToken, tgAdminChatID, users, storeCoord, loginChallenges)
		tgBot.Start()
		tgBot.StartEviction(bgCtx)
	}

	// Authenticator — single auth entry point (cookie OR X-API-Key) → AuthCtx in request.Context().
	authn := auth.NewAuthenticator(users, sessions, dekCache, importTokens)

	// Sync orchestrator — coordinates trade-history synchronization.
	syncOrchestrator := gwssync.NewSyncOrchestrator()
	syncOrchestrator.StartProgressCleanup()

	// Evict the expired analytics cache and run TTL eviction on all registries.
	gwsapi.StartCacheCleanup(bgCtx)
	acctRegistry.StartEviction(bgCtx)
	tradeRegistry.StartEviction(bgCtx)
	sdaRegistry.StartEviction(bgCtx)

	mux := http.NewServeMux()

	// Auth (session-based) — /api/auth/login /logout /me /sessions
	auth.RegisterSessionRoutes(mux, users, sessions, dekCache, authn, tgNotifier, loginChallenges)

	// Extension import tokens — mint/list/revoke (/api/auth/import-token[s]).
	auth.RegisterImportTokenRoutes(mux, sessions, importTokens, authn)

	// Trading accounts API. skinCounter injects counters from the trade store
	// (accounts doesn't import sync, so we pass a closure over tradeRegistry).
	skinCounter := func(ac *auth.AuthCtx) (map[string]map[string]int, error) {
		ts, err := tradeRegistry.GetStore(ac.SID, ac.Cipher)
		if err != nil {
			return nil, err
		}
		return ts.CountAccountSources()
	}
	moneyTotaler := func(ac *auth.AuthCtx) (map[string][2]int, error) {
		ts, err := tradeRegistry.GetStore(ac.SID, ac.Cipher)
		if err != nil {
			return nil, err
		}
		return ts.TotalsByAccount()
	}
	accounts.RegisterRoutes(mux, acctRegistry, authn, skinCounter, moneyTotaler)

	// Sync API — synchronizes trade history from the platforms.
	gwssync.RegisterRoutes(mux, syncOrchestrator, acctRegistry, authn, tradeRegistry)

	// Analytics API — a single engine shared by all bots.
	gwsapi.RegisterRoutes(mux, tradeRegistry, feesRegistry, authn)

	// SDA — 2FA codes + admin commands. Migrators are all registries, for the rotation flow.
	sda.RegisterRoutes(mux, sdaRegistry, users, tgNotifier, authn, dekCache, storeCoord)

	// Health check — for monitoring and load balancers.
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})

	mux.HandleFunc("/", server.StaticHandler)

	handler := server.SecurityHeadersMiddleware(server.GzipMiddleware(mux))

	// --- Graceful shutdown ---
	addr := ":9999"
	srv := &http.Server{
		Addr:         addr,
		Handler:      handler,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	// Channel for OS signals.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		slog.Info("GWS Analytics started", "addr", "http://localhost"+addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
			os.Exit(1)
		}
	}()

	<-quit
	slog.Info("shutdown signal received, shutting down gracefully...")

	// Stop all background goroutines via the shared ctx.
	bgCancel()

	// Stop Telegram bot polling.
	if tgBot != nil {
		tgBot.Stop()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		slog.Error("graceful shutdown error", "err", err)
	}

	slog.Info("server stopped")
}
