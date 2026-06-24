package sync

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gws-prod/internal/crypto"
	"gws-prod/internal/models"
)

// platformForSource maps a record's source code (CSF/DM/CSM/BF, including sniper
// CSFP/CSMP) to an account platform.
func platformForSource(source string) string {
	switch {
	case strings.HasPrefix(source, "CSF"):
		return "csfloat"
	case strings.HasPrefix(source, "CSM"):
		return "csmoney"
	case strings.HasPrefix(source, "DM"):
		return "dmarket"
	case strings.HasPrefix(source, "BF"):
		return "buff163"
	case strings.HasPrefix(source, "YP"):
		return "youpin"
	}
	return ""
}

// CountAccountSources counts trade records (purchases+sales) per trading account
// and platform: out[accountID][platform] = N. Attributed by AccountID, which is
// set at ingest (orchestrator) = the trading account's ID.
func (s *TradeStore) CountAccountSources() (map[string]map[string]int, error) {
	purch, err := s.LoadPurchases()
	if err != nil {
		return nil, err
	}
	sales, err := s.LoadSales()
	if err != nil {
		return nil, err
	}

	out := make(map[string]map[string]int)
	bump := func(accID, source string) {
		if accID == "" {
			return
		}
		p := platformForSource(source)
		if p == "" {
			return
		}
		m := out[accID]
		if m == nil {
			m = make(map[string]int)
			out[accID] = m
		}
		m[p]++
	}
	for _, r := range purch {
		bump(r.AccountID, r.Source)
	}
	for _, r := range sales {
		bump(r.AccountID, r.Source)
	}
	return out, nil
}

// TotalsByAccount sums prices (cents, as parsed, before fees) per trading account:
// out[accountID] = [boughtCents, soldCents].
func (s *TradeStore) TotalsByAccount() (map[string][2]int, error) {
	purch, err := s.LoadPurchases()
	if err != nil {
		return nil, err
	}
	sales, err := s.LoadSales()
	if err != nil {
		return nil, err
	}
	out := make(map[string][2]int)
	for _, r := range purch {
		if r.AccountID == "" {
			continue
		}
		v := out[r.AccountID]
		v[0] += r.Price
		out[r.AccountID] = v
	}
	for _, r := range sales {
		if r.AccountID == "" {
			continue
		}
		v := out[r.AccountID]
		v[1] += r.Price
		out[r.AccountID] = v
	}
	return out, nil
}

// TradeStore is an encrypted store for a user's trading data. The sid in the AAD guards against swaps.
type TradeStore struct {
	mu      sync.RWMutex
	dataDir string
	cm      *crypto.CryptoManager
	sid     string
}

// NewTradeStore creates an encrypted trade store. sid provides the AAD context.
func NewTradeStore(dataDir string, cm *crypto.CryptoManager, sid string) (*TradeStore, error) {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	return &TradeStore{dataDir: dataDir, cm: cm, sid: sid}, nil
}

// TradeStoreRegistry is a registry of TradeStores. It takes the cipher directly via GetStore;
// the dependency on DEKCache is gone (the cipher is built by middleware).
type TradeStoreRegistry struct {
	mu         sync.RWMutex
	stores     map[string]*TradeStore
	lastAccess map[string]time.Time
	dataDir    string
}

const tradeEvictTTL = 30 * time.Minute

func NewTradeStoreRegistry(dataDir string) *TradeStoreRegistry {
	return &TradeStoreRegistry{
		stores:     make(map[string]*TradeStore),
		lastAccess: make(map[string]time.Time),
		dataDir:    dataDir,
	}
}

func (r *TradeStoreRegistry) StartEviction(ctx context.Context) {
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				r.mu.Lock()
				now := time.Now()
				for sid, ts := range r.lastAccess {
					if now.Sub(ts) > tradeEvictTTL {
						delete(r.stores, sid)
						delete(r.lastAccess, sid)
					}
				}
				r.mu.Unlock()
			}
		}
	}()
}

