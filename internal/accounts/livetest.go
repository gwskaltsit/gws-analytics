package accounts

import (
	"context"
	"fmt"
	"sync"
	"time"

	"gws-prod/internal/platforms/csfloat"
	"gws-prod/internal/platforms/csmoney"
	"gws-prod/internal/platforms/dmarket"
)

const LIVE_TEST_TIMEOUT = 15 * time.Second

// TestResult is the outcome of a live credential check for a single instance.
// Status: "ok" | "fail" | "unknown" (unknown — the platform is only checked via the extension)
type TestResult struct {
	Platform string `json:"platform"`
	Label    string `json:"label,omitempty"`
	Status   string `json:"status"`
	Detail   string `json:"detail,omitempty"`
	Error    string `json:"error,omitempty"`
}

// LiveTestCredentials runs a parallel live check of every instance in mc.
// The result key is the instance ID (or platform-idx when there's no ID).
// Buff163 isn't checked server-side (no server-side client) — it returns "unknown".
func LiveTestCredentials(ctx context.Context, mc *MultiCredentials, proxy string) map[string]TestResult {
	ctx, cancel := context.WithTimeout(ctx, LIVE_TEST_TIMEOUT)
	defer cancel()

	results := make(map[string]TestResult)
	var mu sync.Mutex
	var wg sync.WaitGroup

	key := func(id, platform string, idx int) string {
		if id != "" {
			return id
		}
		return fmt.Sprintf("%s-%d", platform, idx)
	}
	set := func(k string, res TestResult) {
		mu.Lock()
		results[k] = res
		mu.Unlock()
	}

	for i, c := range mc.CSFloat {
		wg.Add(1)
		go func(k string, c *CSFloatCredentials) {
			defer wg.Done()
			client := csfloat.NewClient(c.APIKey, c.ResolveProxy(proxy))
			steamID, err := client.GetSteamID(ctx)
			if err != nil {
				set(k, TestResult{Platform: "csfloat", Label: c.Label, Status: "fail", Error: err.Error()})
				return
			}
			set(k, TestResult{Platform: "csfloat", Label: c.Label, Status: "ok", Detail: "steam_id " + steamID})
		}(key(c.ID, "csfloat", i), c)
	}

	for i, c := range mc.DMarket {
		wg.Add(1)
		go func(k string, c *DMarketCredentials) {
			defer wg.Done()
			client := dmarket.NewClient(c.PublicKey, c.PrivateKey, c.ResolveProxy(proxy))
			if _, err := client.FetchPurchases(ctx, 1, 0); err != nil {
				set(k, TestResult{Platform: "dmarket", Label: c.Label, Status: "fail", Error: err.Error()})
				return
			}
			set(k, TestResult{Platform: "dmarket", Label: c.Label, Status: "ok"})
		}(key(c.ID, "dmarket", i), c)
	}

	for i, c := range mc.CSMoney {
		wg.Add(1)
		go func(k string, c *CSMoneyCredentials) {
			defer wg.Done()
			client := csmoney.NewClient(c.Cookie, c.UserAgent, c.ResolveProxy(proxy))
			if _, err := client.FetchHistory(ctx, 1, 0); err != nil {
				set(k, TestResult{Platform: "csmoney", Label: c.Label, Status: "fail", Error: err.Error()})
				return
			}
			set(k, TestResult{Platform: "csmoney", Label: c.Label, Status: "ok"})
		}(key(c.ID, "csmoney", i), c)
	}

	for i, c := range mc.Buff163 {
		set(key(c.ID, "buff163", i), TestResult{
			Platform: "buff163",
			Label:    c.Label,
			Status:   "unknown",
			Detail:   "checked via browser extension during sync",
		})
	}

	wg.Wait()
	return results
}

// applyHealthResults writes the live-test results into the account health.
// "unknown" doesn't overwrite an existing status (extension checks take precedence).
func applyHealthResults(store *AccountStore, accountID string, results map[string]TestResult) {
	for instanceID, res := range results {
		if res.Status == "unknown" {
			continue
		}
		if err := store.UpdateHealth(accountID, instanceID, res.Status == "ok", res.Error); err != nil {
			// The account may have been deleted between the test and the write — not critical
			continue
		}
	}
}
