package youpin

import (
	"time"

	"gws-prod/internal/models"
	"gws-prod/internal/platforms"
)

const (
	// sellFeeMultiplier — youpin withholds ~1% on a sale (net proceeds = price × 0.99).
	sellFeeMultiplier = 0.99
	// Source code in TradingData (like BF/CSF/DM/CSM).
	sourceYouPin = "YP"
)

// orderTime — trade time: revocableOfferDeadline (preferred) or finishOrderTime.
func orderTime(o Order) time.Time {
	if t := parseTime(o.RevocableOfferDeadline); !t.IsZero() {
		return t
	}
	return parseTime(o.FinishOrderTime)
}

// productFen — item price in fen. If the item is 0, fall back to an even share of the order total.
func productFen(o Order, p Product) int64 {
	if fen := parseFen(p.Price); fen > 0 {
		return fen
	}
	n := int64(len(o.ProductDetailList))
	if n <= 0 {
		return 0
	}
	total := parseFen(o.PayAmount)
	if total <= 0 {
		total = parseFen(o.TotalAmount)
	}
	return total / n
}

// NormalizePurchases — youpin buy/list → PurchaseRecord (full cost, no fee deducted).
func NormalizePurchases(resp HistoryResponse, cnyToUsd float64, accountName string) platforms.TradeHistoryResult {
	var result platforms.TradeHistoryResult
	for _, o := range resp.Data.OrderList {
		ts := orderTime(o)
		seller := rawAsString(o.CounterParty)
		for _, p := range o.ProductDetailList {
			price := cnyFenToUsdCents(productFen(o, p), cnyToUsd)
			if price <= 0 {
				continue
			}
			result.Purchases = append(result.Purchases, models.PurchaseRecord{
				ID:          "YP-P-" + recordTail(o, p),
				CreatedAt:   ts,
				ItemName:    p.CommodityHashName,
				Price:       price,
				FloatValue:  parseFloatVal(p.Abrade),
				SellerName:  seller,
				AccountName: accountName,
				Source:      sourceYouPin,
			})
		}
	}
	return result
}

// NormalizeSales — youpin sell/list → SaleRecord (net proceeds ×0.99).
func NormalizeSales(resp HistoryResponse, cnyToUsd float64, accountName string) platforms.TradeHistoryResult {
	var result platforms.TradeHistoryResult
	for _, o := range resp.Data.OrderList {
		ts := orderTime(o)
		buyer := rawAsString(o.CounterParty)
		for _, p := range o.ProductDetailList {
			netFen := int64(float64(productFen(o, p)) * sellFeeMultiplier)
			price := cnyFenToUsdCents(netFen, cnyToUsd)
			if price <= 0 {
				continue
			}
			result.Sales = append(result.Sales, models.SaleRecord{
				ID:          "YP-S-" + recordTail(o, p),
				CreatedAt:   ts,
				ItemName:    p.CommodityHashName,
				Price:       price,
				FloatValue:  parseFloatVal(p.Abrade),
				BuyerName:   buyer,
				AccountName: accountName,
				Source:      sourceYouPin,
			})
		}
	}
	return result
}
