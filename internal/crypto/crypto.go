// Package crypto is the security foundation for GWS Prod.
//
// Architecture (envelope encryption):
//
//	Master secrets (env, not on disk next to the data):
//	  KEK_master  — 32B, encrypts users.enc (admin/user list)
//	  Salt_install — 32B, per-installation salt for the Argon2id KDF
//
//	Per-user data:
//	  apiKey + Salt_install  --(Argon2id m=64MiB, t=3, p=4)--> KEK_user (32B)
//	  random()                                                ----------> DEK_user (32B)
//	  AES-256-GCM(KEK_user, DEK_user) --persist--> data/trading/{sid}/dek.enc
//	  AES-256-GCM(DEK_user, user_data) --persist--> data/trading/{sid}/{accounts,purchases,sales}.enc
//
// Defenses:
//   - KEK kept off disk, away from the data
//   - Argon2id memory-hard KDF, per-install salt
//   - AAD binds each blob to its context (file name + version) → swap protection
//   - magic bytes in the format, no plaintext fallback
//   - Wipe() zeroes keys in memory
//   - format-version field for future migrations
//
// File format (blob):
//
//	[magic 4B = "GWS1"]
//	[version 1B = 0x01]
//	[reserved 3B = 0x00]
//	[nonce 12B]
//	[aad_len 2B BE]
//	[aad aad_len bytes]
//	[ciphertext+tag ...]
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	KEY_SIZE   = 32 // AES-256
	SALT_SIZE  = 32
	NONCE_SIZE = 12 // GCM standard

	formatMagic   = "GWS1"
	formatVersion = byte(0x01)
	headerSize    = 4 + 1 + 3 + NONCE_SIZE + 2 // magic+ver+reserved+nonce+aad_len = 22

	// Argon2id parameters (NIST SP 800-63B recommendations for interactive auth).
	// 64MiB of memory makes GPU brute-force uneconomical.
	argonMemory  = 64 * 1024 // 64 MiB
	argonTime    = 3
	argonThreads = 4
	argonKeyLen  = KEY_SIZE

	// MaxBlobSize caps the decrypt input size. 50 MiB is enough for any
	// realistic blob (purchase history even for a whale user); an attacker
	// cannot trigger OOM by slipping in a huge file.
	MaxBlobSize = 50 * 1024 * 1024
)

// === AAD context builders ===
//
// AAD binds an encrypted blob to its context (subsystem + sid). Swapping files
// between users or subsystems causes a GCM auth failure on decrypt.
// Never change the string format — it would break existing encrypted files.
// The trailing version ("v1") is for future migrations.

const aadVersion = "v1"

// AADUsers — global users.enc (admin/user list, not per-user).
const AADUsers = "users:" + aadVersion

// AADAccounts — accounts.enc per user.
func AADAccounts(sid string) string { return "accounts:" + sid + ":" + aadVersion }

// AADPurchases — purchases.enc per user.
func AADPurchases(sid string) string { return "purchases:" + sid + ":" + aadVersion }

// AADSales — sales.enc per user.
func AADSales(sid string) string { return "sales:" + sid + ":" + aadVersion }

// AADFees — fees.enc per user.
func AADFees(sid string) string { return "fees:" + sid + ":" + aadVersion }

// AADSDAAccounts — sda/stores/{sid}/accounts.enc.
func AADSDAAccounts(sid string) string { return "sda_accounts:" + sid + ":" + aadVersion }

// AADDEK — dek.enc (envelope-wrapped DEK).
func AADDEK(sid string) string { return "dek:" + sid + ":" + aadVersion }

// ===== Master secrets =====

// MasterSecrets — root installation secrets, loaded from env.
//   - KEK encrypts users.enc and users' DEKs
//   - Salt — per-install salt for Argon2id (same across the whole installation)
type MasterSecrets struct {
	KEK  []byte // 32B
	Salt []byte // 32B
}

// Wipe zeroes the secrets in memory. Call after all CryptoManagers are built.
func (m *MasterSecrets) Wipe() {
	if m == nil {
		return
	}
	wipe(m.KEK)
	wipe(m.Salt)
}

