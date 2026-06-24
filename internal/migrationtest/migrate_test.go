// Regression test for the data-loss bug during key rotation (/newkey).
//
// data/trading/<sid>/ is a SHARED directory for four subsystems (accounts/purchases/
// sales/fees). Previously accounts.MigrateStore and trades.MigrateStore did an os.RemoveAll
// over the whole folder, so the first migrator to run destroyed the data of subsystems that
// hadn't migrated yet → /newkey lost trade history and fees.
//
// The test runs migration of all three subsystems in the same order as the rotation
// coordinator (accounts → trades → fees) and verifies that EVERYTHING survives in the new sid.
package migrationtest

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"gws-prod/internal/accounts"
	"gws-prod/internal/crypto"
	"gws-prod/internal/fees"
	"gws-prod/internal/models"
	gwssync "gws-prod/internal/sync"
)

func mustCipher(t *testing.T, fill byte) *crypto.CryptoManager {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = fill
	}
	cm, err := crypto.NewCryptoManagerFromKey(key)
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	return cm
}

func TestKeyRotationPreservesAllSubsystems(t *testing.T) {
	dir := t.TempDir()
	const oldSID = "0000000000000000"
	const newSID = "1111111111111111"
	oldC := mustCipher(t, 0x11)
	newC := mustCipher(t, 0x22)

	// --- seed the old sid: one record per subsystem ---
	acctReg := accounts.NewAccountRegistry(dir)
	acctStore, err := acctReg.GetStore(oldSID, oldC)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acctStore.Add("Main", "", accounts.MultiCredentials{
		CSFloat: []*accounts.CSFloatCredentials{{CredMeta: accounts.CredMeta{ID: "i1"}, APIKey: "secret-key"}},
	}); err != nil {
		t.Fatal(err)
	}

	tradeReg := gwssync.NewTradeStoreRegistry(dir)
	tradeStore, err := tradeReg.GetStore(oldSID, oldC)
	if err != nil {
		t.Fatal(err)
	}
	if err := tradeStore.SavePurchases([]models.PurchaseRecord{
		{ID: "p1", ItemName: "AK-47", Price: 1000, CreatedAt: time.Unix(1700000000, 0)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tradeStore.SaveSales([]models.SaleRecord{
		{ID: "s1", ItemName: "M4A1-S", Price: 2000, CreatedAt: time.Unix(1700000100, 0)},
	}); err != nil {
		t.Fatal(err)
	}

	feesReg := fees.NewRegistry(dir)
	seedFees, err := fees.Load(oldC, filepath.Join(dir, oldSID), oldSID)
	if err != nil {
		t.Fatal(err)
	}
	if err := seedFees.SetAll(map[string]float64{"CSF": 3.5, "DM": 5.0}); err != nil {
		t.Fatal(err)
	}

	// --- rotation: same order as in regenerateAndMigrate ---
	if err := acctReg.MigrateStore(oldSID, oldC, newSID, newC); err != nil {
		t.Fatalf("accounts migrate: %v", err)
	}
	if err := tradeReg.MigrateStore(oldSID, oldC, newSID, newC); err != nil {
		t.Fatalf("trades migrate: %v", err)
	}
	if err := feesReg.MigrateStore(oldSID, oldC, newSID, newC); err != nil {
		t.Fatalf("fees migrate: %v", err)
	}

	// --- assertions on fresh registries (force a read from disk under the new key) ---
	na, err := accounts.NewAccountRegistry(dir).GetStore(newSID, newC)
	if err != nil {
		t.Fatalf("reopen accounts: %v", err)
	}
	if got := len(na.List()); got != 1 {
		t.Errorf("accounts lost: got %d, want 1", got)
	}

	nt, err := gwssync.NewTradeStoreRegistry(dir).GetStore(newSID, newC)
	if err != nil {
		t.Fatalf("reopen trades: %v", err)
	}
	purch, err := nt.LoadPurchases()
	if err != nil {
		t.Fatalf("load purchases: %v", err)
	}
	sales, err := nt.LoadSales()
	if err != nil {
		t.Fatalf("load sales: %v", err)
	}
	if len(purch) != 1 {
		t.Errorf("PURCHASES LOST on rotation: got %d, want 1", len(purch))
	}
	if len(sales) != 1 {
		t.Errorf("SALES LOST on rotation: got %d, want 1", len(sales))
	}

	nf, err := fees.Load(newC, filepath.Join(dir, newSID), newSID)
	if err != nil {
		t.Fatalf("reopen fees: %v", err)
	}
	if got := nf.Get()["CSF"]; got != 3.5 {
		t.Errorf("fees lost: CSF got %v, want 3.5", got)
	}

	// Copy-only invariant: old data is NOT deleted during migration (removing oldSID is a
	// separate step after the key commits, so a failed rotation doesn't lose data).
	if _, err := os.Stat(filepath.Join(dir, oldSID)); os.IsNotExist(err) {
		t.Errorf("old folder %s deleted in MigrateStore — copy-only invariant broken", oldSID)
	}
}

// TestRemoveStoreByIDPurgesTenant verifies full per-tenant data purge. Each of the three
// registries over the shared trading/<sid>/ must remove the folder (idempotently) and evict the cache.
func TestRemoveStoreByIDPurgesTenant(t *testing.T) {
	dir := t.TempDir()
	const sid = "2222222222222222"
	c := mustCipher(t, 0x33)

	acctReg := accounts.NewAccountRegistry(dir)
	as, err := acctReg.GetStore(sid, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := as.Add("X", "", accounts.MultiCredentials{
		CSFloat: []*accounts.CSFloatCredentials{{CredMeta: accounts.CredMeta{ID: "i1"}, APIKey: "k"}},
	}); err != nil {
		t.Fatal(err)
	}
	tradeReg := gwssync.NewTradeStoreRegistry(dir)
	ts, err := tradeReg.GetStore(sid, c)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.SavePurchases([]models.PurchaseRecord{{ID: "p1", Price: 1, CreatedAt: time.Unix(1, 0)}}); err != nil {
		t.Fatal(err)
	}
	feesReg := fees.NewRegistry(dir)

	if _, err := os.Stat(filepath.Join(dir, sid)); err != nil {
		t.Fatalf("tenant folder must exist before purge: %v", err)
	}

	// Full purge (as in purgeTenantStores).
	for _, rm := range []interface{ RemoveStoreByID(string) error }{acctReg, tradeReg, feesReg} {
		if err := rm.RemoveStoreByID(sid); err != nil {
			t.Errorf("RemoveStoreByID: %v", err)
		}
	}

	if _, err := os.Stat(filepath.Join(dir, sid)); !os.IsNotExist(err) {
		t.Errorf("tenant folder %s NOT removed after purge", sid)
	}
	// After eviction a fresh GetStore must not see the old data.
	na, err := accounts.NewAccountRegistry(dir).GetStore(sid, c)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(na.List()); got != 0 {
		t.Errorf("accounts should be empty after purge, got %d", got)
	}
}

// TestRecentSourceIDs covers the core of the buff stop-on-known-ID increment: only the account's
// records with the right source prefix, sorted by CreatedAt DESC.
func TestRecentSourceIDs(t *testing.T) {
	dir := t.TempDir()
	c := mustCipher(t, 0x44)
	ts, err := gwssync.NewTradeStoreRegistry(dir).GetStore("sidX", c)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.SavePurchases([]models.PurchaseRecord{
		{ID: "BF-P-1", AccountID: "acc", Source: "BF", CreatedAt: time.Unix(100, 0)},
		{ID: "BF-P-2", AccountID: "acc", Source: "BF", CreatedAt: time.Unix(300, 0)},
		{ID: "CSF-9", AccountID: "acc", Source: "CSF", CreatedAt: time.Unix(999, 0)}, // different source
	}); err != nil {
		t.Fatal(err)
	}
	if err := ts.SaveSales([]models.SaleRecord{
		{ID: "BF-S-5", AccountID: "acc", Source: "BF", CreatedAt: time.Unix(200, 0)},
		{ID: "BF-S-6", AccountID: "other", Source: "BF", CreatedAt: time.Unix(400, 0)}, // different account
	}); err != nil {
		t.Fatal(err)
	}

	ids, err := ts.RecentSourceIDs("acc", "BF", 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"BF-P-2", "BF-S-5", "BF-P-1"} // DESC by CreatedAt; CSF and the other account filtered out
	if len(ids) != len(want) {
		t.Fatalf("got %v, want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Errorf("position %d: got %s, want %s (full: %v)", i, ids[i], want[i], ids)
		}
	}

	// limit truncates
	if got, _ := ts.RecentSourceIDs("acc", "BF", 1); len(got) != 1 || got[0] != "BF-P-2" {
		t.Errorf("limit=1: got %v, want [BF-P-2]", got)
	}
}
