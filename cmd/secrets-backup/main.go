// secrets-backup — a portable, passphrase-encrypted backup of master.secrets.
//
// It addresses the "single copy of master.secrets = total data loss" risk by
// making a password-encrypted copy of the key that's safe to put on a USB stick
// or in the cloud. The copy is useless without the passphrase, so a leaked file
// does not expose the key.
//
// Same crypto scheme as the rest of the project: Argon2id(passphrase, salt) → AES-256-GCM.
// Dependencies: only golang.org/x/crypto/argon2 (same as the rest of the project).
//
// Usage:
//
//	go run ./cmd/secrets-backup seal   [--in master.secrets] [--out master.secrets.backup] [--force]
//	go run ./cmd/secrets-backup unseal --in master.secrets.backup [--out master.secrets.restored] [--force]
//	go run ./cmd/secrets-backup verify --in master.secrets.backup [--against master.secrets]
//
// Passphrase: from GWS_BACKUP_PASSPHRASE (if set) or an interactive hidden prompt.
// The fingerprint (sha256[:16] of the key contents) is printed on every operation —
// compare it to confirm the backup matches the live master.secrets.
package main

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	magic      = "GWSBKP01" // 8 bytes, also used as the AAD
	saltSize   = 16
	nonceSize  = 12
	keySize    = 32
	argonTime  = 3
	argonMem   = 64 * 1024 // 64 MiB
	argonProcs = 4
	minPass    = 10
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := parseFlags(os.Args[2:])

	var err error
	switch cmd {
	case "seal":
		err = seal(orDefault(args["in"], "master.secrets"), orDefault(args["out"], "master.secrets.backup"), args["_force"] == "1")
	case "unseal":
		if args["in"] == "" {
			err = errors.New("unseal requires --in <backup-file>")
			break
		}
		err = unseal(args["in"], orDefault(args["out"], "master.secrets.restored"), args["_force"] == "1")
	case "verify":
		if args["in"] == "" {
			err = errors.New("verify requires --in <backup-file>")
			break
		}
		err = verify(args["in"], args["against"])
	case "-h", "--help", "help":
		usage()
		return
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `secrets-backup — passphrase-encrypted backup of master.secrets

  seal    [--in master.secrets] [--out master.secrets.backup] [--force]
  unseal  --in <backup> [--out master.secrets.restored] [--force]
  verify  --in <backup> [--against master.secrets]

Passphrase: env GWS_BACKUP_PASSPHRASE or a hidden prompt.
`)
}

func seal(inPath, outPath string, force bool) error {
	data, err := os.ReadFile(inPath)
	if err != nil {
		return fmt.Errorf("reading %s: %w", inPath, err)
	}
	if !force {
		if _, err := os.Stat(outPath); err == nil {
			return fmt.Errorf("%s already exists (use --force to overwrite)", outPath)
		}
	}

	pass, err := getPassphrase(true)
	if err != nil {
		return err
	}

	salt := randBytes(saltSize)
	key := argon2.IDKey([]byte(pass), salt, argonTime, argonMem, argonProcs, keySize)
	defer wipe(key)

	gcm, err := newGCM(key)
	if err != nil {
		return err
	}
	nonce := randBytes(nonceSize)
	ct := gcm.Seal(nil, nonce, data, []byte(magic))

	var buf bytes.Buffer
	buf.WriteString(magic)
	buf.Write(salt)
	buf.Write(nonce)
	buf.Write(ct)

	if err := writeFile(outPath, buf.Bytes(), 0o600); err != nil {
		return err
	}
	fmt.Printf("✓ Backup written: %s\n", outPath)
	fmt.Printf("  fingerprint: %s\n", fingerprint(data))
	fmt.Printf("  Keep the passphrase separately (paper / password manager). Without it the backup is useless.\n")
	return nil
}

func unseal(inPath, outPath string, force bool) error {
	data, salt, nonce, ct, err := readBackup(inPath)
	if err != nil {
		return err
	}
	_ = data
	if !force {
		if _, err := os.Stat(outPath); err == nil {
			return fmt.Errorf("%s already exists (use --force to overwrite)", outPath)
		}
	}

	pass, err := getPassphrase(false)
	if err != nil {
		return err
	}
	pt, err := openBackup(pass, salt, nonce, ct)
	if err != nil {
		return err
	}

	if err := writeFile(outPath, pt, 0o600); err != nil {
		return err
	}
	fmt.Printf("✓ Restored: %s\n", outPath)
	fmt.Printf("  fingerprint: %s\n", fingerprint(pt))
	return nil
}

