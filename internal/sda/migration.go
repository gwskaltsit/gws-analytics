package sda

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"gws-prod/internal/auth"
	"gws-prod/internal/crypto"
)

// MigrateGlobalStore migrates the global accounts.json into per-user stores.
// No-op if accounts.json doesn't exist (already migrated or a fresh install).
//
// IMPORTANT: after switching users.json to a hash-only format, raw API keys are
// no longer available. If the global store hasn't been migrated yet, manual
// intervention is required.
func MigrateGlobalStore(dataDir string, masterCrypto *crypto.CryptoManager, users *auth.UserManager, registry *StoreRegistry) error {
	accountsPath := filepath.Join(dataDir, "accounts.json")

	if _, err := os.Stat(accountsPath); os.IsNotExist(err) {
		return nil // Already migrated or a fresh install.
	}

	// The global accounts.json exists, but raw API keys are no longer stored.
	// Back up the file and warn — manual migration if needed.
	slog.Warn("SDA: found unmigrated accounts.json — raw API keys aren't stored, automatic migration isn't possible")
	slog.Info("SDA: accounts.json moved to accounts.json.migrated")

	return backupGlobalStore(accountsPath)
}

// backupGlobalStore renames accounts.json → accounts.json.migrated.
func backupGlobalStore(accountsPath string) error {
	backupPath := accountsPath + ".migrated"
	if err := os.Rename(accountsPath, backupPath); err != nil {
		return fmt.Errorf("backup global store: %w", err)
	}
	slog.Info("SDA: backup", "from", filepath.Base(accountsPath), "to", filepath.Base(backupPath))
	return nil
}
