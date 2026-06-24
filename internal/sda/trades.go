package sda

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// GetTradeOffers fetches the active incoming trade offers for an account.
func GetTradeOffers(acc *Account, mgr *AccountManager) ([]TradeOffer, error) {
	if err := EnsureSession(acc, mgr); err != nil {
		return nil, fmt.Errorf("ensure session: %w", err)
	}

	rateLimitWait(acc.MaFile.AccountName)

	// Thread-safe read of the access token.
	accessToken := acc.GetAccessToken()
	if accessToken == "" {
		return nil, fmt.Errorf("no access token")
	}

	params := url.Values{
		"access_token":        {accessToken},
		"get_received_offers": {"1"},
		"get_sent_offers":     {"0"},
		"active_only":         {"1"},
		"get_descriptions":    {"1"},
		"language":            {"english"},
	}

	reqURL := STEAM_API_BASE + "/IEconService/GetTradeOffers/v1?" + params.Encode()
	req, err := http.NewRequest("GET", reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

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

	var result tradeOffersResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	// Build a descriptions lookup: appid+classid → description.
	descLookup := make(map[string]tradeDescription)
	for _, desc := range result.Response.Descriptions {
		key := fmt.Sprintf("%d_%s", desc.AppID, desc.ClassID)
		descLookup[key] = desc
	}

	// Convert into our TradeOffer with enriched items.
	offers := make([]TradeOffer, 0, len(result.Response.TradeOffersReceived))
	for _, raw := range result.Response.TradeOffersReceived {
		offer := TradeOffer{
			TradeOfferID:   raw.TradeOfferID,
			PartnerID:      raw.AccountIDOther,
			Message:        raw.Message,
			State:          raw.TradeOfferState,
			TimeCreated:    raw.TimeCreated,
			ItemsToGive:    enrichItems(raw.ItemsToGive, descLookup),
			ItemsToReceive: enrichItems(raw.ItemsToReceive, descLookup),
		}
		offers = append(offers, offer)
	}

	return offers, nil
}

// AcceptTradeOffer accepts a trade offer.
func AcceptTradeOffer(acc *Account, mgr *AccountManager, tradeOfferID string) error {
	if err := EnsureSession(acc, mgr); err != nil {
		return fmt.Errorf("ensure session: %w", err)
	}

	rateLimitWait(acc.MaFile.AccountName)

	// Thread-safe read of the fields.
	sessionID := acc.GetSessionID()
	steamID := acc.SteamID()

	tradeURL := STEAM_COMMUNITY + "/tradeoffer/" + tradeOfferID + "/accept"

	form := url.Values{
		"sessionid":    {sessionID},
		"serverid":     {"1"},
		"tradeofferid": {tradeOfferID},
		"partner":      {fmt.Sprintf("%d", steamID)},
	}

	req, err := http.NewRequest("POST", tradeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}

	for _, c := range GetSteamCookies(acc) {
		req.AddCookie(c)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", STEAM_COMMUNITY+"/tradeoffer/"+tradeOfferID+"/")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == 429 {
		markRateLimited(acc.MaFile.AccountName)
		return fmt.Errorf("rate limited (429)")
	}

	io.ReadAll(io.LimitReader(resp.Body, MAX_RESPONSE_SIZE))

	if resp.StatusCode != 200 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}

	return nil
}

// DeclineTradeOffer declines a trade offer via the Steam Web API.
func DeclineTradeOffer(acc *Account, mgr *AccountManager, tradeOfferID string) error {
	if err := EnsureSession(acc, mgr); err != nil {
		return fmt.Errorf("ensure session: %w", err)
	}

	rateLimitWait(acc.MaFile.AccountName)

	accessToken := acc.GetAccessToken()

	params := url.Values{
		"access_token": {accessToken},
		"tradeofferid": {tradeOfferID},
	}

	req, err := http.NewRequest("POST",
		STEAM_API_BASE+"/IEconService/DeclineTradeOffer/v1",
		strings.NewReader(params.Encode()))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == 429 {
		markRateLimited(acc.MaFile.AccountName)
		return fmt.Errorf("rate limited (429)")
	}

	if resp.StatusCode != 200 {
		io.ReadAll(io.LimitReader(resp.Body, MAX_RESPONSE_SIZE))
		return fmt.Errorf("status %d", resp.StatusCode)
	}

	return nil
}

// --- Steam API response structures ---

type tradeOffersResponse struct {
	Response struct {
		TradeOffersReceived []rawTradeOffer    `json:"trade_offers_received"`
		Descriptions        []tradeDescription `json:"descriptions"`
	} `json:"response"`
}

type rawTradeOffer struct {
	TradeOfferID    string         `json:"tradeofferid"`
	AccountIDOther  uint64         `json:"accountid_other"`
	Message         string         `json:"message"`
	TradeOfferState int            `json:"trade_offer_state"`
	ItemsToGive     []rawTradeItem `json:"items_to_give"`
	ItemsToReceive  []rawTradeItem `json:"items_to_receive"`
	TimeCreated     int64          `json:"time_created"`
	TimeUpdated     int64          `json:"time_updated"`
}

type rawTradeItem struct {
	AppID   int    `json:"appid"`
	AssetID string `json:"assetid"`
	ClassID string `json:"classid"`
	Amount  string `json:"amount"`
}

type tradeDescription struct {
	AppID      int    `json:"appid"`
	ClassID    string `json:"classid"`
	Name       string `json:"name"`
	MarketName string `json:"market_name"`
	IconURL    string `json:"icon_url"`
	Type       string `json:"type"`
}

// enrichItems augments raw items with data from the descriptions lookup.
func enrichItems(raw []rawTradeItem, descs map[string]tradeDescription) []TradeItem {
	if raw == nil {
		return nil
	}

	items := make([]TradeItem, 0, len(raw))
	for _, r := range raw {
		item := TradeItem{
			AppID:   r.AppID,
			AssetID: r.AssetID,
			ClassID: r.ClassID,
		}

		key := fmt.Sprintf("%d_%s", r.AppID, r.ClassID)
		if desc, ok := descs[key]; ok {
			item.Name = desc.Name
			item.MarketName = desc.MarketName
			item.IconURL = desc.IconURL
		}

		items = append(items, item)
	}

	return items
}
