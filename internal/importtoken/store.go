// Package importtoken provides scoped bearer tokens for the browser extension (push import).
//
// A token is a long-lived machine credential with scope:"import". Like a session, it holds the
// user's DEK encrypted under the master KEK — so it can read/write their trade data, BUT the scope
// restricts access to import endpoints ONLY (see auth.RequireImport). The token holds no api_key:
// it can't rotate keys, use SDA, or read analytics. It's revocable and is invalidated on /newkey
// (its UserHash stops resolving).
//
// Threat model: a leak (import_tokens.enc + master.secrets) grants read/write of the trade data
// of users with an active token — same as sessions.enc, but with a narrower scope.
package importtoken

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"gws-prod/internal/crypto"
)

const (
	tokenBytes  = 32                   // 256 bits
	tokenPrefix = "gwsi_"              // recognizable prefix in the extension config
	AbsoluteTTL = 180 * 24 * time.Hour // machine token: hard cap of 180 days, no idle TTL
	aadContext  = "import_tokens:v1"
)

// Token is a single import token (one browser/extension instance for a user).
type Token struct {
	ID           string    `json:"id"`        // the bearer token itself (secret; lives in the extension)
	UserHash     string    `json:"user_hash"` // api_key_hash used to look up the user
	EncryptedDEK []byte    `json:"enc_dek"`   // AES-GCM(masterKEK, DEK_32B) + AAD
	Label        string    `json:"label,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	LastUsed     time.Time `json:"last_used,omitzero"`
}

// Info is the public info shown in the UI (without the token secret).
type Info struct {
	IDHash    string    `json:"id_hash"` // sha256(token)[:16] — stable public id used for revoke
	Label     string    `json:"label,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	LastUsed  time.Time `json:"last_used,omitzero"`
}

// IsExpired checks only the absolute cap (no idle: a machine token doesn't expire from inactivity).
func (t *Token) IsExpired(now time.Time) bool {
	return now.Sub(t.CreatedAt) > AbsoluteTTL
}

// IDHash is the token's stable public id (sha256(token)[:16]); same as Info.IDHash.
func (t *Token) IDHash() string { return hashID(t.ID) }

// hashID is the token's public id (for UI/revoke); it doesn't reveal the secret.
func hashID(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])[:16]
}

// dekAAD is the AAD for EncryptedDEK (derived from the token hash so the secret isn't put in the AAD).
func dekAAD(token string) []byte {
	return []byte("import_dek:" + hashID(token) + ":v1")
}

// Store is a thread-safe store of import tokens, persisted encrypted under the master KEK.
type Store struct {
	mu       sync.RWMutex
	tokens   map[string]*Token
	cm       *crypto.CryptoManager
	filePath string
	dirty    bool
}

type persisted struct {
	Tokens []Token `json:"tokens"`
}

// New loads tokens from disk (if the file exists). Encryption uses the master cm.
func New(cm *crypto.CryptoManager, filePath string) (*Store, error) {
	s := &Store{
		tokens:   make(map[string]*Token),
		cm:       cm,
		filePath: filePath,
	}
	if err := s.load(); err != nil {
		return nil, fmt.Errorf("load import tokens: %w", err)
	}
	return s, nil
}

func (s *Store) load() error {
	if _, err := os.Stat(s.filePath); os.IsNotExist(err) {
		return nil
	}
	var pd persisted
	if err := crypto.LoadEncryptedJSON(s.cm, s.filePath, aadContext, &pd); err != nil {
		return err
	}
	now := time.Now()
	for i := range pd.Tokens {
		t := pd.Tokens[i]
		if t.IsExpired(now) {
			continue
		}
		s.tokens[t.ID] = &t
	}
	return nil
}

// persistLocked writes state to disk. Call under Lock.
func (s *Store) persistLocked() error {
	pd := persisted{Tokens: make([]Token, 0, len(s.tokens))}
	for _, t := range s.tokens {
		pd.Tokens = append(pd.Tokens, *t)
	}
	if err := crypto.SaveEncryptedJSON(s.cm, s.filePath, aadContext, pd); err != nil {
		return fmt.Errorf("save import tokens: %w", err)
	}
	s.dirty = false
	return nil
}

