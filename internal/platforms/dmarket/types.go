package dmarket

// ExchangeHistoryResponse is the response from /exchange/v1/history.
type ExchangeHistoryResponse struct {
	Objects []ExchangeHistoryItem `json:"objects"`
	Total   int                   `json:"total"`
}

// ExchangeHistoryItem is an exchange-history entry.
type ExchangeHistoryItem struct {
	ID        string           `json:"id"`
	Type      string           `json:"type"`
	Subject   string           `json:"subject"`
	Changes   []ExchangeChange `json:"changes"`
	Status    string           `json:"status"`
	CreatedAt int64            `json:"createdAt"`
	Details   ExchangeDetails  `json:"details"`
}

// ExchangeChange is a balance change.
type ExchangeChange struct {
	Money      ExchangeMoney `json:"money"`
	ChangeType string        `json:"changeType"` // Credit, Debit
}

// ExchangeMoney is a monetary amount.
type ExchangeMoney struct {
	Amount   string `json:"amount"`   // string ("15.50")
	Currency string `json:"currency"` // "USD"
}

// ExchangeDetails holds the entry details.
type ExchangeDetails struct {
	Extra *ExchangeExtraInfo `json:"extra,omitempty"`
}

// ExchangeExtraInfo holds float and seed.
type ExchangeExtraInfo struct {
	FloatValue float64 `json:"floatValue,omitempty"`
	PaintSeed  int     `json:"paintSeed,omitempty"`
}
