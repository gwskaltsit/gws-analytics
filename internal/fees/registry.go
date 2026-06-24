package fees

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"gws-prod/internal/crypto"
)

// Registry is a per-user Fees registry. The cipher is passed in via GetFees (from the auth middleware).
type Registry struct {
	mu      sync.RWMutex
	cache   map[string]*Fees
	dataDir string
}

func NewRegistry(dataDir string) *Registry {
	return &Registry{
		cache:   make(map[string]*Fees),
		dataDir: dataDir,
	}
}

// MigrateStore re-encrypts fees.enc under a new cipher+AAD.
func (r *Registry) MigrateStore(oldSID string, oldCipher *crypto.CryptoManager, newSID string, newCipher *crypto.CryptoManager) error {
	if oldSID == newSID {
		return nil
	}

	oldDir := filepath.Join(r.dataDir, oldSID)
	oldPath := filepath.Join(oldDir, FILENAME)
	if _, err := os.Stat(oldPath); os.IsNotExist(err) {
		return nil
	}

	oldFees, err := Load(oldCipher, oldDir, oldSID)
	if err != nil {
		return fmt.Errorf("load old: %w", err)
	}
	pct := oldFees.Get()

	newDir := filepath.Join(r.dataDir, newSID)
	if err := os.MkdirAll(newDir, 0700); err != nil {
		return fmt.Errorf("mkdir new: %w", err)
	}
	newFees, err := Load(newCipher, newDir, newSID)
	if err != nil {
		return fmt.Errorf("load new: %w", err)
	}
	if err := newFees.SetAll(pct); err != nil {
		return fmt.Errorf("write new: %w", err)
	}

	r.mu.Lock()
	delete(r.cache, oldSID)
	r.cache[newSID] = newFees
	r.mu.Unlock()

	// Copy-only: we do NOT delete the old store here — cleanup happens after the key change commits (swap-last).
	return nil
}

// RemoveStoreByID evicts from the cache. accounts.RemoveStoreByID removes the shared
// data/trading/<sid>/; we duplicate the RemoveAll idempotently.
func (r *Registry) RemoveStoreByID(sid string) error {
	r.mu.Lock()
	delete(r.cache, sid)
	r.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(r.dataDir, sid)); err != nil {
		return fmt.Errorf("remove trading dir: %w", err)
	}
	return nil
}

// GetFees returns the Fees for (sid, cipher). Lazy-load + cache.
func (r *Registry) GetFees(sid string, cipher *crypto.CryptoManager) (*Fees, error) {
	r.mu.RLock()
	if f, ok := r.cache[sid]; ok {
		r.mu.RUnlock()
		return f, nil
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.cache[sid]; ok {
		return f, nil
	}

	dir := filepath.Join(r.dataDir, sid)
	f, err := Load(cipher, dir, sid)
	if err != nil {
		return nil, fmt.Errorf("fees load: %w", err)
	}
	r.cache[sid] = f
	return f, nil
}
