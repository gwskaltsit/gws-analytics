package dmarket

import (
	"math"
	"strconv"
	"strings"
	"time"

	"gws-prod/internal/models"
	"gws-prod/internal/platforms"
)

// NormalizePurchases converts DMarket purchase items into PurchaseRecord.
func NormalizePurchases(items []ExchangeHistoryItem) platforms.TradeHistoryResult {
	var result platforms.TradeHistoryResult

	for _, item := range items {
		price := parsePriceToCents(item.Changes)
		var floatVal *float64
		if item.Details.Extra != nil && item.Details.Extra.FloatValue > 0 {
			fv := item.Details.Extra.FloatValue
			floatVal = &fv
		}

		result.Purchases = append(result.Purchases, models.PurchaseRecord{
			ID:         item.ID,
			CreatedAt:  time.Unix(item.CreatedAt, 0),
			ItemName:   item.Subject,
			Price:      price,
			FloatValue: floatVal,
			Source:     "DM",
		})
	}

	return result
}

// NormalizeSales converts DMarket sale items into SaleRecord.
func NormalizeSales(items []ExchangeHistoryItem) platforms.TradeHistoryResult {
	var result platforms.TradeHistoryResult

	for _, item := range items {
		price := parsePriceToCents(item.Changes)
		var floatVal *float64
		if item.Details.Extra != nil && item.Details.Extra.FloatValue > 0 {
			fv := item.Details.Extra.FloatValue
			floatVal = &fv
		}

		result.Sales = append(result.Sales, models.SaleRecord{
			ID:         item.ID,
			CreatedAt:  time.Unix(item.CreatedAt, 0),
			ItemName:   item.Subject,
			Price:      price,
			FloatValue: floatVal,
			Source:     "DM",
		})
	}

	return result
}

// parsePriceToCents extracts the price from Changes and converts it to cents.
// DMarket stores prices as dollar strings ("15.50" → 1550).
func parsePriceToCents(changes []ExchangeChange) int {
	for _, ch := range changes {
		amount := strings.TrimSpace(ch.Money.Amount)
		if amount == "" {
			continue
		}
		f, err := strconv.ParseFloat(amount, 64)
		if err != nil {
			continue
		}
		return int(math.Round(math.Abs(f) * 100))
	}
	return 0
}
