package auth

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gwscrypto "gws-prod/internal/crypto"
)

const (
	USERS_FILE    = "users.enc"
	USER_KEY_SIZE = 32 // 32 bytes → 64 hex chars
)

// User is a platform user linked to Telegram.
// APIKeyHash stores sha256(apiKey) — the original key is NEVER saved on the server.
// Login is set by the user via the bot (/setlogin) after receiving their API key.
// An empty Login means the user hasn't finished registration and cannot log into the site.
type User struct {
	TelegramID int64    `json:"telegram_id"`
	Login      string   `json:"login"` // user-chosen, lowercase, unique, [a-z0-9_-] 3-32. Empty until set.
	APIKeyHash string   `json:"api_key_hash"`
	Role       Role     `json:"role"`     // RoleAdmin | RoleUser
	Accounts   []string `json:"accounts"` // allowed Steam accounts (empty = all, for admin)
	CreatedAt  int64    `json:"created_at"`
	LastAccess int64    `json:"last_access"`
	LastIP     string   `json:"last_ip,omitempty"`
}

// DisplayName — what to show in the UI. If Login is empty (registration unfinished), falls back.
func (u *User) DisplayName() string {
	if u.Login != "" {
		return u.Login
	}
	return "user-" + hashTelegramID(u.TelegramID)
}

// Role is a typed role: guards against typos when adding new roles.
type Role string

const (
	RoleAdmin Role = "admin"
	RoleUser  Role = "user"
)

// IsAdmin reports whether the user has the admin role.
func (u *User) IsAdmin() bool {
	return u.Role == RoleAdmin
}

// UserManager — thread-safe user management.
type UserManager struct {
	mu       sync.RWMutex
	users    map[string]*User // apiKeyHash → *User
	filePath string
	crypto   *gwscrypto.CryptoManager
}

// persistedUsers — on-disk format of users.json (encrypted with AES-256-GCM).
type persistedUsers struct {
	Users []User `json:"users"`
}

// NewUserManager creates the user manager.
// On first run it auto-creates an admin user and emits the key ONCE.
func NewUserManager(dataDir string, crypto *gwscrypto.CryptoManager, adminTelegramID int64) (*UserManager, error) {
	m := &UserManager{
		users:    make(map[string]*User),
		filePath: filepath.Join(dataDir, USERS_FILE),
		crypto:   crypto,
	}

	if err := m.load(); err != nil {
		return nil, fmt.Errorf("load users: %w", err)
	}

	// Auto-create admin on first run
	if len(m.users) == 0 {
		adminKey, err := generateAPIKey()
		if err != nil {
			return nil, fmt.Errorf("generate admin key: %w", err)
		}

		hash := gwscrypto.HashAPIKey(adminKey)
		admin := &User{
			TelegramID: adminTelegramID,
			Login:      "admin", // default for admin — can be changed via /setlogin
			APIKeyHash: hash,
			Role:       RoleAdmin,
			Accounts:   nil,
			CreatedAt:  time.Now().Unix(),
		}

		m.users[hash] = admin
		if err := m.persist(); err != nil {
			return nil, fmt.Errorf("persist admin user: %w", err)
		}

		// The key is NOT printed to stdout/journal. Write it to a separate file with mode 0400.
		// The operator must copy it to a secure location and delete the file manually.
		initKeyPath := filepath.Join(dataDir, "INITIAL_ADMIN_KEY.txt")
		content := fmt.Sprintf(
			"Admin API Key:\n%s\n\n"+
				"WARNING:\n"+
				"  1. Copy the key into a secure store (1Password / Bitwarden / Vault).\n"+
				"  2. Delete this file: rm -f %s\n"+
				"  3. The server keeps only the sha256 hash; the key cannot be recovered.\n"+
				"  4. A leak of this file = full compromise of admin access.\n",
			adminKey, initKeyPath,
		)
		if err := os.WriteFile(initKeyPath, []byte(content), 0400); err != nil {
			return nil, fmt.Errorf("write initial admin key file: %w", err)
		}
		slog.Info("Admin user created", "key_file", initKeyPath,
			"action", "COPY the key from the file, then delete the file")
		Audit(ActionAdminCreated, "tg_id_hash", hashTelegramID(adminTelegramID))
	}

	slog.Info("Users loaded", "count", len(m.users))
	return m, nil
}

// ResolveKey looks up a user by API key via hash lookup.
// The original key is NOT stored — we compare sha256(input) with the saved hash.
func (m *UserManager) ResolveKey(apiKey string) *User {
	m.mu.RLock()
	defer m.mu.RUnlock()

	hash := gwscrypto.HashAPIKey(apiKey)
	return m.users[hash]
}

// findByHash — internal lookup by api_key_hash (for session resolution).
func (m *UserManager) findByHash(hash string) *User {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.users[hash]
}

// TouchAccessByHash updates LastAccess and LastIP for an already-computed hash (in memory, no persist).
func (m *UserManager) TouchAccessByHash(hash string, ip string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if u, ok := m.users[hash]; ok {
		u.LastAccess = time.Now().Unix()
		u.LastIP = ip
	}
}

