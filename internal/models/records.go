package models

import "time"

// PurchaseRecord is a purchase entry (the common denominator across all bots).
type PurchaseRecord struct {
	CreatedAt   time.Time `json:"created_at"`
	FloatValue  *float64  `json:"float_value,omitempty"`
	ID          string    `json:"id"`
	AccountID   string    `json:"account_id"`
	AccountName string    `json:"account_name"`
	ItemName    string    `json:"item_name"`
	SellerName  string    `json:"seller_name"`
	Source      string    `json:"source,omitempty"`
	State       string    `json:"state,omitempty"`
	Price       int       `json:"price"`
}

// SaleRecord is a sale entry.
type SaleRecord struct {
	CreatedAt   time.Time `json:"created_at"`
	FloatValue  *float64  `json:"float_value,omitempty"`
	AccountName string    `json:"account_name"`
	AccountID   string    `json:"account_id"`
	ItemName    string    `json:"item_name"`
	ID          string    `json:"id"`
	BuyerName   string    `json:"buyer_name"`
	State       string    `json:"state,omitempty"`
	Source      string    `json:"source,omitempty"`
	Price       int       `json:"price"`
}

// MatchedTrade is a matched trade (purchase + sale).
type MatchedTrade struct {
	SaleDate          time.Time `json:"sale_date"`
	PurchaseDate      time.Time `json:"purchase_date"`
	FloatValue        *float64  `json:"float_value,omitempty"`
	PurchaseAccountID string    `json:"purchase_account_id"`
	SaleID            string    `json:"sale_id"`
	PurchaseID        string    `json:"purchase_id"`
	SaleAccountID     string    `json:"sale_account_id"`
	ItemName          string    `json:"item_name"`
	PurchaseSource    string    `json:"purchase_source,omitempty"`
	SaleSource        string    `json:"sale_source,omitempty"`
	SalePrice         int       `json:"sale_price"`
	PurchasePrice     int       `json:"purchase_price"`
	DaysHeld          int       `json:"days_held"`
	Profit            int       `json:"profit"`
}

// MatchedStats holds aggregate stats over matched trades.
type MatchedStats struct {
	TotalMatched     int     `json:"total_matched"`
	TotalProfit      int     `json:"total_profit"`
	AverageProfit    float64 `json:"average_profit"`
	AverageDaysHeld  float64 `json:"average_days_held"`
	TotalPurchased   int     `json:"total_purchased"`
	TotalSold        int     `json:"total_sold"`
	ProfitPercentage float64 `json:"profit_percentage"`
}
