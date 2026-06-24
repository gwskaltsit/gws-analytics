// Package session is a server-side session store with encrypted persistence.
//
// HttpOnly session cookie instead of localStorage(api_key). JS cannot read the token
// (XSS-safe). The server looks up session_id → user_hash. Sliding TTL: 24 hours from the last
// request. Encrypted persistence via the master KEK — sessions survive a restart.
package session

import (
	"crypto/rand"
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
	SessionIDBytes = 32                  // 256 bits — infeasible to brute-force
	IdleTTL        = 24 * time.Hour      // 24h of silence → expired
	AbsoluteTTL    = 90 * 24 * time.Hour // hard cap even if active (guards against an eternal session)
	aadContext     = "sessions:v1"
)

// Session is one active session for one user on one device.
//
// EncryptedDEK — the user's raw DEK (32 bytes), encrypted with the master KEK and AAD `session_dek:{id}:v1`.
// We store the DEK, NOT the apiKey: after login the apiKey isn't needed for day-to-day data work
// (only for key rotation, where the user must enter the current key explicitly).
//
// Threat model: a leak (sessions.enc + master.secrets) grants access to the DEKs of active sessions →
// read/write of those users' data. BUT the apiKeys stay with the users — they don't leak, and you
// cannot rotate keys / perform admin actions without them. This is weaker than a full compromise.
type Session struct {
	ID           string    `json:"id"`        // 64 hex chars — stored in the HttpOnly cookie
	UserHash     string    `json:"user_hash"` // user's api_key_hash for lookup in UserManager
	EncryptedDEK []byte    `json:"enc_dek"`   // AES-GCM(masterKEK, DEK_32B) + AAD
	CreatedAt    time.Time `json:"created_at"`
	LastSeen     time.Time `json:"last_seen"`
	UserAgent    string    `json:"user_agent,omitempty"`
	IP           string    `json:"ip,omitempty"`
}

// dekAAD — AAD context for a specific session's EncryptedDEK.
func dekAAD(sessionID string) []byte {
	return []byte("session_dek:" + sessionID + ":v1")
}

// IsExpired — sliding TTL (24h from LastSeen) + absolute TTL (90 days from CreatedAt).
func (s *Session) IsExpired(now time.Time) bool {
	if now.Sub(s.LastSeen) > IdleTTL {
		return true
	}
	if now.Sub(s.CreatedAt) > AbsoluteTTL {
		return true
	}
	return false
}

// Store is a thread-safe in-memory store with encrypted persistence.
type Store struct {
	mu       sync.RWMutex
	sessions map[string]*Session
	cm       *crypto.CryptoManager
	filePath string
	dirty    bool // marks that a persist is needed
}

type persistedSessions struct {
	Sessions []Session `json:"sessions"`
}

// New loads sessions from disk (if the file exists). Encryption via the provided master cm.
func New(cm *crypto.CryptoManager, filePath string) (*Store, error) {
	s := &Store{
		sessions: make(map[string]*Session),
		cm:       cm,
		filePath: filePath,
	}
	if err := s.load(); err != nil {
		return nil, fmt.Errorf("load sessions: %w", err)
	}
	return s, nil
}

func (s *Store) load() error {
	if _, err := os.Stat(s.filePath); os.IsNotExist(err) {
		return nil
	}
	var pd persistedSessions
	if err := crypto.LoadEncryptedJSON(s.cm, s.filePath, aadContext, &pd); err != nil {
		return err
	}
	now := time.Now()
	for i := range pd.Sessions {
		sess := pd.Sessions[i]
		if sess.IsExpired(now) {
			continue // drop expired ones at startup
		}
		s.sessions[sess.ID] = &sess
	}
	return nil
}

// persist writes state to disk. Call under Lock.
func (s *Store) persistLocked() error {
	pd := persistedSessions{Sessions: make([]Session, 0, len(s.sessions))}
	for _, sess := range s.sessions {
		pd.Sessions = append(pd.Sessions, *sess)
	}
	if err := crypto.SaveEncryptedJSON(s.cm, s.filePath, aadContext, pd); err != nil {
		return fmt.Errorf("save sessions: %w", err)
	}
	s.dirty = false
	return nil
}

