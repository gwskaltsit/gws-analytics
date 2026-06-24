package sda

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"gws-prod/internal/crypto"
)

// AccountManager is a thread-safe manager for SDA accounts. The sid is bound to the AAD.
type AccountManager struct {
	mu       sync.RWMutex
	accounts map[string]*Account
	dataDir  string
	filePath string
	cm       *crypto.CryptoManager
	aad      string
}

// persistedData is the on-disk format for accounts.json (encrypted with AES-256-GCM).
type persistedData struct {
	Accounts []persistedAccount `json:"accounts"`
}

type persistedAccount struct {
	MaFile   MaFile `json:"ma_file"`
	Password string `json:"password,omitempty"`
}

// NewAccountManager creates a manager and loads accounts. The sid ties the blob to a user via the AAD.
func NewAccountManager(dataDir string, cm *crypto.CryptoManager, sid string) (*AccountManager, error) {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}

	m := &AccountManager{
		accounts: make(map[string]*Account),
		dataDir:  dataDir,
		filePath: filepath.Join(dataDir, "accounts.enc"),
		cm:       cm,
		aad:      crypto.AADSDAAccounts(sid),
	}

	if err := m.load(); err != nil {
		return nil, fmt.Errorf("load accounts: %w", err)
	}

	return m, nil
}

// ListAccounts returns the status of every account along with live codes.
func (m *AccountManager) ListAccounts() []AccountStatus {
	// Collect account pointers under mgr.mu.RLock.
	m.mu.RLock()
	accs := make([]*Account, 0, len(m.accounts))
	for _, acc := range m.accounts {
		accs = append(accs, acc)
	}
	m.mu.RUnlock()
	// mgr.mu is released — now it's safe to lock acc.mu.
	// (Login takes acc.mu → mgr.mu, so the reverse order would deadlock.)

	statuses := make([]AccountStatus, 0, len(accs))
	for _, acc := range accs {
		code, remaining, err := GenerateAuthCode(acc.MaFile.SharedSecret)
		if err != nil {
			code = "ERROR"
			remaining = 0
		}

		statuses = append(statuses, AccountStatus{
			Name:          acc.MaFile.AccountName,
			SteamID:       acc.SteamID(),
			AuthCode:      code,
			TimeRemaining: remaining,
			HasPassword:   acc.GetPassword() != "",
			HasSession:    acc.HasRefreshToken(),
			SessionActive: acc.IsSessionActive(),
		})
	}

	// Stable sort by name.
	sort.Slice(statuses, func(i, j int) bool {
		return statuses[i].Name < statuses[j].Name
	})

	return statuses
}

// GetAccount returns an account by name.
func (m *AccountManager) GetAccount(name string) (*Account, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	acc, ok := m.accounts[name]
	return acc, ok
}

// AddAccount adds an account from a maFile with an optional password.
func (m *AccountManager) AddAccount(maFile MaFile, password string) error {
	if maFile.AccountName == "" {
		return fmt.Errorf("account_name is empty")
	}
	if maFile.SharedSecret == "" {
		return fmt.Errorf("shared_secret is empty")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.accounts[maFile.AccountName]; exists {
		return fmt.Errorf("account %q already exists", maFile.AccountName)
	}

	m.accounts[maFile.AccountName] = &Account{
		MaFile:   maFile,
		Password: password,
	}

	return m.persist()
}

// RemoveAccount removes an account by name.
func (m *AccountManager) RemoveAccount(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.accounts[name]; !exists {
		return fmt.Errorf("account %q not found", name)
	}

	delete(m.accounts, name)

	// Clear session state.
	removeSessionState(name)

	return m.persist()
}

// UpdatePassword updates an account's password.
func (m *AccountManager) UpdatePassword(name, password string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	acc, exists := m.accounts[name]
	if !exists {
		return fmt.Errorf("account %q not found", name)
	}

	// Held under mgr.mu.Lock: persist reads acc.Password, so the mutation and persist are atomic.
	acc.Password = password
	return m.persist()
}

// load reads accounts from the encrypted file.
func (m *AccountManager) load() error {
	raw, err := os.ReadFile(m.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // File doesn't exist yet — fine.
		}
		return fmt.Errorf("read accounts file: %w", err)
	}

	// Decrypt. There is no plaintext fallback: strict format, no implicit migrations.
	data, err := m.cm.Decrypt(raw, []byte(m.aad))
	if err != nil {
		return fmt.Errorf("decrypt accounts file: %w", err)
	}

	var pd persistedData
	if err := json.Unmarshal(data, &pd); err != nil {
		return fmt.Errorf("parse accounts file: %w", err)
	}

	for _, pa := range pd.Accounts {
		m.accounts[pa.MaFile.AccountName] = &Account{
			MaFile:   pa.MaFile,
			Password: pa.Password,
		}
	}

	slog.Info("SDA: accounts loaded", "count", len(m.accounts))
	return nil
}

// persist writes accounts to the encrypted file (caller must hold the Lock!).
func (m *AccountManager) persist() error {
	pd := persistedData{
		Accounts: make([]persistedAccount, 0, len(m.accounts)),
	}

	// Sort for stable output.
	names := make([]string, 0, len(m.accounts))
	for name := range m.accounts {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		acc := m.accounts[name]
		// Don't take acc.mu here: Login holds acc.mu (via defer) when it calls persist,
		// and sync.Mutex isn't reentrant → deadlock. Thread safety relies on every caller
		// (Login, UpdatePassword, Add, Remove) finishing its acc.* mutations before
		// calling persist.
		pd.Accounts = append(pd.Accounts, persistedAccount{
			MaFile:   acc.MaFile,
			Password: acc.Password,
		})
	}

	jsonData, err := json.MarshalIndent(pd, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal accounts: %w", err)
	}

	encrypted, err := m.cm.Encrypt(jsonData, []byte(m.aad))
	if err != nil {
		return fmt.Errorf("encrypt accounts: %w", err)
	}

	// Atomic write via the shared helper (fsync + Windows-safe rename).
	if err := crypto.AtomicWriteFile(m.filePath, encrypted, 0600); err != nil {
		return fmt.Errorf("atomic write: %w", err)
	}
	return nil
}
