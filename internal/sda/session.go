package sda

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// Minimum interval between Steam API requests per account.
	RATE_LIMIT_MIN      = 3 * time.Second
	RATE_LIMIT_COOLDOWN = 30 * time.Second // on 429

	STEAM_API_BASE   = "https://api.steampowered.com"
	STEAM_COMMUNITY  = "https://steamcommunity.com"
	STEAM_LOGIN_BASE = "https://login.steampowered.com"

	// Read limit for Steam API responses (10MB).
	MAX_RESPONSE_SIZE = 10 << 20
)

// sessionState is the per-account session state (runtime).
type sessionState struct {
	mu          sync.Mutex
	lastAPICall time.Time
	rateLimited time.Time // time of the last 429
}

var (
	sessions   = make(map[string]*sessionState)
	sessionsMu sync.Mutex

	httpClient = &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse // don't follow redirects
		},
	}
)

// getSessionState returns (or creates) the session state for an account.
func getSessionState(name string) *sessionState {
	sessionsMu.Lock()
	defer sessionsMu.Unlock()

	if s, ok := sessions[name]; ok {
		return s
	}
	s := &sessionState{}
	sessions[name] = s
	return s
}

// removeSessionState drops the session state for an account (on account removal).
func removeSessionState(name string) {
	sessionsMu.Lock()
	defer sessionsMu.Unlock()
	delete(sessions, name)
}

// EnsureSession checks and, if needed, refreshes the access token.
// If the refresh fails and a password is set, it falls back to a full re-login.
func EnsureSession(acc *Account, mgr ...*AccountManager) error {
	if !acc.HasRefreshToken() {
		// No refresh token — try a full login if a password and mgr are available.
		if acc.GetPassword() != "" && len(mgr) > 0 && mgr[0] != nil {
			slog.Info("SDA: no refresh token, attempting full login", "account", acc.MaFile.AccountName)
			return Login(acc, mgr[0])
		}
		return fmt.Errorf("no refresh token — login required")
	}

	// Access token is still valid (with a 60s margin).
	if acc.IsSessionActive() {
		return nil
	}

	// Rate limiting OUTSIDE the account mutex.
	ss := getSessionState(acc.MaFile.AccountName)
	ss.mu.Lock()
	now := time.Now()
	if elapsed := now.Sub(ss.lastAPICall); elapsed < RATE_LIMIT_MIN {
		wait := RATE_LIMIT_MIN - elapsed
		ss.mu.Unlock()
		time.Sleep(wait)
		ss.mu.Lock()
		now = time.Now() // refresh after the possible sleep
	}
	if !ss.rateLimited.IsZero() && now.Before(ss.rateLimited.Add(RATE_LIMIT_COOLDOWN)) {
		ss.mu.Unlock()
		return fmt.Errorf("rate limited, retry after %v", ss.rateLimited.Add(RATE_LIMIT_COOLDOWN).Sub(now))
	}
	ss.lastAPICall = time.Now()
	ss.mu.Unlock()

	// Refresh the access token via the Steam API.
	acc.mu.Lock()

	// Re-check under the lock (double-checked locking).
	if acc.AccessToken != "" && time.Now().Unix()+60 < acc.TokenExpiry {
		acc.mu.Unlock()
		return nil
	}

	if acc.MaFile.Session == nil || acc.MaFile.Session.RefreshToken == "" {
		acc.mu.Unlock()
		return fmt.Errorf("no refresh token — login required")
	}

	refreshToken := acc.MaFile.Session.RefreshToken
	acc.mu.Unlock()

	accessToken, expiry, err := refreshAccessToken(refreshToken)
	if err != nil {
		// Refresh failed — try a full login if a password is set.
		if acc.GetPassword() != "" && len(mgr) > 0 && mgr[0] != nil {
			slog.Warn("SDA: refresh failed, attempting full login", "account", acc.MaFile.AccountName, "err", err)
			return Login(acc, mgr[0])
		}
		return fmt.Errorf("refresh token failed: %w (login required)", err)
	}

	acc.mu.Lock()
	acc.AccessToken = accessToken
	acc.TokenExpiry = expiry
	acc.SessionID = generateSessionID()
	acc.mu.Unlock()

	slog.Info("SDA: session refreshed", "account", acc.MaFile.AccountName)
	return nil
}