// AddUser adds a new user. Login is NOT set — the user does it themselves
// via /setlogin in the bot after receiving the key. Returns the raw API key to send.
func (m *UserManager) AddUser(telegramID int64, accounts []string) (string, error) {
	apiKey, err := generateAPIKey()
	if err != nil {
		return "", fmt.Errorf("generate key: %w", err)
	}

	hash := gwscrypto.HashAPIKey(apiKey)

	m.mu.Lock()
	defer m.mu.Unlock()

	for _, u := range m.users {
		if u.TelegramID == telegramID {
			return "", fmt.Errorf("user with telegram_id %d already exists", telegramID)
		}
	}

	user := &User{
		TelegramID: telegramID,
		Login:      "", // user finishes registration via /setlogin
		APIKeyHash: hash,
		Role:       RoleUser,
		Accounts:   accounts,
		CreatedAt:  time.Now().Unix(),
	}

	m.users[hash] = user
	if err := m.persist(); err != nil {
		delete(m.users, hash)
		return "", fmt.Errorf("persist: %w", err)
	}

	Audit(ActionUserCreated, "tg_id_hash", hashTelegramID(telegramID))
	return apiKey, nil
}

// RemoveUser removes a user by TelegramID.
// Returns the StoreID of the removed user (for store cleanup).
func (m *UserManager) RemoveUser(telegramID int64) (storeID string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for hash, u := range m.users {
		if u.TelegramID == telegramID {
			if u.IsAdmin() {
				return "", fmt.Errorf("cannot remove admin user")
			}
			sid := gwscrypto.StoreIDFromHash(hash)
			delete(m.users, hash)
			if err := m.persist(); err != nil {
				return "", err
			}
			Audit(ActionUserRemoved, "tg_id_hash", hashTelegramID(telegramID))
			return sid, nil
		}
	}
	return "", fmt.Errorf("user with telegram_id %d not found", telegramID)
}

// UpdateAccounts updates the user's list of allowed SDA accounts.
// Login is a separate command — SetLogin (set by the user via the bot).
func (m *UserManager) UpdateAccounts(telegramID int64, accounts []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, u := range m.users {
		if u.TelegramID == telegramID {
			u.Accounts = accounts
			return m.persist()
		}
	}
	return fmt.Errorf("user with telegram_id %d not found", telegramID)
}

// SetLogin sets/changes the user's login. Called from the Telegram bot (where tg_id
// is validated by Telegram as the sender). Returns an error on an invalid format
// or a taken login.
func (m *UserManager) SetLogin(telegramID int64, newLogin string) error {
	clean, err := normalizeLogin(newLogin)
	if err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Check uniqueness among other users.
	for _, u := range m.users {
		if u.TelegramID != telegramID && u.Login == clean {
			return fmt.Errorf("login %q is already taken", clean)
		}
	}

	for _, u := range m.users {
		if u.TelegramID == telegramID {
			u.Login = clean
			if err := m.persist(); err != nil {
				return err
			}
			Audit(ActionUserUpdated, "tg_id_hash", hashTelegramID(telegramID))
			return nil
		}
	}
	return fmt.Errorf("user with telegram_id %d not found — an admin must run /adduser first", telegramID)
}

// SetRole changes a registered user's role (promote/demote admin). The user must exist.
func (m *UserManager) SetRole(telegramID int64, role Role) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, u := range m.users {
		if u.TelegramID == telegramID {
			u.Role = role
			if err := m.persist(); err != nil {
				return err
			}
			Audit(ActionUserUpdated, "tg_id_hash", hashTelegramID(telegramID))
			return nil
		}
	}
	return fmt.Errorf("user with telegram_id %d not found", telegramID)
}

// ResolveByLogin looks up a user by login (case-insensitive). nil if not found.
func (m *UserManager) ResolveByLogin(login string) *User {
	clean := strings.ToLower(strings.TrimSpace(login))
	if clean == "" {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, u := range m.users {
		if u.Login == clean {
			return u
		}
	}
	return nil
}

// normalizeLogin validates and normalizes a login: lowercase, [a-z0-9_-], 3-32 chars,
// not reserved.
func normalizeLogin(s string) (string, error) {
	clean := strings.ToLower(strings.TrimSpace(s))
	if len(clean) < 3 || len(clean) > 32 {
		return "", fmt.Errorf("login must be 3-32 characters")
	}
	for _, r := range clean {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return "", fmt.Errorf("login may contain only latin letters, digits, _ and -")
		}
	}
	switch clean {
	case "admin", "system", "null", "me", "root", "anonymous", "user":
		return "", fmt.Errorf("login %q is reserved", clean)
	}
	return clean, nil
}

// GenerateAPIKey generates a new API key WITHOUT changing state. For swap-last rotation:
// first migrate data to the new sid, and only then commit the key (CommitKeyRotation).
func GenerateAPIKey() (string, error) {
	return generateAPIKey()
}