// Create makes a new token for the user. dek (32B) is encrypted under the master KEK. The caller
// is responsible for wipe(dek). Returns the raw token (shown to the user ONCE).
func (s *Store) Create(userHash string, dek []byte, label string) (string, error) {
	if len(dek) == 0 {
		return "", errors.New("dek required")
	}
	buf := make([]byte, tokenBytes)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", fmt.Errorf("random: %w", err)
	}
	token := tokenPrefix + hex.EncodeToString(buf)

	encDEK, err := s.cm.Encrypt(dek, dekAAD(token))
	if err != nil {
		return "", fmt.Errorf("encrypt dek: %w", err)
	}

	now := time.Now()
	t := &Token{
		ID:           token,
		UserHash:     userHash,
		EncryptedDEK: encDEK,
		Label:        label,
		CreatedAt:    now,
		LastUsed:     now,
	}

	s.mu.Lock()
	s.tokens[token] = t
	if err := s.persistLocked(); err != nil {
		delete(s.tokens, token)
		s.mu.Unlock()
		return "", err
	}
	s.mu.Unlock()

	return token, nil
}

// Resolve looks up a raw token and refreshes LastUsed (persisted lazily via FlushIfDirty).
// Returns a copy (with ID and EncryptedDEK), or nil if missing/expired.
func (s *Store) Resolve(token string) *Token {
	if token == "" {
		return nil
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tokens[token]
	if !ok {
		return nil
	}
	if t.IsExpired(now) {
		delete(s.tokens, token)
		s.dirty = true
		return nil
	}
	t.LastUsed = now
	s.dirty = true
	cp := *t
	return &cp
}

// GetDEK decrypts the DEK from a token. Returns 32B. The caller is responsible for wipe.
func (s *Store) GetDEK(t *Token) ([]byte, error) {
	if t == nil || len(t.EncryptedDEK) == 0 {
		return nil, errors.New("token has no dek")
	}
	pt, err := s.cm.Decrypt(t.EncryptedDEK, dekAAD(t.ID))
	if err != nil {
		return nil, fmt.Errorf("decrypt dek: %w", err)
	}
	return pt, nil
}

// ListForUser returns public info about a user's tokens (for the UI).
func (s *Store) ListForUser(userHash string) []Info {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now()
	var out []Info
	for _, t := range s.tokens {
		if t.UserHash != userHash || t.IsExpired(now) {
			continue
		}
		out = append(out, Info{
			IDHash:    hashID(t.ID),
			Label:     t.Label,
			CreatedAt: t.CreatedAt,
			LastUsed:  t.LastUsed,
		})
	}
	return out
}

// RevokeByHash deletes a user's token by its public id_hash. Returns true if one was deleted.
func (s *Store) RevokeByHash(userHash, idHash string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, t := range s.tokens {
		if t.UserHash == userHash && hashID(id) == idHash {
			delete(s.tokens, id)
			return true, s.persistLocked()
		}
	}
	return false, nil
}

// RenameByHash changes a user's token label by its public id_hash. Scoped strictly to userHash
// (won't touch another user's token). Returns (found, err). label is assumed already sanitized/trimmed.
func (s *Store) RenameByHash(userHash, idHash, label string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, t := range s.tokens {
		if t.UserHash == userHash && hashID(id) == idHash {
			t.Label = label
			return true, s.persistLocked()
		}
	}
	return false, nil
}

// DeleteAllForUser revokes ALL of a user's tokens (on user deletion / key rotation).
func (s *Store) DeleteAllForUser(userHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for id, t := range s.tokens {
		if t.UserHash == userHash {
			delete(s.tokens, id)
			changed = true
		}
	}
	if changed {
		return s.persistLocked()
	}
	return nil
}

// EvictExpired removes expired tokens — for the periodic eviction goroutine.
func (s *Store) EvictExpired() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	n := 0
	for id, t := range s.tokens {
		if t.IsExpired(now) {
			delete(s.tokens, id)
			n++
		}
	}
	if n > 0 {
		_ = s.persistLocked()
	}
	return n
}

// FlushIfDirty periodically persists accumulated LastUsed changes.
func (s *Store) FlushIfDirty() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dirty {
		_ = s.persistLocked()
	}
}
