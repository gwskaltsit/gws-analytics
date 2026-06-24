// Package fees — per-source platform fee percentages, persisted per-user.
//
// Source codes use the prefixes from internal/api/data.go (CSF, DM, CSM, BF).
// Apply returns net price = gross * (1 - pct/100), nil-safe.
package fees

import (
	"path/filepath"
	"strings"
	"sync"

	"gws-prod/internal/crypto"
)

const FILENAME = "fees.enc"

// Source prefixes from the data/sources mapping.
const (
	SrcCSFloat = "CSF"
	SrcDMarket = "DM"
	SrcCSMoney = "CSM"
	SrcBuff163 = "BF"
	SrcYouPin  = "YP"
)

// DefaultPct returns realistic platform fees (percent).
// The user can override them via PUT /api/fees.
func DefaultPct() map[string]float64 {
	return map[string]float64{
		SrcCSFloat: 2.0,
		SrcDMarket: 5.0,
		SrcCSMoney: 0.0,
		SrcBuff163: 2.5,
		SrcYouPin:  0.0, // fee is deducted on ingest (×0.99) — don't double-count it in analytics
	}
}

// Fees holds the current user's fees. sid binds the AAD blob to the user.
type Fees struct {
	mu       sync.RWMutex
	pct      map[string]float64
	cm       *crypto.CryptoManager
	filePath string
	aad      string
}

type persistedFees struct {
	Pct map[string]float64 `json:"pct"`
}

// Load reads fees from the encrypted file. Falls back to defaults if the file is missing.
func Load(cm *crypto.CryptoManager, dir, sid string) (*Fees, error) {
	f := &Fees{
		cm:       cm,
		filePath: filepath.Join(dir, FILENAME),
		pct:      DefaultPct(),
		aad:      crypto.AADFees(sid),
	}

	var p persistedFees
	if err := crypto.LoadEncryptedJSON(cm, f.filePath, f.aad, &p); err == nil && p.Pct != nil {
		// Merge: defaults + loaded values (in case new source codes were added).
		for k, v := range p.Pct {
			f.pct[strings.ToUpper(k)] = v
		}
	}
	return f, nil
}

// Get returns a copy of the map (thread-safe snapshot).
func (f *Fees) Get() map[string]float64 {
	if f == nil {
		return DefaultPct()
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make(map[string]float64, len(f.pct))
	for k, v := range f.pct {
		out[k] = v
	}
	return out
}

// Set updates the percent for a source and persists the file.
// pct is clamped to [0, 100). Source is upper-cased.
func (f *Fees) Set(source string, pct float64) error {
	pct = max(pct, 0)
	if pct >= 100 {
		pct = 99.99
	}
	src := strings.ToUpper(strings.TrimSpace(source))

	f.mu.Lock()
	f.pct[src] = pct
	snapshot := persistedFees{Pct: make(map[string]float64, len(f.pct))}
	for k, v := range f.pct {
		snapshot.Pct[k] = v
	}
	f.mu.Unlock()

	return crypto.SaveEncryptedJSON(f.cm, f.filePath, f.aad, snapshot)
}

// SetAll atomically replaces all values and persists them.
func (f *Fees) SetAll(pct map[string]float64) error {
	clean := make(map[string]float64, len(pct))
	for k, v := range pct {
		v = max(v, 0)
		if v >= 100 {
			v = 99.99
		}
		clean[strings.ToUpper(strings.TrimSpace(k))] = v
	}

	f.mu.Lock()
	// Merge with defaults to fill gaps if the user didn't send every key.
	merged := DefaultPct()
	for k, v := range clean {
		merged[k] = v
	}
	f.pct = merged
	snapshot := persistedFees{Pct: make(map[string]float64, len(f.pct))}
	for k, v := range f.pct {
		snapshot.Pct[k] = v
	}
	f.mu.Unlock()

	return crypto.SaveEncryptedJSON(f.cm, f.filePath, f.aad, snapshot)
}

// Apply returns the net price after deducting the fee.
// nil-safe: f == nil → returns gross (for tests and optional calls).
func (f *Fees) Apply(source string, price int) int {
	if f == nil {
		return price
	}
	f.mu.RLock()
	pct, ok := f.pct[strings.ToUpper(source)]
	f.mu.RUnlock()
	if !ok || pct <= 0 {
		return price
	}
	return int(float64(price)*(1.0-pct/100.0) + 0.5)
}

// === Legacy package-level Apply (compat for stub calls in analytics that
// haven't been switched to an explicit *Fees yet). Returns gross. Once every
// call site uses user fees, this function can be removed. ===
func Apply(source string, price int) int {
	return price
}
