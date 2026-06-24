package sda

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"gws-prod/internal/auth"
	"gws-prod/internal/crypto"
	"gws-prod/internal/httputil"
	"gws-prod/internal/telegram"
)

const (
	MAX_REQUEST_BODY = 1 << 20 // 1MB max request body
	LOGIN_COOLDOWN   = 10 * time.Second
)

// Per-account rate limit on login.
var (
	loginTimes   = make(map[string]time.Time)
	loginTimesMu sync.Mutex
)

// StartLoginCleanup periodically prunes loginTimes. ctx.Done() means graceful shutdown.
func StartLoginCleanup(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				loginTimesMu.Lock()
				now := time.Now()
				for name, t := range loginTimes {
					if now.Sub(t) >= LOGIN_COOLDOWN {
						delete(loginTimes, name)
					}
				}
				loginTimesMu.Unlock()
			}
		}
	}()
}

// contextKey for the user, store, and raw API key in the request context.
type contextKey string

const storeContextKey contextKey = "sda_store"

// Key rotation and tenant purge live in auth.StoreCoordinator (formerly package-global
// migrators/purgeTenantStores). SDA receives the coordinator as a dependency.

// RegisterRoutes registers the SDA API endpoints. authn is the global auth middleware,
// coord is the per-tenant store coordinator (rotate/purge), and dek builds ciphers.
func RegisterRoutes(mux *http.ServeMux, registry *StoreRegistry, users *auth.UserManager, notifier *telegram.Notifier, authn *auth.Authenticator, dek *crypto.DEKCache, coord *auth.StoreCoordinator) {
	// SDA-specific middleware: after auth.Require, loads the per-user SDA store into ctx.
	withStore := func(h http.HandlerFunc) http.HandlerFunc {
		return authn.Require(func(w http.ResponseWriter, r *http.Request) {
			ac := auth.FromCtx(r.Context())
			store, err := registry.GetStore(ac.SID, ac.Cipher)
			if err != nil {
				httputil.WriteInternalError(w, "load store", err)
				return
			}
			ctx := context.WithValue(r.Context(), storeContextKey, store)
			h(w, r.WithContext(ctx))
		})
	}
	withStoreAdmin := func(h http.HandlerFunc) http.HandlerFunc {
		return authn.RequireAdmin(func(w http.ResponseWriter, r *http.Request) {
			ac := auth.FromCtx(r.Context())
			store, err := registry.GetStore(ac.SID, ac.Cipher)
			if err != nil {
				httputil.WriteInternalError(w, "load store", err)
				return
			}
			ctx := context.WithValue(r.Context(), storeContextKey, store)
			h(w, r.WithContext(ctx))
		})
	}

	// Key submit (legacy) — public, uses ValidateAPIKey (the X-API-Key path).
	mux.HandleFunc("/api/sda/auth", handleAuth(users, registry, notifier, dek))

	// Account management + 2FA codes (self-service).
	mux.HandleFunc("/api/sda/accounts", withStore(handleAccounts()))
	mux.HandleFunc("/api/sda/accounts/add", withStore(handleAddAccount()))
	mux.HandleFunc("/api/sda/accounts/remove", withStore(handleRemoveAccount()))
	mux.HandleFunc("/api/sda/accounts/update-password", withStore(handleUpdatePassword()))
	mux.HandleFunc("/api/sda/auth-code", withStore(handleAuthCode()))

	mux.HandleFunc("/api/sda/accounts/login", withStore(handleLogin()))

	mux.HandleFunc("/api/sda/confirmations", withStore(handleConfirmations()))
	mux.HandleFunc("/api/sda/confirmations/accept", withStore(handleAcceptConfirmation()))
	mux.HandleFunc("/api/sda/confirmations/decline", withStore(handleDeclineConfirmation()))
	mux.HandleFunc("/api/sda/confirmations/accept-all", withStore(handleAcceptAllConfirmations()))

	mux.HandleFunc("/api/sda/trades", withStore(handleTrades()))
	mux.HandleFunc("/api/sda/trades/accept", withStore(handleAcceptTrade()))
	mux.HandleFunc("/api/sda/trades/decline", withStore(handleDeclineTrade()))

	mux.HandleFunc("/api/sda/users", withStoreAdmin(handleUsers(users)))
	mux.HandleFunc("/api/sda/users/add", withStoreAdmin(handleAddUser(users)))
	mux.HandleFunc("/api/sda/users/remove", withStoreAdmin(handleRemoveUser(users, coord)))
	mux.HandleFunc("/api/sda/users/update", withStoreAdmin(handleUpdateUser(users)))

	mux.HandleFunc("/api/sda/me", withStore(handleMe()))
	// regenerate-key: the web flow is gone — rotation happens in the Telegram bot (/newkey with confirmation).
	mux.HandleFunc("/api/sda/me/regenerate-key", func(w http.ResponseWriter, r *http.Request) {
		httputil.WriteError(w, http.StatusGone, "web rotation disabled — use /newkey in Telegram bot")
	})
}

