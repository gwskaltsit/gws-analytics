package accounts

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"gws-prod/internal/crypto"
)

const evictTTL = 30 * time.Minute

// AccountRegistry is a per-user AccountStore registry with lazy loading + TTL eviction.
// It takes the cipher directly and doesn't depend on DEKCache. The auth middleware builds
// the cipher and passes it via AuthCtx; handlers call GetStore(sid, cipher).
type AccountRegistry struct {
	mu         sync.RWMutex
	stores     map[string]*AccountStore
	lastAccess map[string]time.Time
	dataDir    string
}

func NewAccountRegistry(dataDir string) *AccountRegistry {
	return &AccountRegistry{
		stores:     make(map[string]*AccountStore),
		lastAccess: make(map[string]time.Time),
		dataDir:    dataDir,
	}
}

// GetStore returns the (lazy-loaded) store for (sid, cipher). The cipher is built by the
// middleware from the user's DEK — the registry doesn't know where it comes from.
func (r *AccountRegistry) GetStore(sid string, cipher *crypto.CryptoManager) (*AccountStore, error) {
	r.mu.RLock()
	if store, ok := r.stores[sid]; ok {
		r.mu.RUnlock()
		r.touch(sid)
		return store, nil
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()

	if store, ok := r.stores[sid]; ok {
		r.lastAccess[sid] = time.Now()
		return store, nil
	}

	store, err := NewAccountStore(filepath.Join(r.dataDir, sid), cipher, sid)
	if err != nil {
		return nil, fmt.Errorf("account store: %w", err)
	}
	r.stores[sid] = store
	r.lastAccess[sid] = time.Now()
	return store, nil
}

func (r *AccountRegistry) touch(sid string) {
	r.mu.Lock()
	r.lastAccess[sid] = time.Now()
	r.mu.Unlock()
}

// MigrateStore moves accounts.enc from the oldSID dir to the newSID dir, re-encrypting it
// under the new cipher and new AAD context. Atomic via a staging directory.
func (r *AccountRegistry) MigrateStore(oldSID string, oldCipher *crypto.CryptoManager, newSID string, newCipher *crypto.CryptoManager) error {
	if oldSID == newSID {
		return nil
	}

	oldDir := filepath.Join(r.dataDir, oldSID)
	oldPath := filepath.Join(oldDir, ACCOUNTS_FILE)
	if _, err := os.Stat(oldPath); os.IsNotExist(err) {
		return nil // nothing to migrate
	}

	oldStore, err := NewAccountStore(oldDir, oldCipher, oldSID)
	if err != nil {
		return fmt.Errorf("open old store: %w", err)
	}

	// IMPORTANT: data/trading/<sid>/ is a SHARED directory (accounts.enc + purchases.enc +
	// sales.enc + fees.enc from different subsystems). So migration is strictly file-level:
	// we only re-encrypt accounts.enc into the new folder and only delete our OWN old file.
	// A RemoveAll over the whole directory (as it used to do) would wipe trades/fees data
	// that hadn't been migrated yet → /newkey would lose trading history.
	newDir := filepath.Join(r.dataDir, newSID)
	newStore, err := NewAccountStore(newDir, newCipher, newSID)
	if err != nil {
		return fmt.Errorf("create new store: %w", err)
	}

	oldStore.mu.RLock()
	for id, acc := range oldStore.accounts {
		cp := *acc
		newStore.accounts[id] = &cp
	}
	oldStore.mu.RUnlock()

	if err := newStore.persist(); err != nil {
		return fmt.Errorf("persist new: %w", err)
	}

	r.mu.Lock()
	delete(r.stores, oldSID)
	delete(r.lastAccess, oldSID)
	r.stores[newSID] = newStore
	r.lastAccess[newSID] = time.Now()
	r.mu.Unlock()

	// Copy-only: we do NOT delete the old data here. Removing oldSID is a separate step
	// after the key change commits (swap-last), so a failed migration can roll back losslessly.
	return nil
}

// RemoveStoreByID fully deletes the per-tenant data for this sid: evict from cache +
// remove the shared directory data/trading/<sid>/ (accounts+purchases+sales+fees for one user).
// Idempotent: RemoveAll on a missing folder = nil. Called on removeuser and on cleanup of the
// old sid after a successful key rotation.
func (r *AccountRegistry) RemoveStoreByID(sid string) error {
	r.mu.Lock()
	delete(r.stores, sid)
	delete(r.lastAccess, sid)
	r.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(r.dataDir, sid)); err != nil {
		return fmt.Errorf("remove trading dir: %w", err)
	}
	return nil
}

// StartEviction periodically drops stores that haven't been used for longer than evictTTL.
func (r *AccountRegistry) StartEviction(ctx context.Context) {
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				r.evict()
			}
		}
	}()
}

func (r *AccountRegistry) evict() {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	for sid, ts := range r.lastAccess {
		if now.Sub(ts) > evictTTL {
			delete(r.stores, sid)
			delete(r.lastAccess, sid)
		}
	}
}
