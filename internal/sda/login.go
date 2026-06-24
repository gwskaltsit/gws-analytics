package sda

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Login runs the full Steam authentication cycle:
// RSA key → encrypt password → BeginAuthSession → 2FA code → Poll → refresh_token.
func Login(acc *Account, mgr *AccountManager) error {
	acc.mu.Lock()
	defer acc.mu.Unlock()

	if acc.Password == "" {
		return fmt.Errorf("password not set")
	}
	if acc.MaFile.SharedSecret == "" {
		return fmt.Errorf("shared_secret not set")
	}

	accountName := acc.MaFile.AccountName

	// 1. Fetch the RSA key.
	slog.Info("SDA: fetching RSA key", "account", accountName)
	rsaKey, err := getRSAPublicKey(accountName)
	if err != nil {
		return fmt.Errorf("get RSA key: %w", err)
	}

	// 2. Encrypt the password.
	encryptedPassword, err := encryptPassword(acc.Password, rsaKey)
	if err != nil {
		return fmt.Errorf("encrypt password: %w", err)
	}

	// 3. BeginAuthSessionViaCredentials.
	slog.Info("SDA: starting authentication", "account", accountName)
	authSession, err := beginAuthSession(accountName, encryptedPassword, rsaKey.Timestamp)
	if err != nil {
		return fmt.Errorf("begin auth session: %w", err)
	}
	slog.Info("SDA: session created", "account", accountName, "steam_id", authSession.SteamID)

	// 4. Generate and submit the 2FA code.
	code, _, err := GenerateAuthCode(acc.MaFile.SharedSecret)
	if err != nil {
		return fmt.Errorf("generate 2FA code: %w", err)
	}

	slog.Info("SDA: submitting 2FA code", "account", accountName)
	if err := submitSteamGuardCode(authSession.ClientID, authSession.SteamID, code); err != nil {
		return fmt.Errorf("submit 2FA code: %w", err)
	}
	slog.Info("SDA: 2FA code accepted", "account", accountName)

	// 5. Poll for the tokens.
	slog.Info("SDA: waiting for tokens", "account", accountName)
	tokens, err := pollAuthStatus(authSession.ClientID, authSession.RequestID)
	if err != nil {
		return fmt.Errorf("poll auth status: %w", err)
	}
	slog.Info("SDA: tokens received", "account", accountName)

	// 6. Store the tokens.
	if acc.MaFile.Session == nil {
		acc.MaFile.Session = &MaFileSession{}
	}
	acc.MaFile.Session.RefreshToken = tokens.RefreshToken
	acc.MaFile.Session.AccessToken = tokens.AccessToken
	acc.MaFile.Session.SteamID = authSession.SteamID

	acc.AccessToken = tokens.AccessToken
	acc.TokenExpiry = parseJWTExpiry(tokens.AccessToken)
	acc.SessionID = generateSessionID()

	// Persist
	mgr.mu.Lock()
	err = mgr.persist()
	mgr.mu.Unlock()
	if err != nil {
		return fmt.Errorf("persist session: %w", err)
	}

	slog.Info("SDA: login successful", "account", accountName)
	return nil
}

// --- RSA ---

type rsaPublicKey struct {
	Modulus   string
	Exponent  string
	Timestamp string
}