// getUserFromContext wraps auth.FromCtx for compatibility with legacy handlers.
func getUserFromContext(r *http.Request) *auth.User {
	ac := auth.FromCtx(r.Context())
	if ac == nil {
		return nil
	}
	return ac.User
}

// getStoreFromContext extracts the per-user AccountManager from the request context.
func getStoreFromContext(r *http.Request) *AccountManager {
	if mgr, ok := r.Context().Value(storeContextKey).(*AccountManager); ok {
		return mgr
	}
	return nil
}

// limitBody caps the request body size.
// Note: with w=nil there's no automatic 413, but the error is caught at Decode time.
func limitBody(r *http.Request) {
	r.Body = http.MaxBytesReader(nil, r.Body, MAX_REQUEST_BODY)
}

// limitBodyWithWriter caps the request body size with a ResponseWriter for an automatic 413.
func limitBodyWithWriter(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, MAX_REQUEST_BODY)
}

// requireJSON checks the Content-Type for JSON endpoints.
func requireJSON(w http.ResponseWriter, r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "application/json") {
		httputil.WriteError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return false
	}
	return true
}

// validateNumericID reports whether the string is a numeric ID.
func validateNumericID(id string) bool {
	if id == "" {
		return false
	}
	_, err := strconv.ParseUint(id, 10, 64)
	return err == nil
}

// --- Auth: key submit (the only thing that triggers a notification) ---

// handleAuth — POST /api/sda/auth — legacy key validation (X-API-Key path).
// Used by machines; the web flow doesn't need this endpoint — it logs in via /api/auth/login.
func handleAuth(users *auth.UserManager, registry *StoreRegistry, notifier *telegram.Notifier, dek *crypto.DEKCache) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		user, apiKey := auth.ValidateAPIKey(w, r, users)
		if user == nil {
			return
		}

		cipher, err := dek.GetCipher(apiKey)
		if err != nil {
			httputil.WriteInternalError(w, "cipher", err)
			return
		}
		sid := crypto.StoreIDFromHash(user.APIKeyHash)
		if _, err := registry.GetStore(sid, cipher); err != nil {
			httputil.WriteInternalError(w, "load store", err)
			return
		}

		notifier.SendLoginAlert(user, auth.ExtractIP(r))

		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"telegram_id": user.TelegramID,
			"login":       user.Login,
			"display":     user.DisplayName(),
			"role":        user.Role,
		})
	}
}

// --- Account management ---

func handleAccounts() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		mgr := getStoreFromContext(r)
		httputil.WriteJSON(w, http.StatusOK, mgr.ListAccounts())
	}
}

