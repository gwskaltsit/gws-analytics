package crypto

import (
	"encoding/json"
	"fmt"
	"os"
)

// LoadEncryptedJSON loads encrypted JSON. aadContext binds the blob to the file
// (swap protection). Pass a unique context per file: e.g.
// "users:v1" or "store/{sid}/accounts:v1".
func LoadEncryptedJSON(cm *CryptoManager, path, aadContext string, target any) error {
	// Pre-flight size check — don't read a huge file into memory.
	st, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat: %w", err)
	}
	if st.Size() > MaxBlobSize {
		return fmt.Errorf("file too large: %d > %d", st.Size(), MaxBlobSize)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	plaintext, err := cm.Decrypt(data, []byte(aadContext))
	if err != nil {
		return fmt.Errorf("decrypt %s: %w", path, err)
	}
	if err := json.Unmarshal(plaintext, target); err != nil {
		return fmt.Errorf("unmarshal: %w", err)
	}
	return nil
}

// SaveEncryptedJSON serializes and encrypts with an AAD context. Atomic write + fsync.
func SaveEncryptedJSON(cm *CryptoManager, path, aadContext string, data any) error {
	plaintext, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	blob, err := cm.Encrypt(plaintext, []byte(aadContext))
	if err != nil {
		return fmt.Errorf("encrypt: %w", err)
	}
	return AtomicWriteFile(path, blob, 0600)
}