// MigrateStore re-encrypts purchases.enc and sales.enc under the new cipher+AAD.
func (r *TradeStoreRegistry) MigrateStore(oldSID string, oldCipher *crypto.CryptoManager, newSID string, newCipher *crypto.CryptoManager) error {
	if oldSID == newSID {
		return nil
	}

	oldDir := filepath.Join(r.dataDir, oldSID)
	if _, err := os.Stat(oldDir); os.IsNotExist(err) {
		return nil
	}

	oldStore, err := NewTradeStore(oldDir, oldCipher, oldSID)
	if err != nil {
		return fmt.Errorf("open old: %w", err)
	}
	purchases, err := oldStore.LoadPurchases()
	if err != nil {
		return fmt.Errorf("load purchases: %w", err)
	}
	sales, err := oldStore.LoadSales()
	if err != nil {
		return fmt.Errorf("load sales: %w", err)
	}

	// IMPORTANT: data/trading/<sid>/ is a SHARED directory (accounts/purchases/sales/fees).
	// Migration is strictly file-level: write only our own purchases.enc/sales.enc into the new
	// folder and delete only our own old files. A RemoveAll over the whole folder (as before) would
	// destroy neighboring subsystems' accounts.enc/fees.enc → /newkey would lose data.
	newDir := filepath.Join(r.dataDir, newSID)
	newStore, err := NewTradeStore(newDir, newCipher, newSID)
	if err != nil {
		return fmt.Errorf("create new: %w", err)
	}
	if len(purchases) > 0 {
		if err := newStore.SavePurchases(purchases); err != nil {
			return fmt.Errorf("save purchases: %w", err)
		}
	}
	if len(sales) > 0 {
		if err := newStore.SaveSales(sales); err != nil {
			return fmt.Errorf("save sales: %w", err)
		}
	}

	r.mu.Lock()
	delete(r.stores, oldSID)
	delete(r.lastAccess, oldSID)
	r.stores[newSID] = newStore
	r.lastAccess[newSID] = time.Now()
	r.mu.Unlock()

	// Copy-only: we do NOT delete the OLD data here (see accounts/registry.go). oldSID is removed
	// after the key change commits, so a failed migration can roll back without losing history.
	return nil
}

// RemoveStoreByID evicts from the cache. Files live in the shared data/trading/<sid>/, which
// accounts.RemoveStoreByID removes; we duplicate the RemoveAll idempotently in case of a different order.
func (r *TradeStoreRegistry) RemoveStoreByID(sid string) error {
	r.mu.Lock()
	delete(r.stores, sid)
	delete(r.lastAccess, sid)
	r.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(r.dataDir, sid)); err != nil {
		return fmt.Errorf("remove trading dir: %w", err)
	}
	return nil
}

