package sync

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"gws-prod/internal/accounts"
	"gws-prod/internal/models"
	"gws-prod/internal/platforms/csfloat"
	"gws-prod/internal/platforms/csmoney"
	"gws-prod/internal/platforms/dmarket"
)

// preparePurchases tags records with the trading account (accID/accName) and
// drops records newer than upper (the upper bound of the date range). Single pass.
func preparePurchases(ps []models.PurchaseRecord, accID, accName string, upper time.Time) []models.PurchaseRecord {
	out := make([]models.PurchaseRecord, 0, len(ps))
	for _, p := range ps {
		if !upper.IsZero() && p.CreatedAt.After(upper) {
			continue
		}
		p.AccountID = accID
		p.AccountName = accName
		out = append(out, p)
	}
	return out
}

// prepareSales does the same for sales.
func prepareSales(ss []models.SaleRecord, accID, accName string, upper time.Time) []models.SaleRecord {
	out := make([]models.SaleRecord, 0, len(ss))
	for _, s := range ss {
		if !upper.IsZero() && s.CreatedAt.After(upper) {
			continue
		}
		s.AccountID = accID
		s.AccountName = accName
		out = append(out, s)
	}
	return out
}

// SyncProgress is the sync progress of a single instance.
type SyncProgress struct {
	AccountID  string    `json:"account_id"`
	InstanceID string    `json:"instance_id,omitempty"` // the instance this progress belongs to
	Status     string    `json:"status"`                // "fetching"|"saving"|"done"|"error"
	Message    string    `json:"message"`
	Total      int       `json:"total"`
	Current    int       `json:"current"`
	updatedAt  time.Time // last update time (for TTL cleanup)
}

// SyncOrchestrator coordinates trade-history synchronization.
type SyncOrchestrator struct {
	mu       sync.RWMutex
	running  map[string]bool          // storeID:accountID → is syncing
	progress map[string]*SyncProgress // storeID:accountID → progress
}

// NewSyncOrchestrator creates an orchestrator.
func NewSyncOrchestrator() *SyncOrchestrator {
	return &SyncOrchestrator{
		running:  make(map[string]bool),
		progress: make(map[string]*SyncProgress),
	}
}

// progressKey builds a user-scoped key: storeID:accountID:instanceID.
// instanceID contains no ':' → the last segment is always recoverable (instanceFromKey).
func progressKey(storeID, accountID, instanceID string) string {
	return storeID + ":" + accountID + ":" + instanceID
}

// instanceFromKey extracts the instanceID (the last key segment).
func instanceFromKey(key string) string {
	if i := strings.LastIndex(key, ":"); i >= 0 {
		return key[i+1:]
	}
	return ""
}

// instTag is the instance display name: the label if present, a number if there's more than one instance.
func instTag(platform, label string, idx, total int) string {
	if label != "" {
		return fmt.Sprintf("%s (%s)", platform, label)
	}
	if total > 1 {
		return fmt.Sprintf("%s #%d", platform, idx+1)
	}
	return platform
}

// IsInstanceRunning reports whether a specific instance is currently syncing.
func (o *SyncOrchestrator) IsInstanceRunning(storeID, accountID, instanceID string) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.running[progressKey(storeID, accountID, instanceID)]
}

// GetProgress returns the sync progress for a specific user.
func (o *SyncOrchestrator) GetProgress(storeID string) map[string]*SyncProgress {
	o.mu.RLock()
	defer o.mu.RUnlock()

	prefix := storeID + ":"
	result := make(map[string]*SyncProgress)
	for k, v := range o.progress {
		if strings.HasPrefix(k, prefix) {
			accountID := k[len(prefix):]
			cp := *v
			result[accountID] = &cp
		}
	}
	return result
}

