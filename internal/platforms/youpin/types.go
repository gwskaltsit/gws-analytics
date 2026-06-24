// Package youpin normalizes youpin898 (悠悠有品) trade history.
// A browser extension supplies the data from a live session (uu_token + WEB_UK); the
// server stores no secrets. Endpoints and units were reverse-engineered in
// GWS_Ltd/internal/imports/youpin.go (source: github.com/cyberbebebe/cs2-profit-checker).
// Prices are in CNY fen (1/100 of a yuan).
package youpin

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// HistoryResponse is the aggregated youpin buy/list or sell/list response (the extension
// merges the orderList of every page into a single object).
type HistoryResponse struct {
	Code int         `json:"code"`
	Data HistoryData `json:"data"`
}

// HistoryData is the response payload.
type HistoryData struct {
	OrderList []Order `json:"orderList"`
}

// Order is a single order (may contain several items). youpin returns numbers and
// strings inconsistently (sometimes string, sometimes number) → json.RawMessage + lazy parse.
type Order struct {
	OrderNo                json.RawMessage `json:"orderNo"`
	OrderDetailNo          json.RawMessage `json:"orderDetailNo"`
	FinishOrderTime        json.RawMessage `json:"finishOrderTime"`
	RevocableOfferDeadline json.RawMessage `json:"revocableOfferDeadline"`
	TotalAmount            json.RawMessage `json:"totalAmount"`
	PayAmount              json.RawMessage `json:"payAmount"`
	ProductDetailList      []Product       `json:"productDetailList"`
	CounterParty           json.RawMessage `json:"counterParty"`
}

// Product is an item inside an order.
type Product struct {
	CommodityHashName string          `json:"commodityHashName"`
	Price             json.RawMessage `json:"price"`
	AssertID          json.RawMessage `json:"assertId"` // youpin's typo — the canonical key
	Abrade            json.RawMessage `json:"abrade"`   // float value
	DopplerTitle      string          `json:"dopplerTitle"`
	PaintSeed         json.RawMessage `json:"paintSeed"`
}

// recordTail — stable record-ID tail: orderDetailNo (fallback orderNo) [+ :assetId].
// IMPORTANT: the extension (background.js youpinRecordTail) must produce the exact same tail,
// otherwise the stop-on-known-ID increment breaks. Change both sides in lockstep.
func recordTail(o Order, p Product) string {
	base := rawAsString(o.OrderDetailNo)
	if base == "" {
		base = rawAsString(o.OrderNo)
	}
	if asset := rawAsString(p.AssertID); asset != "" {
		return base + ":" + asset
	}
	return base
}

// rawAsString: json.RawMessage → string (strips quotes, null/"" → "").
func rawAsString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	s := strings.Trim(string(raw), `"`)
	if s == "" || s == "null" {
		return ""
	}
	return s
}

// parseFen: youpin returns the price as a string or a number, in fen (1/100 of a yuan).
// If a fractional value (yuan) comes in, multiply by 100.
func parseFen(raw json.RawMessage) int64 {
	s := rawAsString(raw)
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		if f != float64(int64(f)) {
			return int64(f * 100)
		}
		return int64(f)
	}
	return 0
}

func parseFloatVal(raw json.RawMessage) *float64 {
	s := rawAsString(raw)
	if s == "" {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		return nil
	}
	return &f
}

// parseTime: unix ms / unix s / ISO string → time.Time.
func parseTime(raw json.RawMessage) time.Time {
	s := rawAsString(raw)
	if s == "" {
		return time.Time{}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n > 1e12 {
			return time.UnixMilli(n)
		}
		return time.Unix(n, 0)
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// cnyFenToUsdCents: CNY fen × (CNY→USD) = USD cents (fen already equals CNY cents).
func cnyFenToUsdCents(priceFen int64, cnyToUsd float64) int {
	return int(float64(priceFen) * cnyToUsd)
}
