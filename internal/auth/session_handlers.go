package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"gws-prod/internal/crypto"
	"gws-prod/internal/httputil"
	"gws-prod/internal/session"
)

// sessionIDHash — public session identifier for UI/revoke that does NOT leak the token itself
// (previously we exposed the raw first 8 chars of the live token and revoked by prefix).
func sessionIDHash(id string) string {
	h := sha256.Sum256([]byte(id))
	return hex.EncodeToString(h[:])[:16]
}

const (
	// SessionCookieName — name of the HttpOnly cookie holding the session_id.
	SessionCookieName = "gws_session"
)

// LoginApprover — step-up login confirmation from a new IP via Telegram (implements
// telegram.Notifier). nil = step disabled (no bot) → login without a second factor.
type LoginApprover interface {
	SendLoginApproval(user *User, ip, challengeID string)
}

// Known per-user login IPs (in-memory). Reset on restart — then the first login from each IP
// requires confirmation once (acceptable). IP hashes are stored, not raw IPs.
var (
	knownLoginMu sync.Mutex
	knownLoginIP = map[string]map[string]struct{}{} // userHash → set(ipHash)
)

const maxKnownIPsPerUser = 50

// loginIPKnown — whether we've already seen this IP for the user (read-only).
func loginIPKnown(userHash, ip string) bool {
	h := hashIP(ip)
	knownLoginMu.Lock()
	defer knownLoginMu.Unlock()
	if set := knownLoginIP[userHash]; set != nil {
		_, ok := set[h]
		return ok
	}
	return false
}

// rememberLoginIP — record an IP as trusted (call ONLY after a successful login).
func rememberLoginIP(userHash, ip string) {
	h := hashIP(ip)
	knownLoginMu.Lock()
	defer knownLoginMu.Unlock()
	set := knownLoginIP[userHash]
	if set == nil {
		set = make(map[string]struct{})
		knownLoginIP[userHash] = set
	}
	if len(set) >= maxKnownIPsPerUser {
		for k := range set { // bound: drop an arbitrary one (rarely reached)
			delete(set, k)
			break
		}
	}
	set[h] = struct{}{}
}

// RegisterSessionRoutes registers the /api/auth/* endpoints.
//
//	/login  — open (no middleware), creates a session
//	/logout — open, invalidates the cookie
//	/me, /sessions, /sessions/revoke — behind AuthMiddleware, read AuthCtx from ctx
func RegisterSessionRoutes(mux *http.ServeMux, users *UserManager, sessions *session.Store, dek *crypto.DEKCache, authn *Authenticator, alerter LoginApprover, challenges *LoginChallenges) {
	mux.HandleFunc("/api/auth/login", handleLogin(users, sessions, dek, alerter, challenges))
	mux.HandleFunc("/api/auth/logout", handleLogout(sessions))
	mux.HandleFunc("/api/auth/me", authn.Require(handleMe))
	mux.HandleFunc("/api/auth/sessions", authn.Require(handleSessionsList(sessions)))
	mux.HandleFunc("/api/auth/sessions/revoke", authn.Require(handleSessionsRevoke(sessions)))
	// API key rotation lives in the Telegram bot (/newkey), not the web.
}

