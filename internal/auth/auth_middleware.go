package auth

import (
	"net/http"

	"gws-prod/internal/crypto"
	"gws-prod/internal/httputil"
	"gws-prod/internal/importtoken"
	"gws-prod/internal/session"
)

// Authenticator is a middleware factory with captured dependencies.
// Created once at server startup and wraps handlers.
type Authenticator struct {
	users        *UserManager
	sessions     *session.Store
	dek          *crypto.DEKCache
	importTokens *importtoken.Store
}

func NewAuthenticator(users *UserManager, sessions *session.Store, dek *crypto.DEKCache, importTokens *importtoken.Store) *Authenticator {
	return &Authenticator{users: users, sessions: sessions, dek: dek, importTokens: importTokens}
}

// Require is the middleware. It resolves auth (cookie OR X-API-Key), builds AuthCtx{User,Cipher,SID},
// and stores it in r.Context() via WithAuth. On failure it writes 401 and does not call next.
//
// Handlers read the result via FromCtx(r.Context()).
func (a *Authenticator) Require(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ac := a.resolve(w, r)
		if ac == nil {
			// resolve() already wrote the response.
			return
		}
		// Scoped principals (import token) are not allowed on regular endpoints — secure-by-default.
		if ac.Scope != "" {
			httputil.WriteError(w, http.StatusForbidden, "scoped credential not allowed here")
			return
		}
		r = r.WithContext(WithAuth(r.Context(), ac))
		next(w, r)
	}
}

// RequireImport is the middleware for import endpoints. It allows a full principal
// (cookie/X-API-Key) OR an import-scoped extension token; any other scope is rejected.
func (a *Authenticator) RequireImport(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// On import endpoints X-Import-Token takes priority over the cookie: the extension
		// explicitly presents a token, and its label/identity are what we need (ResolveLiveAccount).
		// Resolving by cookie (user logged into the site in the same browser — cookie rides along)
		// leaves TokenLabel empty and the instance name unset. So the token comes first.
		var ac *AuthCtx
		if tok := r.Header.Get("X-Import-Token"); tok != "" {
			ac = a.resolveImportToken(tok)
			if ac == nil {
				httputil.WriteError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
		} else {
			ac = a.resolve(w, r)
			if ac == nil {
				return
			}
		}
		if ac.Scope != "" && ac.Scope != ScopeImport {
			httputil.WriteError(w, http.StatusForbidden, "credential not allowed here")
			return
		}
		r = r.WithContext(WithAuth(r.Context(), ac))
		next(w, r)
	}
}

// RequireAdmin is the same as Require but additionally checks user.IsAdmin().
func (a *Authenticator) RequireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return a.Require(func(w http.ResponseWriter, r *http.Request) {
		ac := FromCtx(r.Context())
		if ac == nil || !ac.User.IsAdmin() {
			httputil.WriteError(w, http.StatusForbidden, "admin only")
			return
		}
		next(w, r)
	})
}

// resolve is the main auth function. Returns AuthCtx OR nil plus a written response.
func (a *Authenticator) resolve(w http.ResponseWriter, r *http.Request) *AuthCtx {
	// 1. Cookie path
	if c, err := r.Cookie(SessionCookieName); err == nil && c.Value != "" {
		if ac := a.resolveCookie(c.Value); ac != nil {
			return ac
		}
	}

	// 2. X-Import-Token path (browser extension, scope=import)
	if tok := r.Header.Get("X-Import-Token"); tok != "" {
		if ac := a.resolveImportToken(tok); ac != nil {
			return ac
		}
		httputil.WriteError(w, http.StatusUnauthorized, "unauthorized")
		return nil
	}

	// 3. X-API-Key path (machine-to-machine fallback)
	apiKey := r.Header.Get("X-API-Key")
	if apiKey != "" {
		if ac := a.resolveAPIKey(w, r, apiKey); ac != nil {
			return ac
		}
		// resolveAPIKey already wrote the response (rate limit / unauthorized)
		return nil
	}

	httputil.WriteError(w, http.StatusUnauthorized, "unauthorized")
	return nil
}

// resolveCookie decodes session → user → cipher. No rate-limit side effects.
// Returns nil if the session is expired/invalid — the caller then falls through to 401.
func (a *Authenticator) resolveCookie(sessionID string) *AuthCtx {
	sess := a.sessions.Get(sessionID)
	if sess == nil {
		return nil
	}
	user := a.users.findByHash(sess.UserHash)
	if user == nil {
		// orphan session — the user no longer exists
		_ = a.sessions.Delete(sessionID)
		return nil
	}
	dek, err := a.sessions.GetDEK(sess)
	if err != nil {
		return nil
	}
	defer crypto.Wipe(dek)

	cipher, err := crypto.NewCryptoManagerFromKey(dek)
	if err != nil {
		return nil
	}
	a.users.TouchAccessByHash(user.APIKeyHash, sess.IP)

	return &AuthCtx{
		User:   user,
		Cipher: cipher,
		SID:    crypto.StoreIDFromHash(user.APIKeyHash),
	}
}

// resolveImportToken is the extension path. Resolves import token → DEK → cipher, scope=import.
// No rate-limit (256-bit bearer token, brute force is infeasible); no side effects on the response.
func (a *Authenticator) resolveImportToken(token string) *AuthCtx {
	if a.importTokens == nil {
		return nil
	}
	tok := a.importTokens.Resolve(token)
	if tok == nil {
		return nil
	}
	user := a.users.findByHash(tok.UserHash)
	if user == nil {
		// token outlived the user / key rotation — dead, clean it up
		_ = a.importTokens.DeleteAllForUser(tok.UserHash)
		return nil
	}
	dek, err := a.importTokens.GetDEK(tok)
	if err != nil {
		return nil
	}
	defer crypto.Wipe(dek)

	cipher, err := crypto.NewCryptoManagerFromKey(dek)
	if err != nil {
		return nil
	}

	return &AuthCtx{
		User:        user,
		Cipher:      cipher,
		SID:         crypto.StoreIDFromHash(user.APIKeyHash),
		Scope:       ScopeImport,
		TokenLabel:  tok.Label,
		TokenIDHash: tok.IDHash(),
	}
}

// resolveAPIKey is the machine path. Applies rate-limiting.
// On failure it writes the response and returns nil.
func (a *Authenticator) resolveAPIKey(w http.ResponseWriter, r *http.Request, apiKey string) *AuthCtx {
	ip := ExtractIP(r)
	if isRateLimited(ip) {
		Audit(ActionAuthRateLimit, "ip_hash", hashIP(ip))
		httputil.WriteError(w, http.StatusTooManyRequests, "too many failed auth attempts")
		return nil
	}

	user := a.users.ResolveKey(apiKey)
	if user == nil {
		recordAuthFailure(ip)
		httputil.WriteError(w, http.StatusUnauthorized, "unauthorized")
		return nil
	}

	cipher, err := a.dek.GetCipher(apiKey)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "internal error")
		return nil
	}

	a.users.TouchAccessByHash(user.APIKeyHash, ip)

	return &AuthCtx{
		User:   user,
		Cipher: cipher,
		SID:    crypto.StoreIDFromHash(user.APIKeyHash),
	}
}
