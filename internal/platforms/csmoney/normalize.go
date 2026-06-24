package csmoney

import (
	"math"
	"strconv"
	"time"

	"gws-prod/internal/models"
	"gws-prod/internal/platforms"
)

// NormalizeSales converts CS.Money history items into SaleRecord.
// The CS.Money API only returns sales (sell history).
func NormalizeSales(items []HistoryItem) platforms.TradeHistoryResult {
	var result platforms.TradeHistoryResult

	for _, item := range items {
		// CS.Money statuses: sold, on_sale, removed, waiting — keep only sold.
		if item.Status != "sold" {
			continue
		}
		// sourceId is the dedup key; without it the record collapses into ID="" on merge.
		if item.SourceID == "" {
			continue
		}

		// Price: float dollars → cents
		price := int(math.Round(item.Details.OnWallet * 100))
		if price <= 0 {
			continue
		}

		// Float value
		var floatVal *float64
		if item.Details.SellOrder.Skins.Asset.Float != "" {
			if fv, err := strconv.ParseFloat(item.Details.SellOrder.Skins.Asset.Float, 64); err == nil && fv > 0 {
				floatVal = &fv
			}
		}

		// Time in ms. The 2.0 endpoint may omit createTime — fall back to updateTime,
		// otherwise CreatedAt=1970 (and a broken incremental cursor).
		ts := item.CreateTime
		if ts == 0 {
			ts = item.UpdateTime
		}

		result.Sales = append(result.Sales, models.SaleRecord{
			ID:         item.SourceID,
			CreatedAt:  time.Unix(ts/1000, 0),
			ItemName:   item.Details.SellOrder.Skins.Asset.Names.Full,
			Price:      price,
			FloatValue: floatVal,
			BuyerName:  item.Details.Buyer.SteamID64,
			Source:     "CSM",
		})
	}

	return result
}
