package sda

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"time"
)

// Steam-specific charset for 2FA codes.
const STEAM_CHARS = "23456789BCDFGHJKMNPQRTVWXY"

// GenerateAuthCode generates a 5-character Steam 2FA code from the shared_secret.
func GenerateAuthCode(sharedSecret string) (string, int64, error) {
	secret, err := base64.StdEncoding.DecodeString(sharedSecret)
	if err != nil {
		return "", 0, fmt.Errorf("decode shared_secret: %w", err)
	}

	now := time.Now().Unix()
	interval := now / 30
	timeRemaining := 30 - (now % 30)

	// 8 bytes big-endian timestamp
	timeBytes := make([]byte, 8)
	binary.BigEndian.PutUint64(timeBytes, uint64(interval))

	// HMAC-SHA1
	mac := hmac.New(sha1.New, secret)
	mac.Write(timeBytes)
	hash := mac.Sum(nil)

	// Dynamic truncation
	offset := hash[19] & 0x0F
	code := binary.BigEndian.Uint32(hash[offset:offset+4]) & 0x7FFFFFFF

	// Encode into the Steam charset.
	var sb strings.Builder
	for i := 0; i < 5; i++ {
		sb.WriteByte(STEAM_CHARS[code%26])
		code /= 26
	}

	return sb.String(), timeRemaining, nil
}

// GetConfirmationKey generates the key used to confirm Steam operations.
func GetConfirmationKey(identitySecret string, t int64, tag string) (string, error) {
	secret, err := base64.StdEncoding.DecodeString(identitySecret)
	if err != nil {
		return "", fmt.Errorf("decode identity_secret: %w", err)
	}

	// Build the data: 8 bytes time + tag bytes.
	tagBytes := []byte(tag)
	dataLen := 8 + len(tagBytes)
	if dataLen > 8+32 {
		dataLen = 8 + 32 // max 32 bytes tag
	}
	data := make([]byte, dataLen)
	binary.BigEndian.PutUint64(data[:8], uint64(t))
	copy(data[8:], tagBytes)

	mac := hmac.New(sha1.New, secret)
	mac.Write(data)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

// GetDeviceID generates a device_id from a steam_id (SHA1 → android: prefix).
func GetDeviceID(steamID string) string {
	h := sha1.New()
	h.Write([]byte(steamID))
	hex := fmt.Sprintf("%x", h.Sum(nil))

	// Format: android:XXXXXXXX-XXXX-XXXX-XXXX-XXXXXXXXXXXX
	return fmt.Sprintf("android:%s-%s-%s-%s-%s",
		hex[0:8], hex[8:12], hex[12:16], hex[16:20], hex[20:32])
}
