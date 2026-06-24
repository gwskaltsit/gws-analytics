package sda

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const MOBILECONF_BASE = "https://steamcommunity.com/mobileconf"

// GetConfirmations fetches the list of pending confirmations for an account.
func GetConfirmations(acc *Account, mgr *AccountManager) ([]Confirmation, error) {
	if err := EnsureSession(acc, mgr); err != nil {
		return nil, fmt.Errorf("ensure session: %w", err)
	}

	rateLimitWait(acc.MaFile.AccountName)

	t := time.Now().Unix()
	steamID := fmt.Sprintf("%d", acc.SteamID())
	deviceID := GetDeviceID(steamID)

	confKey, err := GetConfirmationKey(acc.MaFile.IdentitySecret, t, "list")
	if err != nil {
		return nil, fmt.Errorf("confirmation key: %w", err)
	}

	params := url.Values{
		"p":   {deviceID},
		"a":   {steamID},
		"k":   {confKey},
		"t":   {fmt.Sprintf("%d", t)},
		"m":   {"react"},
		"tag": {"list"},
	}

	reqURL := MOBILECONF_BASE + "/getlist?" + params.Encode()
	req, err := http.NewRequest("GET", reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	for _, c := range GetSteamCookies(acc) {
		req.AddCookie(c)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; U; Android 13; Valve Steam App Version/3.6.4)")
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == 429 {
		markRateLimited(acc.MaFile.AccountName)
		return nil, fmt.Errorf("rate limited (429)")
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MAX_RESPONSE_SIZE))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}

	var result struct {
		Success bool           `json:"success"`
		Conf    []Confirmation `json:"conf"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	if !result.Success {
		return nil, fmt.Errorf("steam returned success=false")
	}

	if result.Conf == nil {
		return []Confirmation{}, nil
	}

	return result.Conf, nil
}

// RespondToConfirmation accepts or rejects a single confirmation.
func RespondToConfirmation(acc *Account, mgr *AccountManager, confID, nonce string, accept bool) error {
	if err := EnsureSession(acc, mgr); err != nil {
		return fmt.Errorf("ensure session: %w", err)
	}

	rateLimitWait(acc.MaFile.AccountName)

	t := time.Now().Unix()
	steamID := fmt.Sprintf("%d", acc.SteamID())
	deviceID := GetDeviceID(steamID)

	tag := "reject"
	op := "cancel"
	if accept {
		tag = "accept"
		op = "allow"
	}

	confKey, err := GetConfirmationKey(acc.MaFile.IdentitySecret, t, tag)
	if err != nil {
		return fmt.Errorf("confirmation key: %w", err)
	}

	params := url.Values{
		"op":  {op},
		"p":   {deviceID},
		"a":   {steamID},
		"k":   {confKey},
		"t":   {fmt.Sprintf("%d", t)},
		"m":   {"react"},
		"tag": {tag},
		"cid": {confID},
		"ck":  {nonce},
	}

	reqURL := MOBILECONF_BASE + "/ajaxop?" + params.Encode()
	req, err := http.NewRequest("GET", reqURL, nil)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}

	for _, c := range GetSteamCookies(acc) {
		req.AddCookie(c)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; U; Android 13; Valve Steam App Version/3.6.4)")
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == 429 {
		markRateLimited(acc.MaFile.AccountName)
		return fmt.Errorf("rate limited (429)")
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MAX_RESPONSE_SIZE))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}

	var result struct {
		Success bool `json:"success"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("parse response: %w", err)
	}

	if !result.Success {
		return fmt.Errorf("steam returned success=false")
	}

	return nil
}

// RespondToAllConfirmations accepts or rejects all of an account's confirmations.
func RespondToAllConfirmations(acc *Account, mgr *AccountManager, confirmations []Confirmation, accept bool) error {
	if err := EnsureSession(acc, mgr); err != nil {
		return fmt.Errorf("ensure session: %w", err)
	}

	if len(confirmations) == 0 {
		return nil
	}

	rateLimitWait(acc.MaFile.AccountName)

	t := time.Now().Unix()
	steamID := fmt.Sprintf("%d", acc.SteamID())
	deviceID := GetDeviceID(steamID)

	tag := "reject"
	op := "cancel"
	if accept {
		tag = "accept"
		op = "allow"
	}

	confKey, err := GetConfirmationKey(acc.MaFile.IdentitySecret, t, tag)
	if err != nil {
		return fmt.Errorf("confirmation key: %w", err)
	}

	form := url.Values{
		"op":  {op},
		"p":   {deviceID},
		"a":   {steamID},
		"k":   {confKey},
		"t":   {fmt.Sprintf("%d", t)},
		"m":   {"react"},
		"tag": {tag},
	}

	for _, conf := range confirmations {
		form.Add("cid[]", conf.ID)
		form.Add("ck[]", conf.Nonce)
	}

	req, err := http.NewRequest("POST", MOBILECONF_BASE+"/multiajaxop",
		strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}

	for _, c := range GetSteamCookies(acc) {
		req.AddCookie(c)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; U; Android 13; Valve Steam App Version/3.6.4)")
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == 429 {
		markRateLimited(acc.MaFile.AccountName)
		return fmt.Errorf("rate limited (429)")
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MAX_RESPONSE_SIZE))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}

	var result struct {
		Success bool `json:"success"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("parse response: %w", err)
	}

	if !result.Success {
		return fmt.Errorf("steam returned success=false")
	}

	return nil
}