// SyncAccount starts syncing all of an account's server instances (each independently, with its own
// progress). Live instances (csmoney live/buff/youpin) are synced by the extension and skipped here.
func (o *SyncOrchestrator) SyncAccount(storeID string, account *accounts.TradingAccount, store *TradeStore, acctStore *accounts.AccountStore) error {
	started := 0
	for _, c := range account.Platforms.CSFloat {
		if o.SyncInstance(storeID, account, "csfloat", c.ID, false, store, acctStore) == nil {
			started++
		}
	}
	for _, c := range account.Platforms.DMarket {
		if o.SyncInstance(storeID, account, "dmarket", c.ID, false, store, acctStore) == nil {
			started++
		}
	}
	for _, c := range account.Platforms.CSMoney {
		if c.IsLive() || c.Cookie == "" {
			continue
		}
		if o.SyncInstance(storeID, account, "csmoney", c.ID, false, store, acctStore) == nil {
			started++
		}
	}
	if started == 0 {
		return fmt.Errorf("no server instances to sync (or all are already syncing)")
	}
	return nil
}

// SyncInstance starts syncing ONE server instance (async). full=true → hard sync
// (ignore the last_sync cursor, pull the full depth). The platform must be a server platform.
func (o *SyncOrchestrator) SyncInstance(storeID string, account *accounts.TradingAccount, platform, instanceID string, full bool, store *TradeStore, acctStore *accounts.AccountStore) error {
	if instanceID == "" {
		return fmt.Errorf("instance_id is required")
	}
	switch platform {
	case "csfloat", "dmarket", "csmoney":
	default:
		return fmt.Errorf("platform %q is not synced by the server", platform)
	}

	key := progressKey(storeID, account.ID, instanceID)

	o.mu.Lock()
	if o.running[key] {
		o.mu.Unlock()
		return fmt.Errorf("sync for instance %s is already running", instanceID)
	}
	o.running[key] = true
	o.progress[key] = &SyncProgress{
		AccountID:  account.ID,
		InstanceID: instanceID,
		Status:     "fetching",
		Message:    "Starting sync...",
		updatedAt:  time.Now(),
	}
	o.mu.Unlock()

	go o.runInstanceSync(key, account, platform, instanceID, full, store, acctStore)
	return nil
}

// INITIAL_SYNC_PERIOD is the max depth of the first load (2 months).
const INITIAL_SYNC_PERIOD = 2 * 30 * 24 * time.Hour // ~60 days

// SYNC_TIMEOUT is the max time to sync one account.
const SYNC_TIMEOUT = 15 * time.Minute

// MAX_RETRIES is the max number of retries on an HTTP request error.
const MAX_RETRIES = 3

// RETRY_DELAY is the pause between retries.
const RETRY_DELAY = 5 * time.Second

// retryDo runs fn with retries (MAX_RETRIES attempts) and exponential backoff + jitter.
func retryDo[T any](ctx context.Context, fn func() (T, error)) (T, error) {
	var lastErr error
	var zero T
	for attempt := 0; attempt < MAX_RETRIES; attempt++ {
		result, err := fn()
		if err == nil {
			return result, nil
		}
		lastErr = err
		if attempt < MAX_RETRIES-1 {
			// Exponential backoff: 3s, 6s, 12s + up to 25% jitter
			base := RETRY_DELAY * time.Duration(1<<uint(attempt))
			jitter := time.Duration(time.Now().UnixNano() % int64(base/4+1))
			delay := base + jitter
			slog.Warn("Sync: retry", "attempt", attempt+1, "delay", delay, "err", err)
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return zero, ctx.Err()
			}
		}
	}
	return zero, lastErr
}