func handleAddAccount() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limitBody(r)

		mgr := getStoreFromContext(r)

		var maFile MaFile
		password := ""

		contentType := r.Header.Get("Content-Type")

		if strings.HasPrefix(contentType, "multipart/form-data") {
			if err := r.ParseMultipartForm(10 << 20); err != nil {
				httputil.WriteError(w, http.StatusBadRequest, "parse form error")
				return
			}

			file, _, err := r.FormFile("mafile")
			if err != nil {
				httputil.WriteError(w, http.StatusBadRequest, "missing mafile field")
				return
			}
			defer file.Close()

			data, err := io.ReadAll(io.LimitReader(file, 1<<20))
			if err != nil {
				httputil.WriteError(w, http.StatusBadRequest, "read error")
				return
			}

			if err := json.Unmarshal(data, &maFile); err != nil {
				httputil.WriteError(w, http.StatusBadRequest, "invalid maFile JSON")
				return
			}

			password = r.FormValue("password")
		} else {
			if !requireJSON(w, r) {
				return
			}
			var req struct {
				MaFile   MaFile `json:"ma_file"`
				Password string `json:"password"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				httputil.WriteError(w, http.StatusBadRequest, "invalid JSON")
				return
			}
			maFile = req.MaFile
			password = req.Password
		}

		if err := mgr.AddAccount(maFile, password); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}

		slog.Info("SDA: account added", "account", maFile.AccountName)
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"added": maFile.AccountName})
	}
}

func handleRemoveAccount() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limitBody(r)
		if !requireJSON(w, r) {
			return
		}

		mgr := getStoreFromContext(r)

		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "invalid JSON")
			return
		}

		if req.Name == "" {
			httputil.WriteError(w, http.StatusBadRequest, "name is required")
			return
		}

		if err := mgr.RemoveAccount(req.Name); err != nil {
			httputil.WriteError(w, http.StatusNotFound, err.Error())
			return
		}

		slog.Info("SDA: account removed", "account", req.Name)
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"removed": req.Name})
	}
}

func handleUpdatePassword() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limitBody(r)
		if !requireJSON(w, r) {
			return
		}

		mgr := getStoreFromContext(r)

		var req struct {
			Name     string `json:"name"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "invalid JSON")
			return
		}

		if err := mgr.UpdatePassword(req.Name, req.Password); err != nil {
			httputil.WriteError(w, http.StatusNotFound, err.Error())
			return
		}

		httputil.WriteJSON(w, http.StatusOK, map[string]string{"updated": req.Name})
	}
}

func handleAuthCode() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		mgr := getStoreFromContext(r)

		name := r.URL.Query().Get("name")
		if name == "" {
			httputil.WriteError(w, http.StatusBadRequest, "name parameter required")
			return
		}

		acc, ok := mgr.GetAccount(name)
		if !ok {
			httputil.WriteError(w, http.StatusNotFound, "account not found")
			return
		}

		code, remaining, err := GenerateAuthCode(acc.MaFile.SharedSecret)
		if err != nil {
			httputil.WriteInternalError(w, "generate code", err)
			return
		}

		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"name":           name,
			"auth_code":      code,
			"time_remaining": remaining,
		})
	}
}

// --- Login handler ---

func handleLogin() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limitBody(r)
		if !requireJSON(w, r) {
			return
		}

		mgr := getStoreFromContext(r)

		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "invalid JSON")
			return
		}

		if req.Name == "" {
			httputil.WriteError(w, http.StatusBadRequest, "name is required")
			return
		}

		loginTimesMu.Lock()
		if last, ok := loginTimes[req.Name]; ok {
			if time.Since(last) < LOGIN_COOLDOWN {
				loginTimesMu.Unlock()
				httputil.WriteError(w, http.StatusTooManyRequests, "login rate limited, wait 10s")
				return
			}
		}
		loginTimes[req.Name] = time.Now()
		loginTimesMu.Unlock()

		acc, ok := mgr.GetAccount(req.Name)
		if !ok {
			httputil.WriteError(w, http.StatusNotFound, "account not found")
			return
		}

		if acc.GetPassword() == "" {
			httputil.WriteError(w, http.StatusBadRequest, "password not set")
			return
		}

		if err := Login(acc, mgr); err != nil {
			httputil.WriteInternalError(w, "login failed", err)
			return
		}

		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"logged_in": req.Name,
			"steam_id":  acc.SteamID(),
		})
	}
}

// --- Confirmation handlers ---