func verify(inPath, againstPath string) error {
	_, salt, nonce, ct, err := readBackup(inPath)
	if err != nil {
		return err
	}
	pass, err := getPassphrase(false)
	if err != nil {
		return err
	}
	pt, err := openBackup(pass, salt, nonce, ct)
	if err != nil {
		return err
	}
	fp := fingerprint(pt)
	fmt.Printf("✓ Passphrase is correct, backup decrypts.\n")
	fmt.Printf("  fingerprint: %s\n", fp)
	if againstPath != "" {
		ref, err := os.ReadFile(againstPath)
		if err != nil {
			return fmt.Errorf("reading %s: %w", againstPath, err)
		}
		if fingerprint(ref) == fp {
			fmt.Printf("  ✓ matches %s\n", againstPath)
		} else {
			return fmt.Errorf("fingerprint does NOT match %s — backup is from a different key", againstPath)
		}
	}
	return nil
}

// --- helpers ---

func openBackup(pass string, salt, nonce, ct []byte) ([]byte, error) {
	key := argon2.IDKey([]byte(pass), salt, argonTime, argonMem, argonProcs, keySize)
	defer wipe(key)
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	pt, err := gcm.Open(nil, nonce, ct, []byte(magic))
	if err != nil {
		return nil, errors.New("decryption failed — wrong passphrase or corrupted file")
	}
	return pt, nil
}

func readBackup(inPath string) (blob, salt, nonce, ct []byte, err error) {
	blob, err = os.ReadFile(inPath)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("reading %s: %w", inPath, err)
	}
	min := len(magic) + saltSize + nonceSize + 16 // +tag
	if len(blob) < min {
		return nil, nil, nil, nil, errors.New("file too small / doesn't look like a backup")
	}
	if string(blob[:len(magic)]) != magic {
		return nil, nil, nil, nil, errors.New("bad magic — this is not a secrets-backup file")
	}
	off := len(magic)
	salt = blob[off : off+saltSize]
	off += saltSize
	nonce = blob[off : off+nonceSize]
	off += nonceSize
	ct = blob[off:]
	return blob, salt, nonce, ct, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func fingerprint(secretsContent []byte) string {
	h := sha256.Sum256(bytes.TrimSpace(secretsContent))
	return hex.EncodeToString(h[:8])
}

func getPassphrase(confirm bool) (string, error) {
	if v := os.Getenv("GWS_BACKUP_PASSPHRASE"); v != "" {
		if len(v) < minPass {
			return "", fmt.Errorf("passphrase too short (min %d characters)", minPass)
		}
		return v, nil
	}
	p1, err := promptHidden("Passphrase: ")
	if err != nil {
		return "", err
	}
	if len(p1) < minPass {
		return "", fmt.Errorf("passphrase too short (min %d characters)", minPass)
	}
	if confirm {
		p2, err := promptHidden("Repeat passphrase: ")
		if err != nil {
			return "", err
		}
		if subtle.ConstantTimeCompare([]byte(p1), []byte(p2)) != 1 {
			return "", errors.New("passphrases do not match")
		}
	}
	return p1, nil
}

// promptHidden reads a line without echo (via stty -echo). No extra dependencies.
func promptHidden(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	restore := disableEcho()
	defer restore()
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	fmt.Fprintln(os.Stderr)
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func disableEcho() func() {
	c := exec.Command("stty", "-echo")
	c.Stdin = os.Stdin
	if c.Run() != nil {
		// no tty/stty — couldn't disable echo, input will be visible; not fatal
		return func() {}
	}
	return func() {
		r := exec.Command("stty", "echo")
		r.Stdin = os.Stdin
		_ = r.Run()
	}
}

func writeFile(path string, data []byte, perm os.FileMode) error {
	if err := os.WriteFile(path, data, perm); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		panic("rand: " + err.Error())
	}
	return b
}

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// parseFlags is a minimal parser for --key value and --force.
func parseFlags(argv []string) map[string]string {
	m := map[string]string{}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if !strings.HasPrefix(a, "--") {
			continue
		}
		key := strings.TrimPrefix(a, "--")
		if key == "force" {
			m["_force"] = "1"
			continue
		}
		if i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "--") {
			m[key] = argv[i+1]
			i++
		} else {
			m[key] = "1"
		}
	}
	return m
}
