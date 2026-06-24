package buff163

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"gws-prod/internal/models"
	"gws-prod/internal/platforms"
)

// NormalizePurchases converts Buff163 buy_order/history into PurchaseRecord.
// exchangeRate is the CNY→USD rate (e.g. 0.137), accountName is the account label.
func NormalizePurchases(resp HistoryResponse, exchangeRate float64, accountName string) platforms.TradeHistoryResult {
	var result platforms.TradeHistoryResult

	for _, item := range resp.Data.Items {
		price := priceToCentsUSD(item.Price, item.Fee, exchangeRate)
		if price <= 0 {
			continue
		}

		var floatVal *float64
		if item.AssetInfo.PaintWear != "" {
			if fv, err := strconv.ParseFloat(item.AssetInfo.PaintWear, 64); err == nil && fv > 0 {
				floatVal = &fv
			}
		}

		// Item name from goods_infos
		itemName := resolveItemName(resp.Data.GoodsInfos, item.GoodsID)

		result.Purchases = append(result.Purchases, models.PurchaseRecord{
			ID:          fmt.Sprintf("BF-P-%s", item.ID),
			CreatedAt:   time.Unix(item.UpdatedAt, 0),
			ItemName:    itemName,
			Price:       price,
			FloatValue:  floatVal,
			AccountName: accountName,
			Source:      "BF",
		})
	}

	return result
}

// NormalizeSales converts Buff163 sell_order/history into SaleRecord.
func NormalizeSales(resp HistoryResponse, exchangeRate float64, accountName string) platforms.TradeHistoryResult {
	var result platforms.TradeHistoryResult

	for _, item := range resp.Data.Items {
		price := priceToCentsUSD(item.Price, item.Fee, exchangeRate)
		if price <= 0 {
			continue
		}

		var floatVal *float64
		if item.AssetInfo.PaintWear != "" {
			if fv, err := strconv.ParseFloat(item.AssetInfo.PaintWear, 64); err == nil && fv > 0 {
				floatVal = &fv
			}
		}

		itemName := resolveItemName(resp.Data.GoodsInfos, item.GoodsID)

		result.Sales = append(result.Sales, models.SaleRecord{
			ID:          fmt.Sprintf("BF-S-%s", item.ID),
			CreatedAt:   time.Unix(item.UpdatedAt, 0),
			ItemName:    itemName,
			Price:       price,
			FloatValue:  floatVal,
			AccountName: accountName,
			Source:      "BF",
		})
	}

	return result
}

// priceToCentsUSD converts a CNY price into USD cents.
// Purchases: (price + fee) — full cost.
// Sales: (price - fee) — net proceeds.
// exchangeRate is the CNY→USD rate.
func priceToCentsUSD(priceStr, feeStr string, exchangeRate float64) int {
	price, err := strconv.ParseFloat(priceStr, 64)
	if err != nil || price <= 0 {
		return 0
	}

	fee, _ := strconv.ParseFloat(feeStr, 64)

	// Total CNY (the API may or may not already fold the fee into price)
	totalCNY := price - fee
	if totalCNY <= 0 {
		totalCNY = price
	}

	// CNY → USD → cents
	usd := totalCNY * exchangeRate
	return int(math.Round(usd * 100))
}

// resolveItemName looks up market_hash_name by goods_id.
func resolveItemName(infos map[string]GoodsInfo, goodsID int) string {
	key := strconv.Itoa(goodsID)
	if info, ok := infos[key]; ok && info.MarketHashName != "" {
		return info.MarketHashName
	}
	return fmt.Sprintf("Unknown (goods_id: %d)", goodsID)
}