// runInstanceSync syncs one server instance (runs in a goroutine).
// Depth is per-instance (creds.SyncDays > platform > default). full → ignore the cursor.
func (o *SyncOrchestrator) runInstanceSync(key string, account *accounts.TradingAccount, platform, instanceID string, full bool, store *TradeStore, acctStore *accounts.AccountStore) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("Sync: panic recovered", "key", key, "panic", r)
			o.setError(key, account.ID, fmt.Sprintf("internal error (panic): %v", r))
		}
		o.mu.Lock()
		delete(o.running, key)
		o.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), SYNC_TIMEOUT)
	defer cancel()

	fallbackDays := int(INITIAL_SYNC_PERIOD / (24 * time.Hour))

	// Hard sync ignores the last_sync cursor — pull the full depth.
	var lastSync *time.Time
	if !full {
		lastSync = account.LastSync
	}

	var purchases, sales int
	var err error

	switch platform {
	case "csfloat":
		var creds *accounts.CSFloatCredentials
		for _, c := range account.Platforms.CSFloat {
			if c.ID == instanceID {
				creds = c
				break
			}
		}
		if creds == nil {
			o.setError(key, account.ID, "instance not found")
			return
		}
		en, from, to := account.ResolveSyncFor("csfloat", creds.SyncDays, lastSync, fallbackDays)
		if !en {
			o.setProgress(key, account.ID, "done", "Platform sync is disabled in settings", 0, 0)
			return
		}
		tag := instTag("CSFloat", creds.Label, 0, 1)
		purchases, sales, err = o.syncCSFloat(ctx, key, account, creds, tag, store, from, to, acctStore)

	case "dmarket":
		var creds *accounts.DMarketCredentials
		for _, c := range account.Platforms.DMarket {
			if c.ID == instanceID {
				creds = c
				break
			}
		}
		if creds == nil {
			o.setError(key, account.ID, "instance not found")
			return
		}
		en, from, to := account.ResolveSyncFor("dmarket", creds.SyncDays, lastSync, fallbackDays)
		if !en {
			o.setProgress(key, account.ID, "done", "Platform sync is disabled in settings", 0, 0)
			return
		}
		tag := instTag("DMarket", creds.Label, 0, 1)
		purchases, sales, err = o.syncDMarket(ctx, key, account, creds, tag, store, from, to, acctStore)

	case "csmoney":
		var creds *accounts.CSMoneyCredentials
		for _, c := range account.Platforms.CSMoney {
			if c.ID == instanceID {
				creds = c
				break
			}
		}
		if creds == nil {
			o.setError(key, account.ID, "instance not found")
			return
		}
		// Live instances (and empty cookies) are synced only by the extension — the server has no secrets.
		if creds.IsLive() || creds.Cookie == "" {
			o.setError(key, account.ID, "live instance is synced via the extension")
			return
		}
		en, from, to := account.ResolveSyncFor("csmoney", creds.SyncDays, lastSync, fallbackDays)
		if !en {
			o.setProgress(key, account.ID, "done", "Platform sync is disabled in settings", 0, 0)
			return
		}
		tag := instTag("CS.Money", creds.Label, 0, 1)
		_, sales, err = o.syncCSMoney(ctx, key, account, creds, tag, store, from, to)
	}

	// Instance health + last_sync.
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	if e := acctStore.UpdateHealth(account.ID, instanceID, err == nil, errMsg); e != nil {
		slog.Error("Sync: failed to update health", "instance", instanceID, "err", e)
	}
	if err == nil {
		if e := acctStore.StampInstanceSync(account.ID, instanceID, time.Now()); e != nil {
			slog.Error("Sync: failed to record instance last_sync", "instance", instanceID, "err", e)
		}
	}

	total := purchases + sales
	if e := acctStore.UpdateSyncInfo(account.ID, time.Now(), total); e != nil {
		slog.Error("Sync: failed to update sync info", "err", e)
	}

	if err != nil {
		msg := fmt.Sprintf("Error: %v", err)
		if total > 0 {
			msg = fmt.Sprintf("+%d purchases, +%d sales; error: %v", purchases, sales, err)
		}
		o.setError(key, account.ID, msg)
	} else {
		o.setProgress(key, account.ID, "done",
			fmt.Sprintf("Done: +%d purchases, +%d sales", purchases, sales),
			total, total)
	}
}