func getRSAPublicKey(accountName string) (*rsaPublicKey, error) {
	params := url.Values{
		"account_name": {accountName},
	}

	req, err := http.NewRequest("GET",
		STEAM_API_BASE+"/IAuthenticationService/GetPasswordRSAPublicKey/v1?"+params.Encode(),
		nil)
	if err != nil {
		return nil, err
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}

	var result struct {
		Response struct {
			PublickeyMod string `json:"publickey_mod"`
			PublickeyExp string `json:"publickey_exp"`
			Timestamp    string `json:"timestamp"`
		} `json:"response"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	if result.Response.PublickeyMod == "" {
		return nil, fmt.Errorf("empty RSA key — account %q not found?", accountName)
	}

	return &rsaPublicKey{
		Modulus:   result.Response.PublickeyMod,
		Exponent:  result.Response.PublickeyExp,
		Timestamp: result.Response.Timestamp,
	}, nil
}

func encryptPassword(password string, key *rsaPublicKey) (string, error) {
	modulus := new(big.Int)
	if _, ok := modulus.SetString(key.Modulus, 16); !ok {
		return "", fmt.Errorf("invalid RSA modulus hex")
	}

	exponent := new(big.Int)
	if _, ok := exponent.SetString(key.Exponent, 16); !ok {
		return "", fmt.Errorf("invalid RSA exponent hex")
	}

	pubKey := &rsa.PublicKey{
		N: modulus,
		E: int(exponent.Int64()),
	}

	encrypted, err := rsa.EncryptPKCS1v15(rand.Reader, pubKey, []byte(password))
	if err != nil {
		return "", fmt.Errorf("RSA encrypt: %w", err)
	}

	return base64.StdEncoding.EncodeToString(encrypted), nil
}

// --- Auth Session ---

type authSessionResult struct {
	ClientID  string
	RequestID string
	SteamID   uint64
}

func beginAuthSession(accountName, encryptedPassword, rsaTimestamp string) (*authSessionResult, error) {
	params := url.Values{
		"account_name":         {accountName},
		"encrypted_password":   {encryptedPassword},
		"encryption_timestamp": {rsaTimestamp},
		"persistence":          {"1"},
		"platform_type":        {"3"}, // MobileApp — required for GenerateAccessTokenForApp refresh
		"device_friendly_name": {"GWS SDA"},
	}

	req, err := http.NewRequest("POST",
		STEAM_API_BASE+"/IAuthenticationService/BeginAuthSessionViaCredentials/v1?"+params.Encode(),
		nil)
	if err != nil {
		return nil, err
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}

	var result struct {
		Response struct {
			ClientID  string `json:"client_id"`
			RequestID string `json:"request_id"`
			SteamID   uint64 `json:"steamid,string"`
		} `json:"response"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	if result.Response.ClientID == "" {
		return nil, fmt.Errorf("empty client_id — invalid credentials?")
	}

	return &authSessionResult{
		ClientID:  result.Response.ClientID,
		RequestID: result.Response.RequestID,
		SteamID:   result.Response.SteamID,
	}, nil
}

// --- 2FA Submit ---

func submitSteamGuardCode(clientID string, steamID uint64, code string) error {
	form := url.Values{
		"client_id": {clientID},
		"steamid":   {fmt.Sprintf("%d", steamID)},
		"code":      {code},
		"code_type": {"3"}, // EAuthSessionGuardType_DeviceCode (TOTP)
	}

	req, err := http.NewRequest("POST",
		STEAM_API_BASE+"/IAuthenticationService/UpdateAuthSessionWithSteamGuardCode/v1",
		strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	// Read but never log the body (may contain sensitive auth data).
	io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode != 200 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}

	return nil
}

// --- Poll ---

type authTokens struct {
	RefreshToken string
	AccessToken  string
}

func pollAuthStatus(clientID, requestID string) (*authTokens, error) {
	// Poll for up to 30 seconds at a 2-second interval.
	for i := 0; i < 15; i++ {
		if i > 0 {
			time.Sleep(2 * time.Second)
		}

		form := url.Values{
			"client_id":  {clientID},
			"request_id": {requestID},
		}
		req, err := http.NewRequest("POST",
			STEAM_API_BASE+"/IAuthenticationService/PollAuthSessionStatus/v1",
			strings.NewReader(form.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, err
		}

		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()

		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("status %d", resp.StatusCode)
		}

		var result struct {
			Response struct {
				RefreshToken string `json:"refresh_token"`
				AccessToken  string `json:"access_token"`
			} `json:"response"`
		}
		if err := json.Unmarshal(body, &result); err != nil {
			return nil, fmt.Errorf("parse response: %w", err)
		}

		if result.Response.RefreshToken != "" {
			return &authTokens{
				RefreshToken: result.Response.RefreshToken,
				AccessToken:  result.Response.AccessToken,
			}, nil
		}
	}

	return nil, fmt.Errorf("auth poll timeout (30s)")
}
