package accounts

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"gws-prod/internal/auth"
	"gws-prod/internal/httputil"
)

// RegisterRoutes wires up the API endpoints for trading accounts.
// Auth and cipher resolution happen in authn.Require — the handler pulls them via FromCtx.
// SkinCounter returns per-account record counts: out[accountID][platform] = N.
// Injected from main.go (closed over tradeRegistry) so accounts doesn't import sync (import cycle).
type SkinCounter func(ac *auth.AuthCtx) (map[string]map[string]int, error)

// MoneyTotaler returns per-account totals in cents: out[accountID] = [bought, sold].
type MoneyTotaler func(ac *auth.AuthCtx) (map[string][2]int, error)

func RegisterRoutes(mux *http.ServeMux, registry *AccountRegistry, authn *auth.Authenticator, counter SkinCounter, totaler MoneyTotaler) {
	withStore := func(handler func(http.ResponseWriter, *http.Request, *AccountStore)) http.HandlerFunc {
		return authn.Require(func(w http.ResponseWriter, r *http.Request) {
			ac := auth.FromCtx(r.Context())
			store, err := registry.GetStore(ac.SID, ac.Cipher)
			if err != nil {
				httputil.WriteInternalError(w, "load store", err)
				return
			}
			handler(w, r, store)
		})
	}

	mux.HandleFunc("/api/accounts", withStore(func(w http.ResponseWriter, r *http.Request, store *AccountStore) {
		handleAccounts(w, r, store, counter, totaler)
	}))
	mux.HandleFunc("/api/accounts/test", withStore(handleTestCredentials))
}