func (r *TradeStoreRegistry) GetStore(sid string, cipher *crypto.CryptoManager) (*TradeStore, error) {
	r.mu.RLock()
	if store, ok := r.stores[sid]; ok {
		r.mu.RUnlock()
		r.mu.Lock()
		r.lastAccess[sid] = time.Now()
		r.mu.Unlock()
		return store, nil
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if store, ok := r.stores[sid]; ok {
		r.lastAccess[sid] = time.Now()
		return store, nil
	}

	store, err := NewTradeStore(filepath.Join(r.dataDir, sid), cipher, sid)
	if err != nil {
		return nil, fmt.Errorf("create store: %w", err)
	}
	r.stores[sid] = store
	r.lastAccess[sid] = time.Now()
	return store, nil
}

// LoadPurchases loads purchases from the encrypted store.
func (s *TradeStore) LoadPurchases() ([]models.PurchaseRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.loadPurchasesUnlocked()
}

// SavePurchases saves purchases to the encrypted store.
func (s *TradeStore) SavePurchases(records []models.PurchaseRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.savePurchasesUnlocked(records)
}

// LoadSales loads sales from the encrypted store.
func (s *TradeStore) LoadSales() ([]models.SaleRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.loadSalesUnlocked()
}

// SaveSales saves sales to the encrypted store.
func (s *TradeStore) SaveSales(records []models.SaleRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveSalesUnlocked(records)
}

// MergePurchases adds new purchases, deduplicated by ID (atomic).
func (s *TradeStore) MergePurchases(newRecords []models.PurchaseRecord) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, err := s.loadPurchasesUnlocked()
	if err != nil {
		return 0, fmt.Errorf("load existing: %w", err)
	}

	// ID → index in existing (for dedup and attribution backfill)
	idx := make(map[string]int, len(existing))
	for i, r := range existing {
		idx[r.ID] = i
	}

	added := 0
	changed := false
	for _, r := range newRecords {
		if i, ok := idx[r.ID]; ok {
			// Backfill account attribution: a re-sync fixes up old records
			if r.AccountID != "" && existing[i].AccountID != r.AccountID {
				existing[i].AccountID = r.AccountID
				changed = true
			}
			if r.AccountName != "" && existing[i].AccountName != r.AccountName {
				existing[i].AccountName = r.AccountName
				changed = true
			}
			continue
		}
		existing = append(existing, r)
		idx[r.ID] = len(existing) - 1
		added++
	}

	if added > 0 || changed {
		if err := s.savePurchasesUnlocked(existing); err != nil {
			return 0, fmt.Errorf("save merged: %w", err)
		}
	}

	return added, nil
}

// MergeSales adds new sales, deduplicated by ID (atomic).
func (s *TradeStore) MergeSales(newRecords []models.SaleRecord) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, err := s.loadSalesUnlocked()
	if err != nil {
		return 0, fmt.Errorf("load existing: %w", err)
	}

	idx := make(map[string]int, len(existing))
	for i, r := range existing {
		idx[r.ID] = i
	}

	added := 0
	changed := false
	for _, r := range newRecords {
		if i, ok := idx[r.ID]; ok {
			if r.AccountID != "" && existing[i].AccountID != r.AccountID {
				existing[i].AccountID = r.AccountID
				changed = true
			}
			if r.AccountName != "" && existing[i].AccountName != r.AccountName {
				existing[i].AccountName = r.AccountName
				changed = true
			}
			continue
		}
		existing = append(existing, r)
		idx[r.ID] = len(existing) - 1
		added++
	}

	if added > 0 || changed {
		if err := s.saveSalesUnlocked(existing); err != nil {
			return 0, fmt.Errorf("save merged: %w", err)
		}
	}

	return added, nil
}

// MaxCreatedAt returns the max CreatedAt across an account's records (purchases+sales) with the given
// source prefix ("BF"/"CSM"). Basis for the incremental cursor in the live plan. O(n) decrypt+scan under RLock.
func (s *TradeStore) MaxCreatedAt(accountID, sourcePrefix string) (time.Time, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	purch, err := s.loadPurchasesUnlocked()
	if err != nil {
		return time.Time{}, err
	}
	sales, err := s.loadSalesUnlocked()
	if err != nil {
		return time.Time{}, err
	}

	var max time.Time
	for _, r := range purch {
		if r.AccountID == accountID && strings.HasPrefix(r.Source, sourcePrefix) && r.CreatedAt.After(max) {
			max = r.CreatedAt
		}
	}
	for _, r := range sales {
		if r.AccountID == accountID && strings.HasPrefix(r.Source, sourcePrefix) && r.CreatedAt.After(max) {
			max = r.CreatedAt
		}
	}
	return max, nil
}

