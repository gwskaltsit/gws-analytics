package csfloat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"gws-prod/internal/platforms"
)

const BASE_URL = "https://csfloat.com/api/v1"

// Client is a read-only CSFloat API client for trade history.
type Client struct {
	apiKey  string
	steamID string // fetched via /me
	http    *http.Client
}

// NewClient creates a CSFloat client with an API key and an optional proxy.
func NewClient(apiKey, proxy string) *Client {
	return &Client{
		apiKey: apiKey,
		http: &http.Client{
			Timeout:   30 * time.Second,
			Transport: platforms.ProxyTransport(proxy),
		},
	}
}

// GetSteamID returns the current user's steam_id (cached).
func (c *Client) GetSteamID(ctx context.Context) (string, error) {
	if c.steamID != "" {
		return c.steamID, nil
	}

	resp, err := c.doRequest(ctx, BASE_URL+"/me")
	if err != nil {
		return "", fmt.Errorf("get me: %w", err)
	}

	var me MeResponse
	if err := json.Unmarshal(resp, &me); err != nil {
		return "", fmt.Errorf("parse me: %w", err)
	}

	c.steamID = me.User.SteamID
	return c.steamID, nil
}

// GetProfile returns the current user's steam_id, avatar and username (single /me request).
func (c *Client) GetProfile(ctx context.Context) (steamID, avatar, username string, err error) {
	resp, err := c.doRequest(ctx, BASE_URL+"/me")
	if err != nil {
		return "", "", "", fmt.Errorf("get me: %w", err)
	}
	var me MeResponse
	if err := json.Unmarshal(resp, &me); err != nil {
		return "", "", "", fmt.Errorf("parse me: %w", err)
	}
	c.steamID = me.User.SteamID
	return me.User.SteamID, me.User.Avatar, me.User.Username, nil
}

// FetchTrades loads a page of trades for the given role.
// role: "buyer" (purchases) or "seller" (sales).
// We request verified + pending (pending = skin sent, balance on hold).
func (c *Client) FetchTrades(ctx context.Context, page, limit int, role string) (*TradesResponse, error) {
	url := fmt.Sprintf("%s/me/trades?page=%d&limit=%d&role=%s&state=verified,pending", BASE_URL, page, limit, role)

	resp, err := c.doRequest(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("fetch trades page %d role %s: %w", page, role, err)
	}

	var trades TradesResponse
	if err := json.Unmarshal(resp, &trades); err != nil {
		return nil, fmt.Errorf("parse trades: %w", err)
	}

	return &trades, nil
}

// doRequest performs an authenticated GET request with rate-limit handling.
func (c *Client) doRequest(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Authorization", c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://csfloat.com/")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("execute request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}

	// Check the status code BEFORE any rate-limit wait
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("rate limited (429)")
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}

	// Proactive wait — only on successful responses
	if remaining := resp.Header.Get("X-Ratelimit-Remaining"); remaining != "" {
		rem, _ := strconv.Atoi(remaining)
		if rem <= 2 {
			resetStr := resp.Header.Get("X-Ratelimit-Reset")
			if resetTs, err := strconv.ParseInt(resetStr, 10, 64); err == nil {
				wait := time.Until(time.Unix(resetTs, 0)) + time.Second
				if wait > 0 && wait < 60*time.Second {
					slog.Info("CSFloat: rate limit low, waiting", "remaining", rem, "wait", wait)
					select {
					case <-time.After(wait):
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
			}
		}
	}

	return body, nil
}

// --- CSFloat API types ---

// MeResponse is the response from /api/v1/me.
type MeResponse struct {
	User struct {
		SteamID  string `json:"steam_id"`
		Username string `json:"username"`
		Avatar   string `json:"avatar"`
	} `json:"user"`
}

// TradesResponse is the response from /api/v1/me/trades.
type TradesResponse struct {
	Trades []Trade `json:"trades"`
	Count  int     `json:"count"`
}

// Trade is a single CSFloat trade.
type Trade struct {
	ID        string    `json:"id"`
	Contract  Contract  `json:"contract"`
	BuyerID   string    `json:"buyer_id"`
	SellerID  string    `json:"seller_id"`
	Buyer     TradeUser `json:"buyer"`
	Seller    TradeUser `json:"seller"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
}

// Contract is a contract/listing.
type Contract struct {
	ID     string       `json:"id"`
	Price  int          `json:"price"` // in cents
	Item   ContractItem `json:"item"`
	SoldAt time.Time    `json:"sold_at"`
}

// ContractItem is the item in a contract.
type ContractItem struct {
	MarketHashName string   `json:"market_hash_name"`
	FloatValue     *float64 `json:"float_value,omitempty"`
}

// TradeUser is a participant in a trade.
type TradeUser struct {
	SteamID  string `json:"steam_id"`
	Username string `json:"username"`
}