// handleAccounts — CRUD for trading accounts
func handleAccounts(w http.ResponseWriter, r *http.Request, store *AccountStore, counter SkinCounter, totaler MoneyTotaler) {
	switch r.Method {
	case http.MethodGet:
		handleListAccounts(w, r, store, counter, totaler)
	case http.MethodPost:
		handleAddAccount(w, r, store)
	case http.MethodPut:
		handleUpdateAccount(w, r, store)
	case http.MethodDelete:
		handleDeleteAccount(w, r, store)
	default:
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleListAccounts — GET /api/accounts
func handleListAccounts(w http.ResponseWriter, r *http.Request, store *AccountStore, counter SkinCounter, totaler MoneyTotaler) {
	list := store.List()
	ac := auth.FromCtx(r.Context())

	// Attach per-source record counts (as scraped)
	if counter != nil {
		if counts, err := counter(ac); err == nil {
			for i := range list {
				if c, ok := counts[list[i].ID]; ok {
					list[i].SkinCounts = c
				}
			}
		}
	}

	// Buy/sell totals (cents, fees excluded)
	if totaler != nil {
		if totals, err := totaler(ac); err == nil {
			for i := range list {
				if t, ok := totals[list[i].ID]; ok {
					list[i].TotalBought = t[0]
					list[i].TotalSold = t[1]
				}
			}
		}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"accounts": list,
	})
}

// handleAddAccount — POST /api/accounts
func handleAddAccount(w http.ResponseWriter, r *http.Request, store *AccountStore) {
	var req struct {
		Name      string           `json:"name"`
		Proxy     string           `json:"proxy"`
		Platforms MultiCredentials `json:"platforms"`
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}

	if err := json.Unmarshal(body, &req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}

	// Validate: at least one platform with all required fields
	if err := validateMultiCredentials(&req.Platforms, false); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Proxy is mandatory for server-side platforms: account-level or per-instance override
	req.Platforms.EnsureIDs()
	if req.Platforms.MissingProxy(req.Proxy) {
		httputil.WriteError(w, http.StatusBadRequest, "proxy required: set account proxy or per-instance proxy for each CSFloat/DMarket/CS.Money instance")
		return
	}

	acc, err := store.Add(req.Name, req.Proxy, req.Platforms)
	if err != nil {
		httputil.WriteInternalError(w, "accounts handler", err)
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, map[string]any{
		"account": acc.ToInfo(),
	})
}

// handleUpdateAccount — PUT /api/accounts
func handleUpdateAccount(w http.ResponseWriter, r *http.Request, store *AccountStore) {
	var req struct {
		ID         string            `json:"id"`
		Name       string            `json:"name,omitempty"`
		Proxy      *string           `json:"proxy,omitempty"`
		Platforms  *MultiCredentials `json:"platforms,omitempty"`
		SyncConfig *SyncConfig       `json:"sync_config,omitempty"`
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}

	if err := json.Unmarshal(body, &req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}

	if req.ID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "id is required")
		return
	}

	existing, ok := store.Get(req.ID)
	if !ok {
		httputil.WriteError(w, http.StatusNotFound, "account not found")
		return
	}

	// Resolve with keep-semantics: an id without fields keeps the stored instance,
	// instances with fields are set/created, and unmentioned ones are removed.
	var finalPlatforms *MultiCredentials
	if req.Platforms != nil {
		resolved := req.Platforms.Resolve(&existing.Platforms)
		if err := validateMultiCredentials(&resolved, false); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		finalPlatforms = &resolved
	}

	// The proxy is returned to the client masked (ToInfo). If we get the mask placeholder back,
	// the field wasn't edited → leave it alone (nil = keep stored in store.Update).
	if req.Proxy != nil && isMaskedProxy(*req.Proxy) {
		req.Proxy = nil
	}

	// Proxy is mandatory if the resulting account will have server-side platforms
	finalProxy := existing.Proxy
	if req.Proxy != nil {
		finalProxy = *req.Proxy
	}
	checkPlatforms := existing.Platforms
	if finalPlatforms != nil {
		checkPlatforms = *finalPlatforms
	}
	if checkPlatforms.MissingProxy(finalProxy) {
		httputil.WriteError(w, http.StatusBadRequest, "proxy required: set account proxy or per-instance proxy for each CSFloat/DMarket/CS.Money instance")
		return
	}

	if err := store.Update(req.ID, req.Name, req.Proxy, finalPlatforms, req.SyncConfig); err != nil {
		httputil.WriteInternalError(w, "accounts handler", err)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

// handleDeleteAccount — DELETE /api/accounts?id=X
func handleDeleteAccount(w http.ResponseWriter, r *http.Request, store *AccountStore) {
	id := r.URL.Query().Get("id")
	if id == "" {
		httputil.WriteError(w, http.StatusBadRequest, "id is required")
		return
	}

	if err := store.Remove(id); err != nil {
		httputil.WriteError(w, http.StatusNotFound, err.Error())
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// handleTestCredentials — POST /api/accounts/test
func handleTestCredentials(w http.ResponseWriter, r *http.Request, store *AccountStore) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		// AccountID — optional: re-test stored credentials (edit mode / account card)
		AccountID string           `json:"account_id,omitempty"`
		Platforms MultiCredentials `json:"platforms"`
		Proxy     string           `json:"proxy,omitempty"`
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}

	if err := json.Unmarshal(body, &req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}

	proxy := req.Proxy
	if isMaskedProxy(proxy) {
		proxy = "" // mask placeholder → resolved to the stored account proxy below
	}
	if req.AccountID != "" {
		acc, ok := store.Get(req.AccountID)
		if !ok {
			httputil.WriteError(w, http.StatusNotFound, "account not found")
			return
		}
		if !req.Platforms.HasAny() && len(req.Platforms.InstanceIDs()) == 0 {
			// Empty request = test every stored instance
			req.Platforms = acc.Platforms
		} else {
			// Instances with an id but no fields resolve to the stored credentials
			req.Platforms = req.Platforms.Resolve(&acc.Platforms)
		}
		if proxy == "" {
			proxy = acc.Proxy
		}
	}

	if err := validateMultiCredentials(&req.Platforms, false); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}

	results := LiveTestCredentials(r.Context(), &req.Platforms, proxy)

	// For an existing account, persist the health result
	if req.AccountID != "" {
		applyHealthResults(store, req.AccountID, results)
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"results": results,
	})
}

// validateMultiCredentials checks that credentials are well-formed.
// isUpdate=false: at least one platform is required, all fields must be filled.
// isUpdate=true: only the supplied platforms are checked (nil = leave untouched).
func validateMultiCredentials(mc *MultiCredentials, isUpdate bool) error {
	if !isUpdate && !mc.HasAny() {
		return fmt.Errorf("at least one platform is required")
	}

	// Live instances (synced via the browser extension) have no server-side secrets — skip them.
	for i, c := range mc.CSFloat {
		if c.IsLive() {
			continue
		}
		if c.APIKey == "" {
			return fmt.Errorf("csfloat[%d]: api_key is required", i)
		}
	}

	for i, c := range mc.DMarket {
		if c.IsLive() {
			continue
		}
		if c.PublicKey == "" || c.PrivateKey == "" {
			return fmt.Errorf("dmarket[%d]: public_key and private_key are required", i)
		}
	}

	for i, c := range mc.CSMoney {
		if c.IsLive() {
			continue
		}
		if c.Cookie == "" {
			return fmt.Errorf("csmoney[%d]: cookie is required", i)
		}
		if c.UserAgent == "" {
			return fmt.Errorf("csmoney[%d]: user_agent is required", i)
		}
	}

	for i, c := range mc.Buff163 {
		if c.IsLive() {
			continue
		}
		if c.Cookie == "" {
			return fmt.Errorf("buff163[%d]: cookie is required", i)
		}
	}

	return nil
}