// LoadMasterSecrets loads secrets by priority:
//  1. GWS_MASTER_SECRETS       — hex(128 chars), for prod env (systemd / docker)
//  2. GWS_MASTER_SECRETS_FILE  — path to a file containing the hex
//  3. ./master.secrets         — local-dev fallback: read if present, otherwise create.
//     The file lives NEXT TO the binary, not in data/ → protects against copying a data snapshot.
//     In prod, prefer the env (see README).
func LoadMasterSecrets() (*MasterSecrets, error) {
	if v := os.Getenv("GWS_MASTER_SECRETS"); v != "" {
		return parseMasterSecrets(v, "env GWS_MASTER_SECRETS")
	}
	if path := os.Getenv("GWS_MASTER_SECRETS_FILE"); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read master secrets file %s: %w", path, err)
		}
		return parseMasterSecrets(strings.TrimSpace(string(raw)), path)
	}
	// Local-dev fallback
	const localPath = "master.secrets"
	raw, err := os.ReadFile(localPath)
	if err == nil {
		return parseMasterSecrets(strings.TrimSpace(string(raw)), localPath)
	}
	if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read %s: %w", localPath, err)
	}

	// No file. Silently auto-generating a NEW key here is a trap: on a real
	// installation where master.secrets was lost or failed to mount, a new key would make
	// ALL previously encrypted data unreadable FOREVER (without a single error).
	// So we fail closed: auto-generation is allowed only with an explicit opt-in GWS_DEV_MODE=1
	// (first local run of a new dev instance). In prod, a missing key = hard stop.
	if os.Getenv("GWS_DEV_MODE") != "1" {
		return nil, fmt.Errorf("master.secrets not found and GWS_MASTER_SECRETS[_FILE] are not set. " +
			"Refusing to auto-generate a NEW key: if data is already encrypted with a previous key, " +
			"a new one would make it unreadable forever. Set GWS_MASTER_SECRETS / GWS_MASTER_SECRETS_FILE, " +
			"restore master.secrets from backup, or set GWS_DEV_MODE=1 for a fresh dev instance")
	}
	slog.Warn("master.secrets not found — generating a NEW key (GWS_DEV_MODE=1). " +
		"Any previously encrypted data will become UNREADABLE. This is fine only for a fresh dev instance.")

	// O_EXCL — atomic "create-if-not-exists". If two instances start
	// at the same time, only one wins; the other fails and re-reads.
	secrets, err := GenerateMasterSecrets()
	if err != nil {
		return nil, fmt.Errorf("auto-generate secrets: %w", err)
	}
	hexStr := secrets.Hex()
	f, err := os.OpenFile(localPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			// race: another process already created it — read its secrets.
			raw, rerr := os.ReadFile(localPath)
			if rerr != nil {
				return nil, fmt.Errorf("race re-read %s: %w", localPath, rerr)
			}
			return parseMasterSecrets(strings.TrimSpace(string(raw)), localPath)
		}
		return nil, fmt.Errorf("create %s: %w", localPath, err)
	}
	defer f.Close()
	if _, err := f.WriteString(hexStr + "\n"); err != nil {
		return nil, fmt.Errorf("write %s: %w", localPath, err)
	}
	if err := f.Sync(); err != nil {
		return nil, fmt.Errorf("fsync %s: %w", localPath, err)
	}
	return secrets, nil
}

func parseMasterSecrets(hexStr, source string) (*MasterSecrets, error) {
	hexStr = strings.TrimSpace(hexStr)
	want := 2 * (KEY_SIZE + SALT_SIZE) // 128 hex chars
	if len(hexStr) != want {
		return nil, fmt.Errorf("master secrets from %s: expected %d hex chars, got %d", source, want, len(hexStr))
	}
	raw, err := hex.DecodeString(hexStr)
	if err != nil {
		return nil, fmt.Errorf("master secrets from %s: %w", source, err)
	}
	// Log the key source (not the key itself) — the operator sees where master.secrets came from.
	slog.Info("master secrets loaded", "source", source)
	return &MasterSecrets{
		KEK:  raw[:KEY_SIZE],
		Salt: raw[KEY_SIZE:],
	}, nil
}

// GenerateMasterSecrets — for the initial-install CLI command.
func GenerateMasterSecrets() (*MasterSecrets, error) {
	buf := make([]byte, KEY_SIZE+SALT_SIZE)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return nil, fmt.Errorf("read random: %w", err)
	}
	return &MasterSecrets{KEK: buf[:KEY_SIZE], Salt: buf[KEY_SIZE:]}, nil
}

// Hex returns the hex representation (to write into env/file).
func (m *MasterSecrets) Hex() string {
	return hex.EncodeToString(m.KEK) + hex.EncodeToString(m.Salt)
}

// ===== CryptoManager (AEAD wrapper) =====

// CryptoManager is an AEAD wrapper over AES-256-GCM with mandatory AAD.
type CryptoManager struct {
	gcm cipher.AEAD
}

// NewCryptoManagerFromKey builds a CryptoManager from a 32-byte key.
// The key is copied into cipher.AEAD; the caller may Wipe the original afterward.
func NewCryptoManagerFromKey(key []byte) (*CryptoManager, error) {
	if len(key) != KEY_SIZE {
		return nil, fmt.Errorf("invalid key size: got %d, want %d", len(key), KEY_SIZE)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("aes: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("gcm: %w", err)
	}
	return &CryptoManager{gcm: gcm}, nil
}

// Encrypt encrypts plaintext with AAD. The same AAD must be passed to Decrypt — otherwise it fails.
// AAD is typically "users:v1" or "store/{sid}/accounts:v1" (file context). Protects against swap attacks.
// Format: header + nonce + aad + ciphertext.
func (c *CryptoManager) Encrypt(plaintext, aad []byte) ([]byte, error) {
	if len(aad) > 0xFFFF {
		return nil, fmt.Errorf("aad too long: %d > 65535", len(aad))
	}
	nonce := make([]byte, NONCE_SIZE)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("nonce: %w", err)
	}

	ct := c.gcm.Seal(nil, nonce, plaintext, aad)

	out := make([]byte, 0, headerSize+len(aad)+len(ct))
	out = append(out, []byte(formatMagic)...)
	out = append(out, formatVersion, 0, 0, 0)
	out = append(out, nonce...)
	out = binary.BigEndian.AppendUint16(out, uint16(len(aad)))
	out = append(out, aad...)
	out = append(out, ct...)
	return out, nil
}