// csfloatProfile holds steam_id + avatar from /me (for retryDo).
type csfloatProfile struct{ steamID, avatar string }

// syncCSFloat synchronizes one CSFloat instance. Returns (purchases, sales, error).
func (o *SyncOrchestrator) syncCSFloat(ctx context.Context, key string, account *accounts.TradingAccount, creds *accounts.CSFloatCredentials, tag string, store *TradeStore, cutoff time.Time, upper time.Time, acctStore *accounts.AccountStore) (int, int, error) {
	client := csfloat.NewClient(creds.APIKey, creds.ResolveProxy(account.Proxy))

	// Fetch steam_id + avatar (the profile is refreshed on every sync)
	o.setProgress(key, account.ID, "fetching", "["+tag+"] Fetching account info...", 0, 0)
	prof, err := retryDo(ctx, func() (csfloatProfile, error) {
		sid, av, _, e := client.GetProfile(ctx)
		return csfloatProfile{steamID: sid, avatar: av}, e
	})
	if err != nil {
		return 0, 0, fmt.Errorf("get profile: %w", err)
	}
	steamID := prof.steamID

	// Capture steam_id + avatar per instance — for consolidating live platforms and the avatar in the UI.
	if err := acctStore.StampInstanceSteam(account.ID, accounts.PlatformCSFloat, creds.ID, prof.steamID, prof.avatar); err != nil {
		slog.Error("CSFloat: failed to record profile", "err", err)
	}

	const pageSize = 500
	var allPurchases, allSales int

	// Load purchases (role=buyer)
	o.setProgress(key, account.ID, "fetching", "["+tag+"] Loading purchases...", 0, 0)
	page := 0
	var totalBuyer int
	for {
		trades, err := retryDo(ctx, func() (*csfloat.TradesResponse, error) {
			return client.FetchTrades(ctx, page, pageSize, "buyer")
		})
		if err != nil {
			return allPurchases, allSales, fmt.Errorf("fetch buyer page %d: %w", page, err)
		}

		if len(trades.Trades) == 0 {
			break
		}

		if page == 0 {
			totalBuyer = trades.Count
		}

		result := csfloat.NormalizeTrades(trades.Trades, steamID)
		processed := (page + 1) * pageSize
		processed = min(processed, totalBuyer)
		lastDate := trades.Trades[len(trades.Trades)-1].CreatedAt.Format("02.01.2006")
		o.setProgress(key, account.ID, "fetching",
			fmt.Sprintf("[%s] Purchases: %d/%d, through %s", tag, processed, totalBuyer, lastDate),
			totalBuyer, processed)

		addedP, err := store.MergePurchases(preparePurchases(result.Purchases, account.ID, account.Name, upper))
		if err != nil {
			return allPurchases, allSales, fmt.Errorf("save purchases: %w", err)
		}
		allPurchases += addedP

		lastTrade := trades.Trades[len(trades.Trades)-1]
		if lastTrade.CreatedAt.Before(cutoff) || len(trades.Trades) < pageSize {
			break
		}
		page++
	}

	// Load sales (role=seller)
	o.setProgress(key, account.ID, "fetching", "["+tag+"] Loading sales...", 0, 0)
	page = 0
	var totalSeller int
	for {
		trades, err := retryDo(ctx, func() (*csfloat.TradesResponse, error) {
			return client.FetchTrades(ctx, page, pageSize, "seller")
		})
		if err != nil {
			return allPurchases, allSales, fmt.Errorf("fetch seller page %d: %w", page, err)
		}

		if len(trades.Trades) == 0 {
			break
		}

		if page == 0 {
			totalSeller = trades.Count
		}

		result := csfloat.NormalizeTrades(trades.Trades, steamID)
		processed := (page + 1) * pageSize
		processed = min(processed, totalSeller)
		lastDate := trades.Trades[len(trades.Trades)-1].CreatedAt.Format("02.01.2006")
		o.setProgress(key, account.ID, "fetching",
			fmt.Sprintf("[%s] Sales: %d/%d, through %s", tag, processed, totalSeller, lastDate),
			totalSeller, processed)

		addedS, err := store.MergeSales(prepareSales(result.Sales, account.ID, account.Name, upper))
		if err != nil {
			return allPurchases, allSales, fmt.Errorf("save sales: %w", err)
		}
		allSales += addedS

		lastTrade := trades.Trades[len(trades.Trades)-1]
		if lastTrade.CreatedAt.Before(cutoff) || len(trades.Trades) < pageSize {
			break
		}
		page++
	}

	return allPurchases, allSales, nil
}