func handleConfirmations() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		mgr := getStoreFromContext(r)

		name := r.URL.Query().Get("name")
		if name == "" {
			httputil.WriteError(w, http.StatusBadRequest, "name parameter required")
			return
		}

		acc, ok := mgr.GetAccount(name)
		if !ok {
			httputil.WriteError(w, http.StatusNotFound, "account not found")
			return
		}

		confs, err := GetConfirmations(acc, mgr)
		if err != nil {
			httputil.WriteInternalError(w, "get confirmations", err)
			return
		}

		httputil.WriteJSON(w, http.StatusOK, confs)
	}
}

func handleAcceptConfirmation() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limitBody(r)
		if !requireJSON(w, r) {
			return
		}

		mgr := getStoreFromContext(r)

		var req struct {
			Name  string `json:"name"`
			ID    string `json:"id"`
			Nonce string `json:"nonce"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "invalid JSON")
			return
		}

		if !validateNumericID(req.ID) {
			httputil.WriteError(w, http.StatusBadRequest, "invalid confirmation ID")
			return
		}

		acc, ok := mgr.GetAccount(req.Name)
		if !ok {
			httputil.WriteError(w, http.StatusNotFound, "account not found")
			return
		}

		if err := RespondToConfirmation(acc, mgr, req.ID, req.Nonce, true); err != nil {
			httputil.WriteInternalError(w, "accept", err)
			return
		}

		httputil.WriteJSON(w, http.StatusOK, map[string]string{"accepted": req.ID})
	}
}

func handleDeclineConfirmation() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limitBody(r)
		if !requireJSON(w, r) {
			return
		}

		mgr := getStoreFromContext(r)

		var req struct {
			Name  string `json:"name"`
			ID    string `json:"id"`
			Nonce string `json:"nonce"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "invalid JSON")
			return
		}

		if !validateNumericID(req.ID) {
			httputil.WriteError(w, http.StatusBadRequest, "invalid confirmation ID")
			return
		}

		acc, ok := mgr.GetAccount(req.Name)
		if !ok {
			httputil.WriteError(w, http.StatusNotFound, "account not found")
			return
		}

		if err := RespondToConfirmation(acc, mgr, req.ID, req.Nonce, false); err != nil {
			httputil.WriteInternalError(w, "decline", err)
			return
		}

		httputil.WriteJSON(w, http.StatusOK, map[string]string{"declined": req.ID})
	}
}

func handleAcceptAllConfirmations() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limitBody(r)
		if !requireJSON(w, r) {
			return
		}

		mgr := getStoreFromContext(r)

		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "invalid JSON")
			return
		}

		acc, ok := mgr.GetAccount(req.Name)
		if !ok {
			httputil.WriteError(w, http.StatusNotFound, "account not found")
			return
		}

		confs, err := GetConfirmations(acc, mgr)
		if err != nil {
			httputil.WriteInternalError(w, "get confirmations", err)
			return
		}

		if len(confs) == 0 {
			httputil.WriteJSON(w, http.StatusOK, map[string]any{"accepted": 0})
			return
		}

		if err := RespondToAllConfirmations(acc, mgr, confs, true); err != nil {
			httputil.WriteInternalError(w, "accept all", err)
			return
		}

		httputil.WriteJSON(w, http.StatusOK, map[string]any{"accepted": len(confs)})
	}
}

// --- Trade handlers ---

func handleTrades() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		mgr := getStoreFromContext(r)

		name := r.URL.Query().Get("name")
		if name == "" {
			httputil.WriteError(w, http.StatusBadRequest, "name parameter required")
			return
		}

		acc, ok := mgr.GetAccount(name)
		if !ok {
			httputil.WriteError(w, http.StatusNotFound, "account not found")
			return
		}

		trades, err := GetTradeOffers(acc, mgr)
		if err != nil {
			httputil.WriteInternalError(w, "get trades", err)
			return
		}

		httputil.WriteJSON(w, http.StatusOK, trades)
	}
}

