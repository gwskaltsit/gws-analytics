package sync

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"gws-prod/internal/accounts"
	"gws-prod/internal/auth"
	"gws-prod/internal/httputil"
	"gws-prod/internal/platforms/buff163"
	"gws-prod/internal/platforms/csmoney"
	"gws-prod/internal/platforms/youpin"
)

// RegisterRoutes registers the sync API endpoints. authn.Require puts the AuthCtx into ctx.
func RegisterRoutes(mux *http.ServeMux, orchestrator *SyncOrchestrator, acctRegistry *accounts.AccountRegistry, authn *auth.Authenticator, tradeRegistry *TradeStoreRegistry) {
	mux.HandleFunc("/api/sync/account", authn.Require(func(w http.ResponseWriter, r *http.Request) {
		handleSyncAccount(w, r, orchestrator, acctRegistry, tradeRegistry)
	}))

	mux.HandleFunc("/api/sync/instance", authn.Require(func(w http.ResponseWriter, r *http.Request) {
		handleSyncInstance(w, r, orchestrator, acctRegistry, tradeRegistry)
	}))

	mux.HandleFunc("/api/sync/instance-config", authn.Require(func(w http.ResponseWriter, r *http.Request) {
		handleSyncInstanceConfig(w, r, acctRegistry)
	}))

	mux.HandleFunc("/api/sync/all", authn.Require(func(w http.ResponseWriter, r *http.Request) {
		handleSyncAll(w, r, orchestrator, acctRegistry, tradeRegistry)
	}))

	mux.HandleFunc("/api/sync/progress", authn.Require(func(w http.ResponseWriter, r *http.Request) {
		handleSyncProgress(w, r, orchestrator)
	}))

	mux.HandleFunc("/api/import/buff", authn.RequireImport(func(w http.ResponseWriter, r *http.Request) {
		handleBuffImport(w, r, acctRegistry, tradeRegistry)
	}))

	mux.HandleFunc("/api/import/csmoney", authn.RequireImport(func(w http.ResponseWriter, r *http.Request) {
		handleCSMoneyImport(w, r, acctRegistry, tradeRegistry)
	}))

	mux.HandleFunc("/api/import/youpin", authn.RequireImport(func(w http.ResponseWriter, r *http.Request) {
		handleYouPinImport(w, r, acctRegistry, tradeRegistry)
	}))

	mux.HandleFunc("/api/accounts/move-instance", authn.Require(func(w http.ResponseWriter, r *http.Request) {
		handleMoveInstance(w, r, auth.FromCtx(r.Context()), acctRegistry, tradeRegistry)
	}))
	mux.HandleFunc("/api/sync/plan", authn.RequireImport(func(w http.ResponseWriter, r *http.Request) {
		handleSyncPlan(w, r, acctRegistry, tradeRegistry)
	}))

	// whoami — the extension looks up its import token's label (the name set in Settings)
	// to show "which token is pasted" in the popup. No secrets.
	mux.HandleFunc("/api/import/whoami", authn.RequireImport(func(w http.ResponseWriter, r *http.Request) {
		ac := auth.FromCtx(r.Context())
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"label": ac.TokenLabel})
	}))
}

// handleSyncAccount handles POST /api/sync/account?id=X
func handleSyncAccount(w http.ResponseWriter, r *http.Request, orchestrator *SyncOrchestrator, acctRegistry *accounts.AccountRegistry, tradeRegistry *TradeStoreRegistry) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := auth.FromCtx(r.Context())

	accountID := r.URL.Query().Get("id")
	if accountID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "id is required")
		return
	}

	acctStore, err := acctRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "load account store", err)
		return
	}

	account, ok := acctStore.Get(accountID)
	if !ok {
		httputil.WriteError(w, http.StatusNotFound, "account not found")
		return
	}

	tradeStore, err := tradeRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "trade store", err)
		return
	}

	if err := orchestrator.SyncAccount(ac.SID, account, tradeStore, acctStore); err != nil {
		httputil.WriteError(w, http.StatusConflict, err.Error())
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{
		"status":  "started",
		"message": fmt.Sprintf("Sync for %s started", account.Name),
	})
}

