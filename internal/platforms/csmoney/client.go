package csmoney

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"gws-prod/internal/platforms"
)

const BASE_URL = "https://cs.money"

// Client is a read-only CS.Money API client (cookie-based history access).
type Client struct {
	cookie    string
	userAgent string
	http      *http.Client
}

// NewClient creates a CS.Money client with an optional proxy.
func NewClient(cookie, userAgent, proxy string) *Client {
	return &Client{
		cookie:    cookie,
		userAgent: userAgent,
		http: &http.Client{
			Timeout:   30 * time.Second,
			Transport: platforms.ProxyTransport(proxy),
		},
	}
}

// FetchHistory loads the sell history.
func (c *Client) FetchHistory(ctx context.Context, limit int, offset int64) ([]HistoryItem, error) {
	url := fmt.Sprintf("%s/1.0/market/history?limit=%d&noCache=true", BASE_URL, limit)
	if offset > 0 {
		url += fmt.Sprintf("&offset=%d", offset)
	}

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	// Chrome headers (browser emulation)
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Referer", "https://cs.money/market/sell-history/")
	req.Header.Set("x-client-app", "web")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Site", "same-origin")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("execute request: %w", err)
	}
	defer resp.Body.Close()

	// Read the body (with gzip support)
	var reader io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		gr, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("gzip reader: %w", err)
		}
		defer gr.Close()
		reader = gr
	}

	body, err := io.ReadAll(io.LimitReader(reader, 10<<20))
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("rate limited (429)")
	}

	if resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("forbidden (403) — cookie expired or invalid")
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}

	var items []HistoryItem
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	return items, nil
}

// --- CS.Money API types ---

// HistoryItem is a CS.Money sell-history entry.
type HistoryItem struct {
	SourceID   string  `json:"sourceId"`
	Status     string  `json:"status"`
	CreateTime int64   `json:"createTime"`
	UpdateTime int64   `json:"updateTime"`
	Offset     int64   `json:"offset"`
	Details    Details `json:"details"`
}

// Details holds the entry details.
type Details struct {
	OnWallet  float64   `json:"onWallet"` // price in dollars (float!)
	Buyer     BuyerInfo `json:"buyer"`
	SellOrder SellOrder `json:"sellOrder"`
}

// BuyerInfo holds buyer information.
type BuyerInfo struct {
	SteamID64 string `json:"steamId64"`
}

// SellOrder holds sell-order information.
type SellOrder struct {
	Skins SkinInfo `json:"skins"`
}

// SkinInfo holds skin information.
type SkinInfo struct {
	ID    int64     `json:"id"`
	Asset AssetInfo `json:"asset"`
}

// AssetInfo holds asset information.
type AssetInfo struct {
	Float string   `json:"float"`
	Names NameInfo `json:"names"`
}

// NameInfo holds item names.
type NameInfo struct {
	Full string `json:"full"`
}