// Create — a new session for a user. dek (32B) is encrypted with the master KEK and placed in the session.
// Returns the session_id (to put in the cookie). The caller is responsible for wipe(dek) afterward.
func (s *Store) Create(userHash string, dek []byte, ip, ua string) (string, error) {
	if len(dek) == 0 {
		return "", errors.New("dek required")
	}
	buf := make([]byte, SessionIDBytes)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", fmt.Errorf("random: %w", err)
	}
	id := hex.EncodeToString(buf)

	encDEK, err := s.cm.Encrypt(dek, dekAAD(id))
	if err != nil {
		return "", fmt.Errorf("encrypt dek: %w", err)
	}

	now := time.Now()
	sess := &Session{
		ID:           id,
		UserHash:     userHash,
		EncryptedDEK: encDEK,
		CreatedAt:    now,
		LastSeen:     now,
		IP:           ip,
		UserAgent:    ua,
	}

	s.mu.Lock()
	s.sessions[id] = sess
	if err := s.persistLocked(); err != nil {
		delete(s.sessions, id)
		s.mu.Unlock()
		return "", err
	}
	s.mu.Unlock()

	return id, nil
}

// Get — lookup + sliding TTL refresh. Returns nil if missing/expired.
// On success it updates LastSeen in memory (persist is lazy, via background flush).
func (s *Store) Get(sessionID string) *Session {
	if sessionID == "" {
		return nil
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok {
		return nil
	}
	if sess.IsExpired(now) {
		delete(s.sessions, sessionID)
		s.dirty = true
		return nil
	}
	// Sliding TTL: update LastSeen.
	// We don't persist every time (too much I/O) — the flusher goroutine writes it out periodically.
	sess.LastSeen = now
	s.dirty = true
	cp := *sess
	return &cp
}

// Delete — invalidate one session (logout from this device).
func (s *Store) Delete(sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[sessionID]; !ok {
		return nil
	}
	delete(s.sessions, sessionID)
	return s.persistLocked()
}

// DeleteAllForUser — invalidate ALL of a user's sessions (logout everywhere / on removal/rotation).
func (s *Store) DeleteAllForUser(userHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.sessions {
		if sess.UserHash == userHash {
			delete(s.sessions, id)
		}
	}
	return s.persistLocked()
}

// GetDEK decrypts the DEK from a session. Returns 32B. The caller is responsible for wipe.
func (s *Store) GetDEK(sess *Session) ([]byte, error) {
	if sess == nil || len(sess.EncryptedDEK) == 0 {
		return nil, errors.New("session has no dek")
	}
	pt, err := s.cm.Decrypt(sess.EncryptedDEK, dekAAD(sess.ID))
	if err != nil {
		return nil, fmt.Errorf("decrypt dek: %w", err)
	}
	return pt, nil
}

// ListForUser — all of a user's active sessions (for the "Active sessions" UI).
func (s *Store) ListForUser(userHash string) []Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now()
	var out []Session
	for _, sess := range s.sessions {
		if sess.UserHash != userHash {
			continue
		}
		if sess.IsExpired(now) {
			continue
		}
		out = append(out, *sess)
	}
	return out
}

// EvictExpired clears expired sessions — for the periodic eviction goroutine.
func (s *Store) EvictExpired() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	n := 0
	for id, sess := range s.sessions {
		if sess.IsExpired(now) {
			delete(s.sessions, id)
			n++
		}
	}
	if n > 0 {
		_ = s.persistLocked()
	}
	return n
}

// FlushIfDirty — periodic persist for accumulated LastSeen changes.
func (s *Store) FlushIfDirty() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dirty {
		_ = s.persistLocked()
	}
}

// ErrSessionExpired — public error for middleware (if it needs to distinguish).
var ErrSessionExpired = errors.New("session expired")