// syncDMarket synchronizes one DMarket instance. Returns (purchases, sales, error).
func (o *SyncOrchestrator) syncDMarket(ctx context.Context, key string, account *accounts.TradingAccount, creds *accounts.DMarketCredentials, tag string, store *TradeStore, cutoff time.Time, upper time.Time, acctStore *accounts.AccountStore) (int, int, error) {
	client := dmarket.NewClient(creds.PublicKey, creds.PrivateKey, creds.ResolveProxy(account.Proxy))
	cutoffUnix := cutoff.Unix()

	// Capture steam_id + avatar per instance (/account/v1/user) — platform consolidation and avatar in the UI.
	// Non-fatal: history syncs without it. The profile is refreshed on every sync.
	if sid, av, _, err := client.GetProfile(ctx); err != nil {
		slog.Warn("DMarket: failed to fetch profile", "err", err)
	} else if err := acctStore.StampInstanceSteam(account.ID, accounts.PlatformDMarket, creds.ID, sid, av); err != nil {
		slog.Error("DMarket: failed to record profile", "err", err)
	}

	const pageSize = 100
	var allPurchases, allSales int

	// Load purchases
	o.setProgress(key, account.ID, "fetching", "["+tag+"] Loading purchases...", 0, 0)
	offset := 0
	var totalPurchases int
	for {
		resp, err := retryDo(ctx, func() (*dmarket.ExchangeHistoryResponse, error) {
			return client.FetchPurchases(ctx, pageSize, offset)
		})
		if err != nil {
			return allPurchases, allSales, fmt.Errorf("fetch purchases offset %d: %w", offset, err)
		}

		if len(resp.Objects) == 0 {
			break
		}

		if offset == 0 {
			totalPurchases = resp.Total
		}

		result := dmarket.NormalizePurchases(resp.Objects)
		added, err := store.MergePurchases(preparePurchases(result.Purchases, account.ID, account.Name, upper))
		if err != nil {
			return allPurchases, allSales, fmt.Errorf("save purchases: %w", err)
		}
		allPurchases += added

		lastItem := resp.Objects[len(resp.Objects)-1]
		processed := offset + len(resp.Objects)
		lastDate := time.Unix(lastItem.CreatedAt, 0).Format("02.01.2006")
		o.setProgress(key, account.ID, "fetching",
			fmt.Sprintf("[%s] Purchases: %d/%d, through %s", tag, processed, totalPurchases, lastDate),
			totalPurchases, processed)

		if lastItem.CreatedAt < cutoffUnix || len(resp.Objects) < pageSize {
			break
		}
		offset += pageSize
	}

	// Load sales
	o.setProgress(key, account.ID, "fetching", "["+tag+"] Loading sales...", 0, 0)
	offset = 0
	var totalSales int
	for {
		resp, err := retryDo(ctx, func() (*dmarket.ExchangeHistoryResponse, error) {
			return client.FetchSales(ctx, pageSize, offset)
		})
		if err != nil {
			return allPurchases, allSales, fmt.Errorf("fetch sales offset %d: %w", offset, err)
		}

		if len(resp.Objects) == 0 {
			break
		}

		if offset == 0 {
			totalSales = resp.Total
		}

		result := dmarket.NormalizeSales(resp.Objects)
		added, err := store.MergeSales(prepareSales(result.Sales, account.ID, account.Name, upper))
		if err != nil {
			return allPurchases, allSales, fmt.Errorf("save sales: %w", err)
		}
		allSales += added

		lastItem := resp.Objects[len(resp.Objects)-1]
		processed := offset + len(resp.Objects)
		lastDate := time.Unix(lastItem.CreatedAt, 0).Format("02.01.2006")
		o.setProgress(key, account.ID, "fetching",
			fmt.Sprintf("[%s] Sales: %d/%d, through %s", tag, processed, totalSales, lastDate),
			totalSales, processed)

		if lastItem.CreatedAt < cutoffUnix || len(resp.Objects) < pageSize {
			break
		}
		offset += pageSize
	}

	return allPurchases, allSales, nil
}