// Decrypt decrypts a blob. The AAD is checked against the one written in the header — this
// protects against swaps (if someone replaces the file with another encrypted blob using the same key
// but a different AAD, GCM auth fails).
func (c *CryptoManager) Decrypt(blob, expectedAAD []byte) ([]byte, error) {
	if len(blob) > MaxBlobSize {
		return nil, fmt.Errorf("blob too large: %d > %d", len(blob), MaxBlobSize)
	}
	if len(blob) < headerSize {
		return nil, errors.New("blob too short")
	}
	if string(blob[:4]) != formatMagic {
		return nil, errors.New("invalid format magic — file is not a gws-prod encrypted blob")
	}
	if blob[4] != formatVersion {
		return nil, fmt.Errorf("unsupported format version: 0x%02x", blob[4])
	}
	// reserved[5:8] ignored
	nonce := blob[8 : 8+NONCE_SIZE]
	aadLen := int(binary.BigEndian.Uint16(blob[8+NONCE_SIZE : headerSize]))
	if len(blob) < headerSize+aadLen {
		return nil, errors.New("blob truncated (aad)")
	}
	aad := blob[headerSize : headerSize+aadLen]
	ct := blob[headerSize+aadLen:]

	// Verify the AAD matches the expected context — otherwise the file was swapped.
	if !equalConstantTime(aad, expectedAAD) {
		return nil, errors.New("aad mismatch — context was swapped")
	}

	pt, err := c.gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return nil, fmt.Errorf("decrypt: %w", err)
	}
	return pt, nil
}

// ===== KDF =====

// DeriveUserKEK derives KEK_user from apiKey + per-install salt.
// Argon2id memory-hard — protects against GPU brute-force if master.salt leaks.
// ~50-150ms on a modern CPU. Cache it in DEKCache.
func DeriveUserKEK(apiKey string, installSalt []byte) []byte {
	return argon2.IDKey([]byte(apiKey), installSalt, argonTime, argonMemory, argonThreads, argonKeyLen)
}

// HashAPIKey — fast hash for map lookups (not secret storage).
// API keys have 256 bits of entropy from crypto/rand, so sha256 without stretching is enough
// (this is NOT a password — it's a lookup key).
func HashAPIKey(apiKey string) string {
	h := sha256.Sum256([]byte(apiKey))
	return hex.EncodeToString(h[:])
}

// StoreID — deterministic 16-hex directory identifier.
func StoreID(apiKey string) string {
	return HashAPIKey(apiKey)[:16]
}

// StoreIDFromHash — StoreID from an already-computed hash.
func StoreIDFromHash(apiKeyHash string) string {
	if len(apiKeyHash) < 16 {
		return apiKeyHash
	}
	return apiKeyHash[:16]
}

// ===== Helpers =====

// wipe zeroes bytes — for secrets in memory.
func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// Wipe — exported version for use from other packages.
func Wipe(b []byte) {
	wipe(b)
}

// equalConstantTime — constant-time comparison for AAD/hashes.
func equalConstantTime(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := range a {
		v |= a[i] ^ b[i]
	}
	return v == 0
}

// AtomicWriteFile writes data atomically: tmp + fsync + rename + fsync(dir).
// Protects against power-loss / kill -9 — the file is either fully written or absent.
// Protects against TOCTOU on dst — the temp file is created with O_EXCL.
func AtomicWriteFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("mkdir: %w", err)
	}

	// Unique tmp name — multiple goroutines won't clash.
	tmp, err := os.CreateTemp(dir, ".gws-tmp-*")
	if err != nil {
		return fmt.Errorf("create tmp: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write tmp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("fsync tmp: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod tmp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close tmp: %w", err)
	}

	// Rename: on Windows, if dst exists it must be removed first.
	if err := os.Rename(tmpName, path); err != nil {
		// Possibly Windows + existing file
		if _, statErr := os.Stat(path); statErr == nil {
			if rmErr := os.Remove(path); rmErr == nil {
				if err2 := os.Rename(tmpName, path); err2 == nil {
					return syncDir(dir)
				}
			}
		}
		cleanup()
		return fmt.Errorf("rename: %w", err)
	}

	// fsync the directory — guarantees the rename is persisted.
	return syncDir(dir)
}

// syncDir fsyncs the directory (no-op on Windows — no dir-level fsync there).
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return nil // best-effort
	}
	defer d.Close()
	_ = d.Sync() // returns an error on Windows — ignore it
	return nil
}