// handleSyncInstance handles POST /api/sync/instance?account_id&platform&instance_id&full=1
// Syncs exactly one server instance. full=1 → hard sync (full depth, ignore the cursor).
func handleSyncInstance(w http.ResponseWriter, r *http.Request, orchestrator *SyncOrchestrator, acctRegistry *accounts.AccountRegistry, tradeRegistry *TradeStoreRegistry) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := auth.FromCtx(r.Context())

	q := r.URL.Query()
	accountID := q.Get("account_id")
	platform := q.Get("platform")
	instanceID := q.Get("instance_id")
	full := q.Get("full") == "1" || q.Get("full") == "true"
	if accountID == "" || platform == "" || instanceID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "account_id, platform, instance_id are required")
		return
	}

	acctStore, err := acctRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "load account store", err)
		return
	}
	account, ok := acctStore.Get(accountID)
	if !ok {
		httputil.WriteError(w, http.StatusNotFound, "account not found")
		return
	}
	tradeStore, err := tradeRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "trade store", err)
		return
	}

	if err := orchestrator.SyncInstance(ac.SID, account, platform, instanceID, full, tradeStore, acctStore); err != nil {
		httputil.WriteError(w, http.StatusConflict, err.Error())
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "started"})
}

// handleSyncInstanceConfig handles PUT /api/sync/instance-config {account_id, instance_id, days}
// days=null/<=0 → reset to the platform/account default.
func handleSyncInstanceConfig(w http.ResponseWriter, r *http.Request, acctRegistry *accounts.AccountRegistry) {
	if r.Method != http.MethodPut {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := auth.FromCtx(r.Context())

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	var req struct {
		AccountID  string `json:"account_id"`
		InstanceID string `json:"instance_id"`
		Days       *int   `json:"days"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if req.AccountID == "" || req.InstanceID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "account_id and instance_id are required")
		return
	}

	acctStore, err := acctRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "load account store", err)
		return
	}
	if err := acctStore.SetInstanceSyncDays(req.AccountID, req.InstanceID, req.Days); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

// handleSyncAll handles POST /api/sync/all
func handleSyncAll(w http.ResponseWriter, r *http.Request, orchestrator *SyncOrchestrator, acctRegistry *accounts.AccountRegistry, tradeRegistry *TradeStoreRegistry) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := auth.FromCtx(r.Context())

	acctStore, err := acctRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "load account store", err)
		return
	}

	tradeStore, err := tradeRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "trade store", err)
		return
	}

	accountList := acctStore.List()
	started := 0

	for _, info := range accountList {
		account, ok := acctStore.Get(info.ID)
		if !ok {
			continue
		}
		if err := orchestrator.SyncAccount(ac.SID, account, tradeStore, acctStore); err == nil {
			started++
		}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":  "started",
		"started": started,
		"total":   len(accountList),
	})
}

// handleSyncProgress handles GET /api/sync/progress
func handleSyncProgress(w http.ResponseWriter, r *http.Request, orchestrator *SyncOrchestrator) {
	if r.Method != http.MethodGet {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := auth.FromCtx(r.Context())
	progress := orchestrator.GetProgress(ac.SID)
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"progress": progress,
	})
}

// BuffImportRequest is the extension's payload for importing Buff163 history.
type BuffImportRequest struct {
	// Identity — if set, the account is resolved/created by identity (live mode, extension).
	// Otherwise AccountID is used (legacy server path). One of the two is required.
	Identity      accounts.BoundIdentity  `json:"identity,omitempty"`
	AccountID     string                  `json:"account_id,omitempty"`
	ExchangeRate  float64                 `json:"exchange_rate"` // CNY→USD
	Purchases     buff163.HistoryResponse `json:"purchases"`
	Sales         buff163.HistoryResponse `json:"sales"`
	FirstSyncDays int                     `json:"first_sync_days,omitempty"` // seeds SyncConfig on account creation
}

// handleBuffImport handles POST /api/import/buff
// Accepts data from the Chrome extension via the frontend.
func handleBuffImport(w http.ResponseWriter, r *http.Request, acctRegistry *accounts.AccountRegistry, tradeRegistry *TradeStoreRegistry) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := auth.FromCtx(r.Context())

	body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20)) // 10MB limit
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}

	var req BuffImportRequest
	if err := json.Unmarshal(body, &req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}

	// CNY→USD ≈ 0.14; the upper bound of 100 catches garbage/overflow from a forged client.
	if req.ExchangeRate <= 0 || req.ExchangeRate > 100 {
		httputil.WriteError(w, http.StatusBadRequest, "exchange_rate out of range")
		return
	}

	acctStore, err := acctRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "load account store", err)
		return
	}

	// Resolve the account: identity (live, extension) OR account_id (legacy server path).
	req.Identity.Sanitize() // identity from an untrusted source
	var account *accounts.TradingAccount
	var instID string
	if req.Identity.Key() != "" {
		acctID, iid, created, err := acctStore.ResolveLiveAccount(accounts.PlatformBuff163, req.Identity, ac.TokenLabel, ac.TokenIDHash)
		if err != nil {
			httputil.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		account, _ = acctStore.Get(acctID)
		instID = iid
		if created && req.FirstSyncDays > 0 {
			if err := acctStore.SeedPlatformSyncDays(acctID, "buff163", req.FirstSyncDays); err != nil {
				slog.Error("Buff import: seed sync days", "err", err)
			}
		}
	} else {
		if req.AccountID == "" {
			httputil.WriteError(w, http.StatusBadRequest, "account_id or identity is required")
			return
		}
		a, ok := acctStore.Get(req.AccountID)
		if !ok {
			httputil.WriteError(w, http.StatusNotFound, "account not found")
			return
		}
		account = a
		if len(a.Platforms.Buff163) > 0 {
			instID = a.Platforms.Buff163[0].ID
		}
	}
	if account == nil {
		httputil.WriteInternalError(w, "account resolve", fmt.Errorf("nil account"))
		return
	}

	// Normalize the data
	purchaseResult := buff163.NormalizePurchases(req.Purchases, req.ExchangeRate, account.Name)
	saleResult := buff163.NormalizeSales(req.Sales, req.ExchangeRate, account.Name)

	// The upper bound (To from SyncConfig) is enforced on the server — authoritative, regardless of extension version.
	_, _, upper := account.ResolveSync("buff163", nil, int(INITIAL_SYNC_PERIOD/(24*time.Hour)))

	// Save to the encrypted store
	tradeStore, err := tradeRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "trade store", err)
		return
	}

	addedPurchases, err := tradeStore.MergePurchases(preparePurchases(purchaseResult.Purchases, account.ID, account.Name, upper))
	if err != nil {
		httputil.WriteInternalError(w, "merge purchases", err)
		return
	}

	addedSales, err := tradeStore.MergeSales(prepareSales(saleResult.Sales, account.ID, account.Name, upper))
	if err != nil {
		httputil.WriteInternalError(w, "merge sales", err)
		return
	}

	// Update LastSync
	now := time.Now()
	totalCount := addedPurchases + addedSales
	if err := acctStore.UpdateSyncInfo(account.ID, now, totalCount); err != nil {
		slog.Error("Buff import: failed to update sync info", "err", err)
	}

	// A successful import means the buff session is alive (health + last_sync on the resolved instance)
	if instID != "" {
		if err := acctStore.UpdateHealth(account.ID, instID, true, ""); err != nil {
			slog.Error("Buff import: failed to update health", "err", err)
		}
		if err := acctStore.StampInstanceSync(account.ID, instID, now); err != nil {
			slog.Error("Buff import: failed to record instance last_sync", "err", err)
		}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"account_id": account.ID,
		"purchases":  addedPurchases,
		"sales":      addedSales,
		"message":    fmt.Sprintf("Imported: +%d purchases, +%d sales", addedPurchases, addedSales),
	})
}

// CSMoneyImportRequest is an identity-addressed import of CS.Money history (sales-only, USD).
// The body is sent by the extension from a live browser session; account_id is NOT passed — resolved by identity.
type CSMoneyImportRequest struct {
	Identity      accounts.BoundIdentity `json:"identity"`
	Items         []csmoney.HistoryItem  `json:"items"`
	FirstSyncDays int                    `json:"first_sync_days,omitempty"` // seeds SyncConfig on account creation
}

func handleCSMoneyImport(w http.ResponseWriter, r *http.Request, acctRegistry *accounts.AccountRegistry, tradeRegistry *TradeStoreRegistry) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := auth.FromCtx(r.Context())

	body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20)) // 10MB limit
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}

	var req CSMoneyImportRequest
	if err := json.Unmarshal(body, &req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	req.Identity.Sanitize() // identity from an untrusted source (extension/marketplace)
	if req.Identity.Key() == "" {
		httputil.WriteError(w, http.StatusBadRequest, "identity is required (steam_id or platform_user_id)")
		return
	}

	acctStore, err := acctRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "load account store", err)
		return
	}

	// Resolve/create the account by the live session's identity — a mismatch is impossible by design.
	acctID, instID, created, err := acctStore.ResolveLiveAccount(accounts.PlatformCSMoney, req.Identity, ac.TokenLabel, ac.TokenIDHash)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	account, ok := acctStore.Get(acctID)
	if !ok {
		httputil.WriteInternalError(w, "account vanished after resolve", fmt.Errorf("id %s", acctID))
		return
	}
	if created && req.FirstSyncDays > 0 {
		if err := acctStore.SeedPlatformSyncDays(acctID, "csmoney", req.FirstSyncDays); err != nil {
			slog.Error("CSMoney import: seed sync days", "err", err)
		}
	}

	saleResult := csmoney.NormalizeSales(req.Items)

	// The upper bound (To from SyncConfig) is enforced on the server — authoritative, regardless of extension version.
	_, _, upper := account.ResolveSync("csmoney", nil, int(INITIAL_SYNC_PERIOD/(24*time.Hour)))

	tradeStore, err := tradeRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "trade store", err)
		return
	}

	addedSales, err := tradeStore.MergeSales(prepareSales(saleResult.Sales, account.ID, account.Name, upper))
	if err != nil {
		httputil.WriteInternalError(w, "merge sales", err)
		return
	}

	now := time.Now()
	if err := acctStore.UpdateSyncInfo(acctID, now, addedSales); err != nil {
		slog.Error("CSMoney import: failed to update sync info", "err", err)
	}
	if err := acctStore.UpdateHealth(acctID, instID, true, ""); err != nil {
		slog.Error("CSMoney import: failed to update health", "err", err)
	}
	if err := acctStore.StampInstanceSync(acctID, instID, now); err != nil {
		slog.Error("CSMoney import: failed to record instance last_sync", "err", err)
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"account_id": acctID,
		"created":    created,
		"sales":      addedSales,
		"message":    fmt.Sprintf("CS.Money: +%d sales (account %s)", addedSales, account.Name),
	})
}

// YouPinImportRequest is an identity-addressed import of youpin898 history (live, extension).
// The body is the aggregated orderList by buy/sell. Price in fen, exchange_rate = CNY→USD.
type YouPinImportRequest struct {
	Identity      accounts.BoundIdentity `json:"identity"`
	ExchangeRate  float64                `json:"exchange_rate"` // CNY→USD
	Purchases     youpin.HistoryResponse `json:"purchases"`
	Sales         youpin.HistoryResponse `json:"sales"`
	FirstSyncDays int                    `json:"first_sync_days,omitempty"`
}

// handleYouPinImport handles POST /api/import/youpin. The account is resolved strictly by identity (live-only).
func handleYouPinImport(w http.ResponseWriter, r *http.Request, acctRegistry *accounts.AccountRegistry, tradeRegistry *TradeStoreRegistry) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := auth.FromCtx(r.Context())

	body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	var req YouPinImportRequest
	if err := json.Unmarshal(body, &req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	// CNY→USD ≈ 0.14; the upper bound catches garbage/overflow from a forged client.
	if req.ExchangeRate <= 0 || req.ExchangeRate > 100 {
		httputil.WriteError(w, http.StatusBadRequest, "exchange_rate out of range")
		return
	}
	req.Identity.Sanitize() // identity from an untrusted source (extension/marketplace)
	if req.Identity.Key() == "" {
		httputil.WriteError(w, http.StatusBadRequest, "identity is required (steam_id or platform_user_id)")
		return
	}

	acctStore, err := acctRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "load account store", err)
		return
	}

	acctID, instID, created, err := acctStore.ResolveLiveAccount(accounts.PlatformYouPin, req.Identity, ac.TokenLabel, ac.TokenIDHash)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	account, ok := acctStore.Get(acctID)
	if !ok {
		httputil.WriteInternalError(w, "account vanished after resolve", fmt.Errorf("id %s", acctID))
		return
	}
	if created && req.FirstSyncDays > 0 {
		if err := acctStore.SeedPlatformSyncDays(acctID, "youpin", req.FirstSyncDays); err != nil {
			slog.Error("YouPin import: seed sync days", "err", err)
		}
	}

	purchaseResult := youpin.NormalizePurchases(req.Purchases, req.ExchangeRate, account.Name)
	saleResult := youpin.NormalizeSales(req.Sales, req.ExchangeRate, account.Name)

	// The upper bound (To from SyncConfig) is enforced on the server — authoritative.
	_, _, upper := account.ResolveSync("youpin", nil, int(INITIAL_SYNC_PERIOD/(24*time.Hour)))

	tradeStore, err := tradeRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "trade store", err)
		return
	}

	addedPurchases, err := tradeStore.MergePurchases(preparePurchases(purchaseResult.Purchases, account.ID, account.Name, upper))
	if err != nil {
		httputil.WriteInternalError(w, "merge purchases", err)
		return
	}
	addedSales, err := tradeStore.MergeSales(prepareSales(saleResult.Sales, account.ID, account.Name, upper))
	if err != nil {
		httputil.WriteInternalError(w, "merge sales", err)
		return
	}

	now := time.Now()
	if err := acctStore.UpdateSyncInfo(acctID, now, addedPurchases+addedSales); err != nil {
		slog.Error("YouPin import: update sync info", "err", err)
	}
	if err := acctStore.UpdateHealth(acctID, instID, true, ""); err != nil {
		slog.Error("YouPin import: update health", "err", err)
	}
	if err := acctStore.StampInstanceSync(acctID, instID, now); err != nil {
		slog.Error("YouPin import: instance last_sync", "err", err)
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"account_id": acctID,
		"created":    created,
		"purchases":  addedPurchases,
		"sales":      addedSales,
		"message":    fmt.Sprintf("YouPin: +%d purchases, +%d sales (account %s)", addedPurchases, addedSales, account.Name),
	})
}

// --- Live sync plan: incremental sync cursor + applying SyncConfig to the live path ---

const (
	overlapBuff    = 30 * 24 * time.Hour
	overlapCSMoney = 30 * 24 * time.Hour
)

// SyncPlanRequest — the extension asks for a plan before fetching history.
type SyncPlanRequest struct {
	Platform string                 `json:"platform"` // "csmoney" | "buff163"
	Identity accounts.BoundIdentity `json:"identity"`
	// FirstSyncDays — a local extension setting: the depth of the FIRST sync (when the account
	// doesn't exist on the server yet). For an existing account the server's SyncConfig is used.
	FirstSyncDays int `json:"first_sync_days,omitempty"`
}

// SyncPlanResponse — how far to pull. stop_before_ms is the lower bound (unix ms), upper_ms the upper (0=none).
type SyncPlanResponse struct {
	Enabled      bool  `json:"enabled"`
	Exists       bool  `json:"exists"`
	StopBeforeMs int64 `json:"stop_before_ms"`
	UpperMs      int64 `json:"upper_ms"`
	FullResync   bool  `json:"full_resync"`
	// KnownIDs — the latest stored record IDs (buff). The extension stops at the first of them
	// (stop-on-known-ID increment). Empty → first sync, walk by date down to stop_before_ms.
	KnownIDs []string `json:"known_ids,omitempty"`
}

func toMillisOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// instanceSyncDays returns the per-instance depth of a live instance by ID (nil if unset/not found).
func instanceSyncDays(a *accounts.TradingAccount, platform, instanceID string) *int {
	if instanceID == "" {
		return nil
	}
	switch platform {
	case "csmoney":
		for _, c := range a.Platforms.CSMoney {
			if c.ID == instanceID {
				return c.SyncDays
			}
		}
	case "buff163":
		for _, c := range a.Platforms.Buff163 {
			if c.ID == instanceID {
				return c.SyncDays
			}
		}
	case "youpin":
		for _, c := range a.Platforms.YouPin {
			if c.ID == instanceID {
				return c.SyncDays
			}
		}
	}
	return nil
}

func platformCfg(a *accounts.TradingAccount, platform string) accounts.PlatformSyncConfig {
	if a.SyncConfig != nil {
		if pc, ok := a.SyncConfig.Platforms[platform]; ok {
			return pc
		}
	}
	return accounts.PlatformSyncConfig{}
}

// handleSyncPlan handles POST /api/sync/plan {platform, identity} → an incremental sync plan.
// Read-only: does NOT create accounts (import does that). The cursor is derived from the data (variant A).
func handleSyncPlan(w http.ResponseWriter, r *http.Request, acctRegistry *accounts.AccountRegistry, tradeRegistry *TradeStoreRegistry) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ac := auth.FromCtx(r.Context())

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	var req SyncPlanRequest
	if err := json.Unmarshal(body, &req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	req.Identity.Sanitize()
	if req.Identity.Key() == "" {
		httputil.WriteError(w, http.StatusBadRequest, "identity is required")
		return
	}
	if req.Platform != "csmoney" && req.Platform != "buff163" && req.Platform != "youpin" {
		httputil.WriteError(w, http.StatusBadRequest, "unsupported platform")
		return
	}

	fallbackDays := int(INITIAL_SYNC_PERIOD / (24 * time.Hour))

	acctStore, err := acctRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "load account store", err)
		return
	}

	acctID, liveInstID, ok := acctStore.FindLiveAccount(accounts.Platform(req.Platform), req.Identity)
	if !ok {
		// Account doesn't exist yet — bootstrap to the first-sync depth (extension setting, otherwise fallback).
		days := req.FirstSyncDays
		if days <= 0 {
			days = fallbackDays
		}
		base := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
		httputil.WriteJSON(w, http.StatusOK, SyncPlanResponse{Enabled: true, Exists: false, StopBeforeMs: base.UnixMilli(), FullResync: true})
		return
	}
	account, ok := acctStore.Get(acctID)
	if !ok {
		httputil.WriteInternalError(w, "account vanished", fmt.Errorf("id %s", acctID))
		return
	}

	// Increment:
	//   csmoney — time cursor: max(createTime)-overlap (the stop axis == the stored createTime axis).
	//   buff163 — stop-on-known-ID: return the latest stored BF-* IDs; the extension pages from the top
	//             and stops at the first already-seen one (like the prod exporter; buff history is sorted
	//             by trade time DESC, newest first). stop_before_ms is only a floor for the first sync.
	tradeStore, terr := tradeRegistry.GetStore(ac.SID, ac.Cipher)
	if terr != nil {
		httputil.WriteInternalError(w, "trade store", terr)
		return
	}
	var derived *time.Time
	var knownIDs []string
	switch req.Platform {
	case "csmoney":
		if maxCreated, err := tradeStore.MaxCreatedAt(account.ID, "CSM"); err == nil && !maxCreated.IsZero() {
			d := maxCreated.Add(-overlapCSMoney)
			derived = &d
		}
	case "buff163":
		if ids, err := tradeStore.RecentSourceIDs(account.ID, "BF", 300); err == nil {
			knownIDs = ids
		}
	case "youpin":
		// youpin — same stop-on-known-ID as buff: history is sorted by trade time DESC.
		if ids, err := tradeStore.RecentSourceIDs(account.ID, "YP", 300); err == nil {
			knownIDs = ids
		}
	}

	// The live instance's per-instance depth (if set on the site) takes priority.
	instDays := instanceSyncDays(account, req.Platform, liveInstID)
	enabled, from, to := account.ResolveSyncFor(req.Platform, instDays, derived, fallbackDays)
	if !enabled {
		httputil.WriteJSON(w, http.StatusOK, SyncPlanResponse{Enabled: false, Exists: true})
		return
	}

	pc := platformCfg(account, req.Platform)
	stopBefore := from
	// Depth-floor: don't go past the depth even if the cursor is stale (except for an explicit From).
	if pc.From == "" {
		if _, depthFrom, _ := account.ResolveSyncFor(req.Platform, instDays, nil, fallbackDays); stopBefore.Before(depthFrom) {
			stopBefore = depthFrom
		}
	}
	// full if there's neither a cursor (csmoney) nor known IDs (buff) — i.e. this is the first pass.
	fullResync := pc.FullResync || pc.From != "" || (derived == nil && len(knownIDs) == 0)

	httputil.WriteJSON(w, http.StatusOK, SyncPlanResponse{
		Enabled:      true,
		Exists:       true,
		StopBeforeMs: stopBefore.UnixMilli(),
		UpperMs:      toMillisOrZero(to),
		FullResync:   fullResync,
		KnownIDs:     knownIDs,
	})
}

// --- Moving an instance between accounts (merge/split) ---

// sourcePrefixByPlatform — the record Source prefix for each platform.
var sourcePrefixByPlatform = map[accounts.Platform]string{
	accounts.PlatformCSFloat: "CSF",
	accounts.PlatformDMarket: "DM",
	accounts.PlatformCSMoney: "CSM",
	accounts.PlatformBuff163: "BF",
	accounts.PlatformYouPin:  "YP",
}

type MoveInstanceRequest struct {
	FromAccountID string `json:"from_account_id"`
	InstanceID    string `json:"instance_id"`
	// ToAccountID — the target account; empty → split into a new account.
	ToAccountID string `json:"to_account_id,omitempty"`
}

// handleMoveInstance handles POST /api/accounts/move-instance (full principal, not import).
// Moves the credentials instance + its records (only if the instance was the sole one of its
// platform in the source — otherwise multiple instances' records in the store are indistinguishable and stay).
func handleMoveInstance(w http.ResponseWriter, r *http.Request, ac *auth.AuthCtx, acctRegistry *accounts.AccountRegistry, tradeRegistry *TradeStoreRegistry) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	var req MoveInstanceRequest
	if err := json.Unmarshal(body, &req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if req.FromAccountID == "" || req.InstanceID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "from_account_id and instance_id are required")
		return
	}

	acctStore, err := acctRegistry.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		httputil.WriteInternalError(w, "load account store", err)
		return
	}

	res, err := acctStore.MoveInstance(req.FromAccountID, req.InstanceID, req.ToAccountID)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Records move only when attribution is unambiguous (the sole instance of the platform).
	recordsMoved := 0
	if res.SoleOfPlatform {
		if tradeStore, terr := tradeRegistry.GetStore(ac.SID, ac.Cipher); terr == nil {
			n, rerr := tradeStore.RetagRecords(req.FromAccountID, sourcePrefixByPlatform[res.Platform], res.ToAccountID, res.ToAccountName)
			if rerr != nil {
				slog.Error("MoveInstance: retag records", "err", rerr)
			} else {
				recordsMoved = n
			}
		} else {
			slog.Error("MoveInstance: trade store", "err", terr)
		}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"platform":        string(res.Platform),
		"to_account_id":   res.ToAccountID,
		"to_account_name": res.ToAccountName,
		"records_moved":   recordsMoved,
		"records_stayed":  !res.SoleOfPlatform,
		"source_deleted":  res.SourceDeleted,
	})
}
