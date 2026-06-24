package buff163

// HistoryResponse is the Buff API response for buy_order/history and sell_order/history.
type HistoryResponse struct {
	Code string      `json:"code"`
	Data HistoryData `json:"data"`
}

// HistoryData holds one page of a paginated response.
type HistoryData struct {
	Items      []HistoryItem        `json:"items"`
	GoodsInfos map[string]GoodsInfo `json:"goods_infos"`
	TotalPage  int                  `json:"total_page"`
	TotalCount int                  `json:"total_count"`
}

// HistoryItem is a single history entry (a purchase or a sale).
type HistoryItem struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	GoodsID   int       `json:"goods_id"`
	Price     string    `json:"price"`      // "12.50" CNY
	Fee       string    `json:"fee"`        // "0.63" CNY
	CreatedAt int64     `json:"created_at"` // unix seconds
	UpdatedAt int64     `json:"updated_at"`
	AssetInfo AssetInfo `json:"asset_info"`
}

// AssetInfo holds asset (skin) information.
type AssetInfo struct {
	AssetID   string     `json:"assetid"`
	PaintWear string     `json:"paintwear"`
	Info      AssetExtra `json:"info"`
}

// AssetExtra holds extra asset details (seed, keychains, charm).
type AssetExtra struct {
	PaintSeed  int        `json:"paintseed"`
	Keychains  []Keychain `json:"keychains"`
	Metaphysic *struct {
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	} `json:"metaphysic"`
}

// Keychain is a keychain attached to a skin.
type Keychain struct {
	Name string `json:"name"`
}

// GoodsInfo holds product info (market hash name).
type GoodsInfo struct {
	MarketHashName string `json:"market_hash_name"`
}
