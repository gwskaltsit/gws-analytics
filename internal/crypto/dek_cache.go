package crypto

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// DEKCache caches per-user DEK ciphers. Implements envelope decryption:
//
//	apiKey + install_salt --(Argon2id)--> KEK_user
//	AES-GCM(KEK_user, encrypted_DEK on disk) ----> DEK_user
//	the cipher from DEK_user is used by all subsystems (accounts, sync, sda, fees)
//
// The DEK is cached in memory with a TTL — otherwise Argon2id (~100ms) on every request kills latency.
// Cache key — StoreID(apiKey).
type DEKCache struct {
	mu          sync.RWMutex
	entries     map[string]*dekEntry // sid → entry
	masterKEK   []byte               // KEK for encrypting DEK files (don't Wipe — needed until shutdown)
	installSalt []byte               // per-install salt for Argon2id
	dekDir      string               // where to store dek.enc files (data/users/{sid}/dek.enc)
	ttl         time.Duration
}

type dekEntry struct {
	cipher    *CryptoManager
	expiresAt time.Time
}

// NewDEKCache. masterKEK and installSalt are copied — the caller may Wipe the original.
func NewDEKCache(secrets *MasterSecrets, dekDir string, ttl time.Duration) *DEKCache {
	kek := make([]byte, len(secrets.KEK))
	salt := make([]byte, len(secrets.Salt))
	copy(kek, secrets.KEK)
	copy(salt, secrets.Salt)
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	return &DEKCache{
		entries:     make(map[string]*dekEntry),
		masterKEK:   kek,
		installSalt: salt,
		dekDir:      dekDir,
		ttl:         ttl,
	}
}

// GetCipher returns the CryptoManager for the given user.
// On the first call it derives the KEK via Argon2id (slow, ~100ms),
// loads or creates the DEK file, and caches the cipher.
func (c *DEKCache) GetCipher(apiKey string) (*CryptoManager, error) {
	sid := StoreID(apiKey)

	// Fast path — cache hit, not expired
	c.mu.RLock()
	if e, ok := c.entries[sid]; ok && time.Now().Before(e.expiresAt) {
		c.mu.RUnlock()
		return e.cipher, nil
	}
	c.mu.RUnlock()

	// Slow path — derive KEK, load/create DEK
	c.mu.Lock()
	defer c.mu.Unlock()

	if e, ok := c.entries[sid]; ok && time.Now().Before(e.expiresAt) {
		return e.cipher, nil
	}

	kekUser := DeriveUserKEK(apiKey, c.installSalt)
	defer wipe(kekUser) // KEK_user lives only during the unwrap

	kekCipher, err := NewCryptoManagerFromKey(kekUser)
	if err != nil {
		return nil, fmt.Errorf("kek cipher: %w", err)
	}

	dekPath := filepath.Join(c.dekDir, sid, "dek.enc")
	aad := []byte(AADDEK(sid))

	dek, err := c.loadOrCreateDEK(kekCipher, dekPath, aad)
	if err != nil {
		return nil, err
	}
	defer wipe(dek)

	dataCipher, err := NewCryptoManagerFromKey(dek)
	if err != nil {
		return nil, fmt.Errorf("data cipher: %w", err)
	}

	c.entries[sid] = &dekEntry{
		cipher:    dataCipher,
		expiresAt: time.Now().Add(c.ttl),
	}
	return dataCipher, nil
}

// GetDEK returns the raw 32-byte DEK for a user. Does the same as GetCipher
// (Argon2id KEK_user → unwrap dek.enc) but returns bytes, not a cipher.
// Used at login to place the DEK into the session (encrypted under the master KEK).
// After that the apiKey can be discarded — the session holds the DEK directly.
func (c *DEKCache) GetDEK(apiKey string) ([]byte, error) {
	sid := StoreID(apiKey)
	kekUser := DeriveUserKEK(apiKey, c.installSalt)
	defer wipe(kekUser)

	kekCipher, err := NewCryptoManagerFromKey(kekUser)
	if err != nil {
		return nil, fmt.Errorf("kek cipher: %w", err)
	}

	dekPath := filepath.Join(c.dekDir, sid, "dek.enc")
	aad := []byte(AADDEK(sid))

	dek, err := c.loadOrCreateDEK(kekCipher, dekPath, aad)
	if err != nil {
		return nil, err
	}
	return dek, nil
}

// Invalidate drops the cache for a user — needed after an API key rotation.
func (c *DEKCache) Invalidate(apiKey string) {
	sid := StoreID(apiKey)
	c.mu.Lock()
	delete(c.entries, sid)
	c.mu.Unlock()
}

// RemoveBySID fully removes a user's DEK: evict from cache + delete data/users/<sid>/
// (dek.enc). Used on removeuser and to clean up the old sid after key rotation.
// Idempotent: RemoveAll on a non-existent dir = nil.
func (c *DEKCache) RemoveBySID(sid string) error {
	c.mu.Lock()
	delete(c.entries, sid)
	c.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(c.dekDir, sid)); err != nil {
		return fmt.Errorf("remove dek dir: %w", err)
	}
	return nil
}

// EvictExpired clears expired entries. Run it in a background loop.
func (c *DEKCache) EvictExpired() {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for sid, e := range c.entries {
		if now.After(e.expiresAt) {
			delete(c.entries, sid)
		}
	}
}

// StartEviction starts a goroutine doing periodic cleanup. ctx.Done() = stop.
func (c *DEKCache) StartEviction(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				c.EvictExpired()
			}
		}
	}()
}

func (c *DEKCache) loadOrCreateDEK(kekCipher *CryptoManager, path string, aad []byte) ([]byte, error) {
	// Try load
	blob, err := readFileIfExists(path)
	if err != nil {
		return nil, fmt.Errorf("read dek: %w", err)
	}
	if blob != nil {
		dek, err := kekCipher.Decrypt(blob, aad)
		if err != nil {
			return nil, fmt.Errorf("unwrap dek: %w", err)
		}
		if len(dek) != KEY_SIZE {
			return nil, fmt.Errorf("dek wrong size: %d", len(dek))
		}
		return dek, nil
	}

	// Generate new DEK
	dek := make([]byte, KEY_SIZE)
	if _, err := io.ReadFull(rand.Reader, dek); err != nil {
		return nil, fmt.Errorf("gen dek: %w", err)
	}

	// Wrap with KEK_user and persist
	wrapped, err := kekCipher.Encrypt(dek, aad)
	if err != nil {
		wipe(dek)
		return nil, fmt.Errorf("wrap dek: %w", err)
	}
	if err := AtomicWriteFile(path, wrapped, 0600); err != nil {
		wipe(dek)
		return nil, fmt.Errorf("persist dek: %w", err)
	}
	return dek, nil
}

func readFileIfExists(path string) ([]byte, error) {
	data, err := readFile(path)
	if err != nil {
		if isNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return data, nil
}