// CommitKeyRotation atomically changes the user's key hash to newKey — the LAST step
// of rotation (swap-last). Call ONLY after all stores have been migrated oldSID→newSID.
// Until then the old key stays valid, so a migration failure does not lock the user out.
func (m *UserManager) CommitKeyRotation(telegramID int64, newKey string) error {
	newHash := gwscrypto.HashAPIKey(newKey)

	m.mu.Lock()
	defer m.mu.Unlock()

	for oldHash, u := range m.users {
		if u.TelegramID == telegramID {
			delete(m.users, oldHash)
			u.APIKeyHash = newHash
			m.users[newHash] = u
			if err := m.persist(); err != nil {
				// Rollback in-memory swap
				delete(m.users, newHash)
				u.APIKeyHash = oldHash
				m.users[oldHash] = u
				return fmt.Errorf("persist: %w", err)
			}
			Audit(ActionKeyRotated, "tg_id_hash", hashTelegramID(telegramID))
			return nil
		}
	}
	return fmt.Errorf("user with telegram_id %d not found", telegramID)
}

// ListUsers returns a list of all users (hashes masked).
func (m *UserManager) ListUsers() []User {
	m.mu.RLock()
	defer m.mu.RUnlock()

	users := make([]User, 0, len(m.users))
	for _, u := range m.users {
		// Mask the hash — show only the first 8 chars
		masked := u.APIKeyHash
		if len(masked) > 8 {
			masked = masked[:8] + "..."
		}
		users = append(users, User{
			TelegramID: u.TelegramID,
			Login:      u.Login,
			APIKeyHash: masked,
			Role:       u.Role,
			Accounts:   u.Accounts,
			CreatedAt:  u.CreatedAt,
			LastAccess: u.LastAccess,
			LastIP:     u.LastIP,
		})
	}

	sort.Slice(users, func(i, j int) bool {
		return users[i].Login < users[j].Login
	})

	return users
}

// ForEachUser calls fn for each user.
// We take a snapshot under RLock and release the lock BEFORE the callback — a slow
// callback doesn't block writes (AddUser/RemoveUser).
func (m *UserManager) ForEachUser(fn func(user User)) {
	m.mu.RLock()
	snapshot := make([]User, 0, len(m.users))
	for _, u := range m.users {
		snapshot = append(snapshot, *u)
	}
	m.mu.RUnlock()

	for _, u := range snapshot {
		fn(u)
	}
}

// ClearAccountsList clears Accounts[] for all users and persists.
func (m *UserManager) ClearAccountsList() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, u := range m.users {
		u.Accounts = nil
	}

	return m.persist()
}

// FindByTelegramID looks up a user by Telegram ID.
// Returns a copy — safe to read without mutating the original.
func (m *UserManager) FindByTelegramID(tgID int64) *User {
	m.mu.RLock()
	defer m.mu.RUnlock()

	for _, u := range m.users {
		if u.TelegramID == tgID {
			cp := *u
			return &cp
		}
	}
	return nil
}

// load reads users from the encrypted file. Strict format — no implicit migrations.
func (m *UserManager) load() error {
	raw, err := os.ReadFile(m.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read users file: %w", err)
	}

	data, err := m.crypto.Decrypt(raw, []byte(gwscrypto.AADUsers))
	if err != nil {
		return fmt.Errorf("decrypt users file: %w", err)
	}

	var pd persistedUsers
	if err := json.Unmarshal(data, &pd); err != nil {
		return fmt.Errorf("parse users file: %w", err)
	}

	for i := range pd.Users {
		u := pd.Users[i]
		if u.APIKeyHash == "" {
			return fmt.Errorf("user without api_key_hash (raw-key format is no longer supported)")
		}
		m.users[u.APIKeyHash] = &u
	}
	return nil
}

// persist saves users to the encrypted file (call under Lock!).
func (m *UserManager) persist() error {
	pd := persistedUsers{
		Users: make([]User, 0, len(m.users)),
	}

	for _, u := range m.users {
		pd.Users = append(pd.Users, *u)
	}

	sort.Slice(pd.Users, func(i, j int) bool {
		return pd.Users[i].Login < pd.Users[j].Login
	})

	jsonData, err := json.MarshalIndent(pd, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal users: %w", err)
	}

	encrypted, err := m.crypto.Encrypt(jsonData, []byte(gwscrypto.AADUsers))
	if err != nil {
		return fmt.Errorf("encrypt users: %w", err)
	}

	// Atomic write via shared helper (fsync + Windows-safe rename + tmp cleanup)
	if err := gwscrypto.AtomicWriteFile(m.filePath, encrypted, 0600); err != nil {
		return fmt.Errorf("atomic write: %w", err)
	}
	return nil
}

// hashTelegramID returns a short hash of the telegram ID — for audit logs without PII.
func hashTelegramID(id int64) string {
	s := gwscrypto.HashAPIKey(strconv.FormatInt(id, 10))
	return s[:12]
}

// generateAPIKey generates a cryptographically secure API key (64 hex chars).
func generateAPIKey() (string, error) {
	key := make([]byte, USER_KEY_SIZE)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return "", fmt.Errorf("generate random bytes: %w", err)
	}
	return hex.EncodeToString(key), nil
}
