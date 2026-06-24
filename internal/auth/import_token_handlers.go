package auth

import (
	"encoding/json"
	"net/http"
	"strings"

	"gws-prod/internal/crypto"
	"gws-prod/internal/httputil"
	"gws-prod/internal/importtoken"
	"gws-prod/internal/session"
)

// RegisterImportTokenRoutes — management of extension import tokens.
// All behind full cookie auth: minting requires a live web session (only there is the DEK available).
func RegisterImportTokenRoutes(mux *http.ServeMux, sessions *session.Store, importTokens *importtoken.Store, authn *Authenticator) {
	mux.HandleFunc("/api/auth/import-token", authn.Require(func(w http.ResponseWriter, r *http.Request) {
		handleMintImportToken(w, r, sessions, importTokens)
	}))
	mux.HandleFunc("/api/auth/import-tokens", authn.Require(func(w http.ResponseWriter, r *http.Request) {
		handleListImportTokens(w, r, importTokens)
	}))
	mux.HandleFunc("/api/auth/import-tokens/revoke", authn.Require(func(w http.ResponseWriter, r *http.Request) {
		handleRevokeImportToken(w, r, importTokens)
	}))
	mux.HandleFunc("/api/auth/import-tokens/rename", authn.Require(func(w http.ResponseWriter, r *http.Request) {
		handleRenameImportToken(w, r, importTokens)
	}))
}

// handleRenameImportToken — POST /api/auth/import-tokens/rename {id_hash, label}.
// Changes only the label (instance name in the UI). Scoped strictly to the authenticated user.
func handleRenameImportToken(w http.ResponseWriter, r *http.Request, importTokens *importtoken.Store) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := FromCtx(r.Context())

	var req struct {
		IDHash string `json:"id_hash"`
		Label  string `json:"label"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid request")
		return
	}
	if req.IDHash == "" {
		httputil.WriteError(w, http.StatusBadRequest, "id_hash required")
		return
	}
	label := strings.TrimSpace(req.Label)
	if len(label) > 64 {
		label = label[:64]
	}

	ok, err := importTokens.RenameByHash(ac.User.APIKeyHash, req.IDHash, label)
	if err != nil {
		httputil.WriteInternalError(w, "rename import token", err)
		return
	}
	if !ok {
		httputil.WriteError(w, http.StatusNotFound, "token not found")
		return
	}
	Audit("import_token.renamed", "tg_id_hash", hashTelegramID(ac.User.TelegramID))
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "label": label})
}

// handleMintImportToken — POST /api/auth/import-token {label?} → {token} (shown ONCE).
func handleMintImportToken(w http.ResponseWriter, r *http.Request, sessions *session.Store, importTokens *importtoken.Store) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := FromCtx(r.Context())

	// Minting requires a live cookie session: that's the only way the server has the user's DEK to write into the token.
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		httputil.WriteError(w, http.StatusBadRequest, "mint requires a web session (log in via the site)")
		return
	}
	sess := sessions.Get(c.Value)
	if sess == nil {
		httputil.WriteError(w, http.StatusUnauthorized, "session expired")
		return
	}

	var req struct {
		Label string `json:"label"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req) // label is optional
	if len(req.Label) > 64 {
		req.Label = req.Label[:64]
	}

	dek, err := sessions.GetDEK(sess)
	if err != nil {
		httputil.WriteInternalError(w, "get dek", err)
		return
	}
	defer crypto.Wipe(dek)

	token, err := importTokens.Create(ac.User.APIKeyHash, dek, req.Label)
	if err != nil {
		httputil.WriteInternalError(w, "create import token", err)
		return
	}

	Audit("import_token.created", "tg_id_hash", hashTelegramID(ac.User.TelegramID))

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"token": token,
		"label": req.Label,
	})
}

// handleListImportTokens — GET /api/auth/import-tokens → {tokens:[Info]} (no secrets).
func handleListImportTokens(w http.ResponseWriter, r *http.Request, importTokens *importtoken.Store) {
	if r.Method != http.MethodGet {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := FromCtx(r.Context())
	list := importTokens.ListForUser(ac.User.APIKeyHash)
	if list == nil {
		list = []importtoken.Info{}
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"tokens": list})
}

// handleRevokeImportToken — POST /api/auth/import-tokens/revoke {id_hash} | {all:true}.
func handleRevokeImportToken(w http.ResponseWriter, r *http.Request, importTokens *importtoken.Store) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := FromCtx(r.Context())

	var req struct {
		IDHash string `json:"id_hash"`
		All    bool   `json:"all"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid request")
		return
	}

	if req.All {
		if err := importTokens.DeleteAllForUser(ac.User.APIKeyHash); err != nil {
			httputil.WriteInternalError(w, "revoke all", err)
			return
		}
		Audit("import_token.revoked_all", "tg_id_hash", hashTelegramID(ac.User.TelegramID))
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok"})
		return
	}

	if req.IDHash == "" {
		httputil.WriteError(w, http.StatusBadRequest, "id_hash or all required")
		return
	}
	ok, err := importTokens.RevokeByHash(ac.User.APIKeyHash, req.IDHash)
	if err != nil {
		httputil.WriteInternalError(w, "revoke", err)
		return
	}
	if !ok {
		httputil.WriteError(w, http.StatusNotFound, "token not found")
		return
	}
	Audit("import_token.revoked", "tg_id_hash", hashTelegramID(ac.User.TelegramID))
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}
