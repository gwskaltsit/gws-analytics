package csfloat

import (
	"gws-prod/internal/models"
	"gws-prod/internal/platforms"
)

// NormalizeTrades converts CSFloat trades into PurchaseRecord/SaleRecord.
// steamID is used to tell buys apart from sells.
func NormalizeTrades(trades []Trade, steamID string) platforms.TradeHistoryResult {
	var result platforms.TradeHistoryResult

	for _, t := range trades {
		// Skip cancelled/failed trades.
		// The API already filters by state=verified,pending, but double-check.
		if t.State != "verified" && t.State != "pending" {
			continue
		}

		isBuyer := t.BuyerID == steamID

		if isBuyer {
			result.Purchases = append(result.Purchases, models.PurchaseRecord{
				ID:          t.ID,
				CreatedAt:   t.CreatedAt,
				ItemName:    t.Contract.Item.MarketHashName,
				Price:       t.Contract.Price,
				FloatValue:  t.Contract.Item.FloatValue,
				SellerName:  t.Seller.Username,
				AccountID:   steamID,
				AccountName: t.Buyer.Username,
				Source:      "CSF",
			})
		} else {
			result.Sales = append(result.Sales, models.SaleRecord{
				ID:          t.ID,
				CreatedAt:   t.CreatedAt,
				ItemName:    t.Contract.Item.MarketHashName,
				Price:       t.Contract.Price,
				FloatValue:  t.Contract.Item.FloatValue,
				BuyerName:   t.Buyer.Username,
				AccountID:   steamID,
				AccountName: t.Seller.Username,
				Source:      "CSF",
			})
		}
	}

	return result
}
