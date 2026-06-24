package auth

import (
	"fmt"
	"log/slog"

	"gws-prod/internal/crypto"
)

// StoreMigrator is a registry of per-user encrypted data that can re-encrypt (rotation)
// and delete (removeuser/cleanup) data by store-id. Implemented by: SDA, accounts, trades, fees.
type StoreMigrator interface {
	MigrateStore(oldSID string, oldCipher *crypto.CryptoManager, newSID string, newCipher *crypto.CryptoManager) error
	RemoveStoreByID(sid string) error
}

// StoreCoordinator is the single point managing the lifecycle of per-tenant encrypted
// stores: API key rotation (rekey of all subsystems) and full tenant purge.
//
// It used to live as package globals (migrators/purgeDEK) in internal/sda — moved into auth as
// an injectable service: removes global state and decouples the Telegram bot from sda.
type StoreCoordinator struct {
	users     *UserManager
	dek       *crypto.DEKCache
	migrators []StoreMigrator
}

// NewStoreCoordinator assembles the coordinator. migrators — all subsystem registries (SDA/accounts/
// trades/fees); order doesn't matter (migration/purge are idempotent by sid).
func NewStoreCoordinator(users *UserManager, dek *crypto.DEKCache, migrators ...StoreMigrator) *StoreCoordinator {
	return &StoreCoordinator{users: users, dek: dek, migrators: migrators}
}

// RotateKey generates a new API key and re-encrypts ALL of the user's stores from the old sid to the new.
// oldKey is required (needed to derive the old KEK) and is checked against the hash. Swap-last semantics:
// the old key stays valid until the very final commit; on any error we roll back, leaving the old
// data/key intact.
func (c *StoreCoordinator) RotateKey(user *User, oldKey string) (string, error) {
	if user == nil {
		return "", fmt.Errorf("user is nil")
	}
	if crypto.HashAPIKey(oldKey) != user.APIKeyHash {
		return "", fmt.Errorf("invalid api key")
	}

	oldSID := crypto.StoreID(oldKey)
	oldCipher, err := c.dek.GetCipher(oldKey)
	if err != nil {
		return "", fmt.Errorf("old cipher: %w", err)
	}

	// Generate the key but do NOT commit it — the old one stays valid until the end (swap-last).
	newKey, err := GenerateAPIKey()
	if err != nil {
		return "", fmt.Errorf("generate key: %w", err)
	}
	newSID := crypto.StoreID(newKey)
	newCipher, err := c.dek.GetCipher(newKey) // creates data/users/<newSID>/dek.enc
	if err != nil {
		return newKey, fmt.Errorf("new cipher: %w", err)
	}

	// 1. Copy-only migration: write to newSID, do NOT touch the old data.
	for _, m := range c.migrators {
		if err := m.MigrateStore(oldSID, oldCipher, newSID, newCipher); err != nil {
			c.PurgeTenant(newSID) // rollback: drop the partial copy; old key/data stay intact
			return "", fmt.Errorf("migration failed (old key remains valid): %w", err)
		}
	}

	// 2. Commit the key change LAST. Until here the user logs in with the old key.
	if err := c.users.CommitKeyRotation(user.TelegramID, newKey); err != nil {
		c.PurgeTenant(newSID) // key didn't change → discard the migrated copy
		return "", fmt.Errorf("commit rotation failed (old key remains valid): %w", err)
	}

	// 3. Success: the old sid is no longer needed — clean it up (best-effort).
	c.PurgeTenant(oldSID)
	slog.Info("api key rotated", "migrated_stores", len(c.migrators))
	return newKey, nil
}

// PurgeTenant fully removes all per-tenant data for sid: trading (accounts/purchases/sales/
// fees), SDA, dek.enc. Best-effort — errors are logged, not fatal. Removing the user from
// users.enc is separate (sessions die on their own: findByHash → nil on every request).
func (c *StoreCoordinator) PurgeTenant(sid string) {
	if sid == "" {
		return
	}
	for _, m := range c.migrators {
		if err := m.RemoveStoreByID(sid); err != nil {
			slog.Warn("purge tenant: failed to remove store", "err", err)
		}
	}
	if c.dek != nil {
		if err := c.dek.RemoveBySID(sid); err != nil {
			slog.Warn("purge tenant: failed to remove dek", "err", err)
		}
	}
}