// syncCSMoney synchronizes one CS.Money instance. Returns (purchases, sales, error).
func (o *SyncOrchestrator) syncCSMoney(ctx context.Context, key string, account *accounts.TradingAccount, creds *accounts.CSMoneyCredentials, tag string, store *TradeStore, cutoff time.Time, upper time.Time) (int, int, error) {
	client := csmoney.NewClient(creds.Cookie, creds.UserAgent, creds.ResolveProxy(account.Proxy))
	cutoffMs := cutoff.UnixMilli()

	const pageSize = 30
	var allSales int
	var lastOffset int64

	o.setProgress(key, account.ID, "fetching", "["+tag+"] Loading history...", 0, 0)
	var processed int

	for {
		items, err := retryDo(ctx, func() ([]csmoney.HistoryItem, error) {
			return client.FetchHistory(ctx, pageSize, lastOffset)
		})
		if err != nil {
			return 0, allSales, fmt.Errorf("fetch history: %w", err)
		}

		if len(items) == 0 {
			break
		}

		result := csmoney.NormalizeSales(items)
		added, err := store.MergeSales(prepareSales(result.Sales, account.ID, account.Name, upper))
		if err != nil {
			return 0, allSales, fmt.Errorf("save sales: %w", err)
		}
		allSales += added
		processed += len(items)

		lastOffset = items[len(items)-1].Offset

		lastDate := time.Unix(items[len(items)-1].CreateTime/1000, 0).Format("02.01.2006")
		o.setProgress(key, account.ID, "fetching",
			fmt.Sprintf("[%s] Sales: %d processed, through %s", tag, processed, lastDate),
			0, processed)

		if items[len(items)-1].CreateTime < cutoffMs || len(items) < pageSize {
			break
		}

		// Cooldown (CS.Money rate sensitive)
		select {
		case <-time.After(3 * time.Second):
		case <-ctx.Done():
			return 0, allSales, ctx.Err()
		}
	}

	return 0, allSales, nil
}

func (o *SyncOrchestrator) setProgress(key, accountID, status, message string, total, current int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.progress[key] = &SyncProgress{
		AccountID:  accountID,
		InstanceID: instanceFromKey(key),
		Status:     status,
		Message:    message,
		Total:      total,
		Current:    current,
		updatedAt:  time.Now(),
	}
}

func (o *SyncOrchestrator) setError(key, accountID, message string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.progress[key] = &SyncProgress{
		AccountID:  accountID,
		InstanceID: instanceFromKey(key),
		Status:     "error",
		Message:    message,
		updatedAt:  time.Now(),
	}
}

// PROGRESS_TTL is how long completed progress entries live.
const PROGRESS_TTL = 10 * time.Minute

// StartProgressCleanup launches background cleanup of completed progress entries.
// Call once at server startup.
func (o *SyncOrchestrator) StartProgressCleanup() {
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			o.mu.Lock()
			now := time.Now()
			for key, p := range o.progress {
				if (p.Status == "done" || p.Status == "error") && now.Sub(p.updatedAt) >= PROGRESS_TTL {
					delete(o.progress, key)
				}
			}
			o.mu.Unlock()
		}
	}()
}