// refreshAccessToken obtains a new access token from a refresh token.
func refreshAccessToken(refreshToken string) (string, int64, error) {
	params := url.Values{
		"refresh_token": {refreshToken},
		"steamid":       {extractSteamIDFromJWT(refreshToken)},
	}

	req, err := http.NewRequest("POST",
		STEAM_API_BASE+"/IAuthenticationService/GenerateAccessTokenForApp/v1?"+params.Encode(),
		nil)
	if err != nil {
		return "", 0, fmt.Errorf("create request: %w", err)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == 429 {
		return "", 0, fmt.Errorf("rate limited (429)")
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MAX_RESPONSE_SIZE))
	if err != nil {
		return "", 0, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode != 200 {
		return "", 0, fmt.Errorf("status %d", resp.StatusCode)
	}

	var result struct {
		Response struct {
			AccessToken string `json:"access_token"`
		} `json:"response"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", 0, fmt.Errorf("parse response: %w", err)
	}

	if result.Response.AccessToken == "" {
		return "", 0, fmt.Errorf("empty access token in response")
	}

	// Parse the expiry from the JWT payload.
	expiry := parseJWTExpiry(result.Response.AccessToken)

	return result.Response.AccessToken, expiry, nil
}

// extractSteamIDFromJWT pulls the steam_id (sub) out of a JWT without verifying the signature.
func extractSteamIDFromJWT(token string) string {
	payload := decodeJWTPayload(token)
	if payload == nil {
		return ""
	}
	if sub, ok := payload["sub"].(string); ok {
		return sub
	}
	return ""
}

// parseJWTExpiry pulls exp out of a JWT payload.
func parseJWTExpiry(token string) int64 {
	payload := decodeJWTPayload(token)
	if payload == nil {
		return time.Now().Add(24 * time.Hour).Unix() // fallback 24h
	}
	if exp, ok := payload["exp"].(float64); ok {
		return int64(exp)
	}
	return time.Now().Add(24 * time.Hour).Unix()
}

// decodeJWTPayload parses a JWT payload without verification (we trust the Steam API).
func decodeJWTPayload(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil
	}

	// JWT uses base64url (no padding).
	payload := parts[1]
	// Add padding if needed.
	switch len(payload) % 4 {
	case 2:
		payload += "=="
	case 3:
		payload += "="
	}

	data, err := base64.URLEncoding.DecodeString(payload)
	if err != nil {
		return nil
	}

	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil
	}

	return result
}

// generateSessionID generates a cryptographically strong sessionid for Steam cookies.
func generateSessionID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		// Extremely unlikely, but a panic is better than a predictable ID.
		panic("crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// GetSteamCookies returns cookies for Steam requests (thread-safe).
func GetSteamCookies(acc *Account) []*http.Cookie {
	acc.mu.Lock()
	var steamIDNum uint64
	if acc.MaFile.Session != nil {
		steamIDNum = acc.MaFile.Session.SteamID
	}
	steamID := fmt.Sprintf("%d", steamIDNum)
	sessionID := acc.SessionID
	accessToken := acc.AccessToken
	acc.mu.Unlock()

	return []*http.Cookie{
		{Name: "sessionid", Value: sessionID},
		{Name: "steamLoginSecure", Value: steamID + "%7C%7C" + accessToken},
		{Name: "mobileClient", Value: "android"},
		{Name: "mobileClientVersion", Value: "777777 3.6.4"},
	}
}

// rateLimitWait applies rate limiting for an account.
func rateLimitWait(accountName string) {
	ss := getSessionState(accountName)
	ss.mu.Lock()

	var wait time.Duration
	if elapsed := time.Since(ss.lastAPICall); elapsed < RATE_LIMIT_MIN {
		wait = RATE_LIMIT_MIN - elapsed
	}
	ss.mu.Unlock()

	if wait > 0 {
		time.Sleep(wait)
	}

	ss.mu.Lock()
	ss.lastAPICall = time.Now()
	ss.mu.Unlock()
}

// markRateLimited records a 429 for an account.
func markRateLimited(accountName string) {
	ss := getSessionState(accountName)
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.rateLimited = time.Now()
}
