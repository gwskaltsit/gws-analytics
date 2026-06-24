package platforms

import "gws-prod/internal/models"

// TradeHistoryResult is the outcome of fetching trade history from a platform.
type TradeHistoryResult struct {
	Purchases []models.PurchaseRecord
	Sales     []models.SaleRecord
	HasMore   bool
	Cursor    string // page number or offset for the next request
}
