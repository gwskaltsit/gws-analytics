package sda

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"gws-prod/internal/crypto"
)

const sdaEvictTTL = 30 * time.Minute

// StoreRegistry is a per-user registry of AccountManagers. The cipher is passed into
// GetStore by the auth middleware.
type StoreRegistry struct {
	mu         sync.RWMutex
	stores     map[string]*AccountManager
	lastAccess map[string]time.Time
	dataDir    string
}

func NewStoreRegistry(dataDir string) *StoreRegistry {
	return &StoreRegistry{
		stores:     make(map[string]*AccountManager),
		lastAccess: make(map[string]time.Time),
		dataDir:    dataDir,
	}
}

func (r *StoreRegistry) StartEviction(ctx context.Context) {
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
					if now.Sub(ts) > sdaEvictTTL {
						delete(r.stores, sid)
						delete(r.lastAccess, sid)
					}
				}
				r.mu.Unlock()
			}
		}
	}()
}

func (r *StoreRegistry) GetStore(sid string, cipher *crypto.CryptoManager) (*AccountManager, error) {
	r.mu.RLock()
	if mgr, ok := r.stores[sid]; ok {
		r.mu.RUnlock()
		r.mu.Lock()
		r.lastAccess[sid] = time.Now()
		r.mu.Unlock()
		return mgr, nil
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()

	if mgr, ok := r.stores[sid]; ok {
		r.lastAccess[sid] = time.Now()
		return mgr, nil
	}

	storeDir := filepath.Join(r.dataDir, "stores", sid)
	mgr, err := NewAccountManager(storeDir, cipher, sid)
	if err != nil {
		return nil, fmt.Errorf("account manager: %w", err)
	}
	r.stores[sid] = mgr
	r.lastAccess[sid] = time.Now()
	return mgr, nil
}

// MigrateStore atomically migrates SDA accounts (oldSID → newSID) with re-encryption.
// Staging dir + atomic rename, so 2FA secrets aren't lost on a crash.
func (r *StoreRegistry) MigrateStore(oldSID string, oldCipher *crypto.CryptoManager, newSID string, newCipher *crypto.CryptoManager) error {
	if oldSID == newSID {
		return nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	oldMgr, ok := r.stores[oldSID]
	if !ok {
		oldDir := filepath.Join(r.dataDir, "stores", oldSID)
		var err error
		oldMgr, err = NewAccountManager(oldDir, oldCipher, oldSID)
		if err != nil {
			return fmt.Errorf("load old store: %w", err)
		}
	}
	statuses := oldMgr.ListAccounts()

	finalDir := filepath.Join(r.dataDir, "stores", newSID)
	stagingDir := finalDir + ".migrating"
	_ = os.RemoveAll(stagingDir)

	if err := os.MkdirAll(stagingDir, 0700); err != nil {
		return fmt.Errorf("mkdir staging: %w", err)
	}

	stagingMgr, err := NewAccountManager(stagingDir, newCipher, newSID)
	if err != nil {
		_ = os.RemoveAll(stagingDir)
		return fmt.Errorf("create staging mgr: %w", err)
	}

	for _, st := range statuses {
		acc, ok := oldMgr.GetAccount(st.Name)
		if !ok {
			continue
		}
		if err := stagingMgr.AddAccount(acc.MaFile, acc.GetPassword()); err != nil {
			_ = os.RemoveAll(stagingDir)
			return fmt.Errorf("migrate %q: %w", st.Name, err)
		}
	}

	_ = os.RemoveAll(finalDir)
	if err := os.Rename(stagingDir, finalDir); err != nil {
		_ = os.RemoveAll(stagingDir)
		return fmt.Errorf("rename staging->final: %w", err)
	}

	delete(r.stores, oldSID)
	delete(r.lastAccess, oldSID)
	// Copy-only: don't delete the old SDA store here. oldSID cleanup happens after the
	// key change is committed (RemoveStoreByID), so a failed rotation can't lose 2FA secrets.

	finalMgr, err := NewAccountManager(finalDir, newCipher, newSID)
	if err != nil {
		return fmt.Errorf("reopen final mgr: %w", err)
	}
	r.stores[newSID] = finalMgr
	r.lastAccess[newSID] = time.Now()

	slog.Info("SDA: store migrated", "accounts", len(statuses))
	return nil
}

func (r *StoreRegistry) RemoveStore(apiKey string) error {
	return r.RemoveStoreByID(crypto.StoreID(apiKey))
}

func (r *StoreRegistry) RemoveStoreByID(sid string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.stores, sid)

	storeDir := filepath.Join(r.dataDir, "stores", sid)
	if err := os.RemoveAll(storeDir); err != nil {
		return fmt.Errorf("remove store dir: %w", err)
	}

	slog.Info("SDA: store removed")
	return nil
}
