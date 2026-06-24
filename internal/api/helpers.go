package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"gws-prod/internal/auth"
	"gws-prod/internal/fees"
	"gws-prod/internal/httputil"
	"gws-prod/internal/models"
	gwssync "gws-prod/internal/sync"
)

// === Per-user fees ===
var feesRegistryRef *fees.Registry

// loadUserFees returns the Fees for the current AuthCtx (nil → analytics falls back to gross).
func loadUserFees(ac *auth.AuthCtx) *fees.Fees {
	if feesRegistryRef == nil || ac == nil {
		return nil
	}
	f, err := feesRegistryRef.GetFees(ac.SID, ac.Cipher)
	if err != nil {
		slog.Error("loadUserFees failed", "err", err)
		return nil
	}
	return f
}

// === Per-user:source cache with a 5-minute TTL ===

type userCache struct {
	lastLoad  time.Time
	purchases []models.PurchaseRecord
	sales     []models.SaleRecord
}

var (
	cache    = make(map[string]*userCache) // "storeID:source" → cache entry
	cacheMu  sync.RWMutex
	cacheTTL = 5 * time.Minute
	// Per-key locks: only one request loads data for a given cacheKey,
	// without blocking cache reads/writes for other keys.
	cacheKeyLocks sync.Map // cacheKey → *sync.Mutex
)

// InvalidateCache clears the entire data cache.
func InvalidateCache() {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	cache = make(map[string]*userCache)
}

// StartCacheCleanup runs a background sweep that evicts expired cache entries. ctx.Done() stops it.
func StartCacheCleanup(ctx context.Context) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in cache cleanup", "recover", r)
			}
		}()
		ticker := time.NewTicker(cacheTTL)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cacheMu.Lock()
				now := time.Now()
				for key, entry := range cache {
					if now.Sub(entry.lastLoad) >= cacheTTL {
						delete(cache, key)
					}
				}
				cacheMu.Unlock()
			}
		}
	}()
}

// getAnalyticsData loads data from the encrypted store for an AuthCtx, with caching.
// Per-key locking: I/O runs outside the global cacheMu.
func getAnalyticsData(ac *auth.AuthCtx, source string) ([]models.PurchaseRecord, []models.SaleRecord, error) {
	cacheKey := ac.SID + ":" + source

	// Fast path: cache hit under RLock.
	cacheMu.RLock()
	if cached, ok := cache[cacheKey]; ok {
		if time.Since(cached.lastLoad) < cacheTTL && (len(cached.purchases) > 0 || len(cached.sales) > 0) {
			purchases := cached.purchases
			sales := cached.sales
			cacheMu.RUnlock()
			return purchases, sales, nil
		}
	}
	cacheMu.RUnlock()

	// Per-key lock: only one request loads data for this key.
	mu, _ := cacheKeyLocks.LoadOrStore(cacheKey, &sync.Mutex{})
	kmu := mu.(*sync.Mutex)
	kmu.Lock()
	defer kmu.Unlock()

	// Double-check after acquiring the per-key lock.
	cacheMu.RLock()
	if cached, ok := cache[cacheKey]; ok {
		if time.Since(cached.lastLoad) < cacheTTL && (len(cached.purchases) > 0 || len(cached.sales) > 0) {
			purchases := cached.purchases
			sales := cached.sales
			cacheMu.RUnlock()
			return purchases, sales, nil
		}
	}
	cacheMu.RUnlock()

	// I/O outside the global lock — does not block other cacheKeys.
	store, err := tradeStoreRef.GetStore(ac.SID, ac.Cipher)
	if err != nil {
		return nil, nil, fmt.Errorf("trade store: %w", err)
	}

	purchases, err := loadUserPurchases(store, source)
	if err != nil {
		return nil, nil, fmt.Errorf("load purchases: %w", err)
	}

	sales, err := loadUserSales(store, source)
	if err != nil {
		return nil, nil, fmt.Errorf("load sales: %w", err)
	}

	// Short write lock, just to store into the map.
	cacheMu.Lock()
	cache[cacheKey] = &userCache{
		lastLoad:  time.Now(),
		purchases: purchases,
		sales:     sales,
	}
	cacheMu.Unlock()

	return purchases, sales, nil
}

// === Auth refs (set via RegisterRoutes) ===
var tradeStoreRef *gwssync.TradeStoreRegistry

// requireAuthCtx is a handler helper: return the AuthCtx or respond with 401.
func requireAuthCtx(w http.ResponseWriter, r *http.Request) *auth.AuthCtx {
	ac := auth.FromCtx(r.Context())
	if ac == nil {
		httputil.WriteError(w, http.StatusUnauthorized, "unauthorized")
		return nil
	}
	return ac
}

// === Helpers ===

const MAX_LIMIT = 500

func parseIntParam(r *http.Request, name string, defaultValue int) int {
	s := r.URL.Query().Get(name)
	if s == "" {
		return defaultValue
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 {
		return defaultValue
	}
	if name == "limit" && v > MAX_LIMIT {
		return MAX_LIMIT
	}
	return v
}

func parseTimeRange(r *http.Request) (time.Time, time.Time) {
	fromStr := r.URL.Query().Get("from")
	toStr := r.URL.Query().Get("to")
	if fromStr != "" && toStr != "" {
		from, err1 := time.Parse("2006-01-02T15:04", fromStr)
		to, err2 := time.Parse("2006-01-02T15:04", toStr)
		if err1 == nil && err2 == nil {
			return from, to
		}
	}
	periodDays := parseIntParam(r, "period", 30)
	now := time.Now()
	if periodDays <= 0 {
		return time.Time{}, now
	}
	return now.AddDate(0, 0, -periodDays), now
}

// validateSource validates the "source" param (or "bot" for backward compat).
func validateSource(w http.ResponseWriter, r *http.Request) string {
	source := r.URL.Query().Get("source")
	if source == "" {
		source = r.URL.Query().Get("bot") // backward compat
	}
	if source == "" {
		httputil.WriteError(w, http.StatusBadRequest, "missing required parameter: source")
		return ""
	}
	if !ValidSources[source] {
		httputil.WriteError(w, http.StatusBadRequest, fmt.Sprintf("invalid source: %s (valid: csfloat, dmarket, csmoney, all)", source))
		return ""
	}
	return source
}