func handleLogin(users *UserManager, sessions *session.Store, dek *crypto.DEKCache, alerter LoginApprover, challenges *LoginChallenges) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		ip := ExtractIP(r)
		if isRateLimited(ip) {
			Audit(ActionAuthRateLimit, "ip_hash", hashIP(ip))
			httputil.WriteError(w, http.StatusTooManyRequests, "too many failed auth attempts")
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 8<<10) // pre-auth: hard body limit against memory DoS
		var req struct {
			Login  string `json:"login"`
			APIKey string `json:"api_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			recordAuthFailure(ip)
			httputil.WriteError(w, http.StatusBadRequest, "invalid request")
			return
		}

		const unauthorizedMsg = "invalid login or api key"

		login := strings.ToLower(strings.TrimSpace(req.Login))
		if login == "" || req.APIKey == "" {
			recordAuthFailure(ip)
			httputil.WriteError(w, http.StatusUnauthorized, unauthorizedMsg)
			return
		}

		user := users.ResolveByLogin(login)
		if user == nil {
			recordAuthFailure(ip)
			httputil.WriteError(w, http.StatusUnauthorized, unauthorizedMsg)
			return
		}

		// Constant-time hash compare.
		expected := []byte(user.APIKeyHash)
		got := []byte(crypto.HashAPIKey(req.APIKey))
		if subtle.ConstantTimeCompare(expected, got) != 1 {
			recordAuthFailure(ip)
			httputil.WriteError(w, http.StatusUnauthorized, unauthorizedMsg)
			return
		}

		// Unwrap the DEK via apiKey (Argon2id) — it goes into the session encrypted under the master KEK.
		// After this the apiKey is no longer needed and is wiped from memory.
		dekBytes, err := dek.GetDEK(req.APIKey)
		if err != nil {
			slog.Error("dek unwrap", "err", err)
			httputil.WriteError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer crypto.Wipe(dekBytes)

		ua := r.Header.Get("User-Agent")
		if len(ua) > 256 {
			ua = ua[:256]
		}

		// Step-up: a login from a NEW IP requires confirmation in Telegram (a second factor on top of the key).
		// Only active if the bot is configured and the user has a tg_id; otherwise a normal login (no lockout).
		if alerter != nil && challenges != nil && user.TelegramID != 0 && !loginIPKnown(user.APIKeyHash, ip) {
			id, ch := challenges.Create(user.TelegramID)
			alerter.SendLoginApproval(user, ip, id)
			select {
			case ok := <-ch:
				if !ok {
					Audit("auth.login_denied", "tg_id_hash", hashTelegramID(user.TelegramID))
					httputil.WriteError(w, http.StatusUnauthorized, "login not approved")
					return
				}
			case <-time.After(2 * time.Minute):
				challenges.Cancel(id)
				httputil.WriteError(w, http.StatusRequestTimeout, "approval timed out — try again")
				return
			}
		}

		sid, err := sessions.Create(user.APIKeyHash, dekBytes, ip, ua)
		if err != nil {
			slog.Error("session create", "err", err)
			httputil.WriteError(w, http.StatusInternalServerError, "internal error")
			return
		}

		users.TouchAccessByHash(user.APIKeyHash, ip)
		rememberLoginIP(user.APIKeyHash, ip) // IP trusted only after a successful login
		setSessionCookie(w, sid)

		Audit("auth.login", "tg_id_hash", hashTelegramID(user.TelegramID))
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"login":   user.Login,
			"display": user.DisplayName(),
			"role":    user.Role,
		})
	}
}

func handleLogout(sessions *session.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		c, err := r.Cookie(SessionCookieName)
		if err == nil && c.Value != "" {
			_ = sessions.Delete(c.Value)
		}
		clearSessionCookie(w)
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// handleMe — behind AuthMiddleware, reads AuthCtx from the context.
func handleMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := FromCtx(r.Context())
	if ac == nil {
		httputil.WriteError(w, http.StatusUnauthorized, "not authenticated")
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"login":       ac.User.Login,
		"display":     ac.User.DisplayName(),
		"role":        ac.User.Role,
		"telegram_id": ac.User.TelegramID,
	})
}

func handleSessionsList(sessions *session.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		ac := FromCtx(r.Context())
		if ac == nil {
			httputil.WriteError(w, http.StatusUnauthorized, "not authenticated")
			return
		}

		curCookie, _ := r.Cookie(SessionCookieName)
		curID := ""
		if curCookie != nil {
			curID = curCookie.Value
		}

		list := sessions.ListForUser(ac.User.APIKeyHash)
		out := make([]map[string]any, 0, len(list))
		for _, s := range list {
			idHash := sessionIDHash(s.ID)
			out = append(out, map[string]any{
				"id":         idHash,
				"id_hash":    idHash,
				"created_at": s.CreatedAt.Format(time.RFC3339),
				"last_seen":  s.LastSeen.Format(time.RFC3339),
				"ip":         s.IP,
				"user_agent": s.UserAgent,
				"current":    s.ID == curID,
			})
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"sessions": out})
	}
}

func handleSessionsRevoke(sessions *session.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		ac := FromCtx(r.Context())
		if ac == nil {
			httputil.WriteError(w, http.StatusUnauthorized, "not authenticated")
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		var req struct {
			IDHash string `json:"id_hash"`
			All    bool   `json:"all"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "invalid request")
			return
		}

		curCookie, _ := r.Cookie(SessionCookieName)
		curID := ""
		if curCookie != nil {
			curID = curCookie.Value
		}

		if req.All {
			list := sessions.ListForUser(ac.User.APIKeyHash)
			for _, s := range list {
				if s.ID == curID {
					continue
				}
				_ = sessions.Delete(s.ID)
			}
			httputil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}

		if req.IDHash == "" {
			httputil.WriteError(w, http.StatusBadRequest, "id_hash required")
			return
		}
		list := sessions.ListForUser(ac.User.APIKeyHash)
		for _, s := range list {
			if sessionIDHash(s.ID) == req.IDHash { // exact hash match, not a token prefix
				_ = sessions.Delete(s.ID)
				httputil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
				return
			}
		}
		httputil.WriteError(w, http.StatusNotFound, "session not found")
	}
}

func setSessionCookie(w http.ResponseWriter, sid string) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    sid,
		Path:     "/",
		HttpOnly: true,                    // JS cannot read it (XSS-safe)
		Secure:   isHTTPS(),               // HTTPS only in prod
		SameSite: http.SameSiteStrictMode, // CSRF protection
		MaxAge:   int(session.IdleTTL.Seconds()),
	})
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

// isHTTPS — returns false in local dev (HTTP loopback). In prod it must be true.
// Can be set explicitly via GWS_FORCE_SECURE_COOKIE=1.
func isHTTPS() bool {
	// Simple switch: env override. Defaults to false for dev.
	return forceSecureCookie
}

var forceSecureCookie = false

// EnableSecureCookies forces Secure=true (for prod behind a reverse proxy).
func EnableSecureCookies() {
	forceSecureCookie = true
}

// === Errors ===
var ErrSessionInvalid = errors.New("session invalid")
