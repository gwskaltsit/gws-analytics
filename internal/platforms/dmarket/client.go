package dmarket

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"gws-prod/internal/platforms"
)

const BASE_URL = "https://api.dmarket.com"

// Client is a read-only DMarket API client for trade history.
type Client struct {
	publicKey  string
	privateKey string
	http       *http.Client
}

// NewClient creates a DMarket client with an optional proxy.
func NewClient(publicKey, privateKey, proxy string) *Client {
	return &Client{
		publicKey:  publicKey,
		privateKey: privateKey,
		http: &http.Client{
			Timeout:   30 * time.Second,
			Transport: platforms.ProxyTransport(proxy),
		},
	}
}

// FetchPurchases loads the purchase history (target_closed).
func (c *Client) FetchPurchases(ctx context.Context, limit, offset int) (*ExchangeHistoryResponse, error) {
	path := fmt.Sprintf("/exchange/v1/history?version=V3&limit=%d&offset=%d&sortBy=createdAt&activities=target_closed&statuses=success,trade_protected", limit, offset)
	return c.fetchHistory(ctx, path)
}

// FetchSales loads the sale history (sell, instant_sell).
func (c *Client) FetchSales(ctx context.Context, limit, offset int) (*ExchangeHistoryResponse, error) {
	path := fmt.Sprintf("/exchange/v1/history?version=V3&limit=%d&offset=%d&sortBy=createdAt&activities=sell,instant_sell&statuses=success,trade_protected", limit, offset)
	return c.fetchHistory(ctx, path)
}

// fetchHistory queries the exchange history endpoint.
func (c *Client) fetchHistory(ctx context.Context, path string) (*ExchangeHistoryResponse, error) {
	auth, err := GenerateAuthHeaders("GET", path, "", c.publicKey, c.privateKey)
	if err != nil {
		return nil, fmt.Errorf("auth: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "GET", BASE_URL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("X-Api-Key", auth.APIKey)
	req.Header.Set("X-Sign-Date", auth.SignDate)
	req.Header.Set("X-Request-Sign", auth.RequestSign)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("execute request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("rate limited (429)")
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}

	var result ExchangeHistoryResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	return &result, nil
}

// userResponse — /account/v1/user; the linked Steam account (id, avatar, username).
type userResponse struct {
	SteamAccount struct {
		SteamID  string `json:"steamId"`
		Icon     string `json:"icon"`     // steam avatar (full)
		Username string `json:"username"`
	} `json:"steamAccount"`
}

// GetSteamID returns the steam_id of the Steam account linked to DMarket.
func (c *Client) GetSteamID(ctx context.Context) (string, error) {
	steamID, _, _, err := c.GetProfile(ctx)
	return steamID, err
}

// GetProfile returns the linked Steam account's steam_id, avatar and username (/account/v1/user).
func (c *Client) GetProfile(ctx context.Context) (steamID, avatar, username string, err error) {
	const path = "/account/v1/user"
	auth, err := GenerateAuthHeaders("GET", path, "", c.publicKey, c.privateKey)
	if err != nil {
		return "", "", "", fmt.Errorf("auth: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "GET", BASE_URL+path, nil)
	if err != nil {
		return "", "", "", fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("X-Api-Key", auth.APIKey)
	req.Header.Set("X-Sign-Date", auth.SignDate)
	req.Header.Set("X-Request-Sign", auth.RequestSign)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", "", "", fmt.Errorf("execute request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", "", fmt.Errorf("read body: %w", err)
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		return "", "", "", fmt.Errorf("rate limited (429)")
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}

	var result userResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return "", "", "", fmt.Errorf("parse response: %w", err)
	}
	if result.SteamAccount.SteamID == "" {
		return "", "", "", fmt.Errorf("no linked Steam account")
	}
	sa := result.SteamAccount
	return sa.SteamID, sa.Icon, sa.Username, nil
}