func handleAcceptTrade() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limitBody(r)
		if !requireJSON(w, r) {
			return
		}

		mgr := getStoreFromContext(r)

		var req struct {
			Name         string `json:"name"`
			TradeOfferID string `json:"trade_offer_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "invalid JSON")
			return
		}

		if !validateNumericID(req.TradeOfferID) {
			httputil.WriteError(w, http.StatusBadRequest, "invalid trade offer ID")
			return
		}

		acc, ok := mgr.GetAccount(req.Name)
		if !ok {
			httputil.WriteError(w, http.StatusNotFound, "account not found")
			return
		}

		if err := AcceptTradeOffer(acc, mgr, req.TradeOfferID); err != nil {
			httputil.WriteInternalError(w, "accept trade", err)
			return
		}

		httputil.WriteJSON(w, http.StatusOK, map[string]string{"accepted": req.TradeOfferID})
	}
}

func handleDeclineTrade() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limitBody(r)
		if !requireJSON(w, r) {
			return
		}

		mgr := getStoreFromContext(r)

		var req struct {
			Name         string `json:"name"`
			TradeOfferID string `json:"trade_offer_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "invalid JSON")
			return
		}

		if !validateNumericID(req.TradeOfferID) {
			httputil.WriteError(w, http.StatusBadRequest, "invalid trade offer ID")
			return
		}

		acc, ok := mgr.GetAccount(req.Name)
		if !ok {
			httputil.WriteError(w, http.StatusNotFound, "account not found")
			return
		}

		if err := DeclineTradeOffer(acc, mgr, req.TradeOfferID); err != nil {
			httputil.WriteInternalError(w, "decline trade", err)
			return
		}

		httputil.WriteJSON(w, http.StatusOK, map[string]string{"declined": req.TradeOfferID})
	}
}

// --- User management endpoints (admin-only) ---

func handleMe() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		user := getUserFromContext(r)
		if user == nil {
			httputil.WriteError(w, http.StatusUnauthorized, "not authenticated")
			return
		}

		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"telegram_id": user.TelegramID,
			"login":       user.Login,
			"display":     user.DisplayName(),
			"role":        user.Role,
			"accounts":    user.Accounts,
		})
	}
}

func handleUsers(users *auth.UserManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		httputil.WriteJSON(w, http.StatusOK, users.ListUsers())
	}
}

func handleAddUser(users *auth.UserManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limitBody(r)
		if !requireJSON(w, r) {
			return
		}

		var req struct {
			TelegramID int64    `json:"telegram_id"`
			Accounts   []string `json:"accounts"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "invalid JSON")
			return
		}

		if req.TelegramID == 0 {
			httputil.WriteError(w, http.StatusBadRequest, "telegram_id is required")
			return
		}

		apiKey, err := users.AddUser(req.TelegramID, req.Accounts)
		if err != nil {
			httputil.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}

		slog.Info("SDA: user added")
		httputil.WriteJSON(w, http.StatusOK, map[string]string{
			"api_key": apiKey,
		})
	}
}

func handleRemoveUser(users *auth.UserManager, coord *auth.StoreCoordinator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limitBody(r)
		if !requireJSON(w, r) {
			return
		}

		var req struct {
			TelegramID int64 `json:"telegram_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "invalid JSON")
			return
		}

		storeID, err := users.RemoveUser(req.TelegramID)
		if err != nil {
			httputil.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}

		// Full tenant purge: trading (accounts/purchases/sales/fees) + SDA + dek.enc.
		coord.PurgeTenant(storeID)

		slog.Info("SDA: user removed")
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"removed": fmt.Sprintf("%d", req.TelegramID)})
	}
}

func handleUpdateUser(users *auth.UserManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limitBody(r)
		if !requireJSON(w, r) {
			return
		}

		var req struct {
			TelegramID int64    `json:"telegram_id"`
			Accounts   []string `json:"accounts"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "invalid JSON")
			return
		}

		if req.TelegramID == 0 {
			httputil.WriteError(w, http.StatusBadRequest, "telegram_id is required")
			return
		}

		// The user changes their own login via /setlogin in the bot — admins don't touch it here.
		if err := users.UpdateAccounts(req.TelegramID, req.Accounts); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}

		httputil.WriteJSON(w, http.StatusOK, map[string]string{"updated": fmt.Sprintf("%d", req.TelegramID)})
	}
}

// Key rotation lives in auth.StoreCoordinator.RotateKey, called from the Telegram bot (/newkey).
// It's no longer duplicated here.