// RecentSourceIDs returns the latest `limit` record IDs of an account with the given source prefix ("BF"),
// sorted by CreatedAt DESC. The extension uses them for stop-on-known-ID increments:
// it pages history from the top and stops at the first already-stored ID.
func (s *TradeStore) RecentSourceIDs(accountID, sourcePrefix string, limit int) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	purch, err := s.loadPurchasesUnlocked()
	if err != nil {
		return nil, err
	}
	sales, err := s.loadSalesUnlocked()
	if err != nil {
		return nil, err
	}

	type rec struct {
		id string
		t  time.Time
	}
	var recs []rec
	for _, r := range purch {
		if r.AccountID == accountID && strings.HasPrefix(r.Source, sourcePrefix) {
			recs = append(recs, rec{r.ID, r.CreatedAt})
		}
	}
	for _, r := range sales {
		if r.AccountID == accountID && strings.HasPrefix(r.Source, sourcePrefix) {
			recs = append(recs, rec{r.ID, r.CreatedAt})
		}
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].t.After(recs[j].t) })
	if limit > 0 && len(recs) > limit {
		recs = recs[:limit]
	}
	ids := make([]string, len(recs))
	for i, r := range recs {
		ids[i] = r.id
	}
	return ids, nil
}

// RetagRecords moves a source's records between accounts:
// AccountID==fromID && HasPrefix(Source, sourcePrefix) → toID/toName.
// Used when migrating an instance (only when it's the sole one of its platform in the source —
// otherwise records from multiple instances are indistinguishable). Returns the number of retagged records.
func (s *TradeStore) RetagRecords(fromID, sourcePrefix, toID, toName string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	purch, err := s.loadPurchasesUnlocked()
	if err != nil {
		return 0, err
	}
	sales, err := s.loadSalesUnlocked()
	if err != nil {
		return 0, err
	}

	n := 0
	for i := range purch {
		if purch[i].AccountID == fromID && strings.HasPrefix(purch[i].Source, sourcePrefix) {
			purch[i].AccountID = toID
			purch[i].AccountName = toName
			n++
		}
	}
	m := 0
	for i := range sales {
		if sales[i].AccountID == fromID && strings.HasPrefix(sales[i].Source, sourcePrefix) {
			sales[i].AccountID = toID
			sales[i].AccountName = toName
			m++
		}
	}

	if n > 0 {
		if err := s.savePurchasesUnlocked(purch); err != nil {
			return 0, fmt.Errorf("save purchases: %w", err)
		}
	}
	if m > 0 {
		if err := s.saveSalesUnlocked(sales); err != nil {
			return n, fmt.Errorf("save sales: %w", err)
		}
	}
	return n + m, nil
}

// --- internal helpers (call under the appropriate lock!) ---

func (s *TradeStore) loadPurchasesUnlocked() ([]models.PurchaseRecord, error) {
	path := filepath.Join(s.dataDir, "purchases.enc")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, nil
	}

	var records []models.PurchaseRecord
	if err := crypto.LoadEncryptedJSON(s.cm, path, crypto.AADPurchases(s.sid), &records); err != nil {
		return nil, fmt.Errorf("load purchases: %w", err)
	}
	return records, nil
}

func (s *TradeStore) savePurchasesUnlocked(records []models.PurchaseRecord) error {
	path := filepath.Join(s.dataDir, "purchases.enc")
	return crypto.SaveEncryptedJSON(s.cm, path, crypto.AADPurchases(s.sid), records)
}

func (s *TradeStore) loadSalesUnlocked() ([]models.SaleRecord, error) {
	path := filepath.Join(s.dataDir, "sales.enc")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, nil
	}

	var records []models.SaleRecord
	if err := crypto.LoadEncryptedJSON(s.cm, path, crypto.AADSales(s.sid), &records); err != nil {
		return nil, fmt.Errorf("load sales: %w", err)
	}
	return records, nil
}

func (s *TradeStore) saveSalesUnlocked(records []models.SaleRecord) error {
	path := filepath.Join(s.dataDir, "sales.enc")
	return crypto.SaveEncryptedJSON(s.cm, path, crypto.AADSales(s.sid), records)
}
