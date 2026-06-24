package dmarket

import (
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// AuthHeaders holds the authentication headers for the DMarket API.
type AuthHeaders struct {
	APIKey      string
	SignDate    string
	RequestSign string
}

// GenerateAuthHeaders builds the DMarket API auth headers (ED25519 signature).
func GenerateAuthHeaders(method, path, body, publicKey, privateKey string) (*AuthHeaders, error) {
	timestamp := time.Now().Unix()

	// Build the string to sign: method + path + body + timestamp
	timestampStr := strconv.FormatInt(timestamp, 10)
	signString := method + path + body + timestampStr

	// Decode the private key from hex
	privateKeyBytes, err := hex.DecodeString(privateKey)
	if err != nil {
		return nil, fmt.Errorf("invalid private key hex: %w", err)
	}

	if len(privateKeyBytes) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("invalid private key length: expected %d, got %d",
			ed25519.PrivateKeySize, len(privateKeyBytes))
	}

	// Sign
	signature := ed25519.Sign(ed25519.PrivateKey(privateKeyBytes), []byte(signString))
	signatureHex := hex.EncodeToString(signature)

	return &AuthHeaders{
		APIKey:      strings.ToLower(publicKey),
		SignDate:    timestampStr,
		RequestSign: "dmar ed25519 " + signatureHex,
	}, nil
}
