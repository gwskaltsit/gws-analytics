package analytics

import (
	"sort"
	"strings"
	"time"

	"gws-prod/internal/models"
)

// CounterpartyItem — a single counterparty trade (for row expansion)
type CounterpartyItem struct {
	Date       time.Time `json:"date"`
	ItemName   string    `json:"item_name"`
	Price      int       `json:"price"`
	FloatValue *float64  `json:"float_value,omitempty"`
	Direction  string    `json:"direction"` // "buy" (we bought) / "sell" (we sold)
}

// Counterparty — aggregated stats for a single nickname
type Counterparty struct {
	Nickname    string             `json:"nickname"`
	Role        string             `json:"role"` // "seller" / "buyer" / "both"
	TxCount     int                `json:"tx_count"`
	BuyCount    int                `json:"buy_count"`  // times we bought from them
	SellCount   int                `json:"sell_count"` // times we sold to them
	TotalCents  int                `json:"total_cents"`
	AvgCents    int                `json:"avg_cents"`
	FirstSeen   time.Time          `json:"first_seen"`
	LastSeen    time.Time          `json:"last_seen"`
	UniqueItems int                `json:"unique_items"`
	Items       []CounterpartyItem `json:"items"`
}

// CounterpartiesResult — the handler response
type CounterpartiesResult struct {
	Bot            string         `json:"bot"`
	Mode           string         `json:"mode"`
	Total          int            `json:"total"`
	TotalTx        int            `json:"total_tx"`
	Counterparties []Counterparty `json:"counterparties"`
}

// sourceForBot — which Source to look at for the given bot
func sourceForBot(bot string) string {
	switch bot {
	case "csfloat":
		return "CSF"
	case "buff":
		return "BF"
	case "csfparser":
		return "CSFP"
	default:
		return ""
	}
}

// CalculateCounterparties aggregates seller_name / buyer_name by nickname.
//
// mode:
//   - "purchases"  — sellers only (times we bought from them)
//   - "sales"      — buyers only (times we sold to them)
//   - "combined"   — both in one table (csfloat only: shared nickname space)
func CalculateCounterparties(
	purchases []models.PurchaseRecord,
	sales []models.SaleRecord,
	from, to time.Time,
	bot, mode string,
) *CounterpartiesResult {
	src := sourceForBot(bot)
	agg := make(map[string]*Counterparty)

	includeBuy := mode == "purchases" || mode == "combined"
	includeSell := mode == "sales" || mode == "combined"

	if includeBuy {
		for _, p := range purchases {
			if src != "" && p.Source != src {
				continue
			}
			if !from.IsZero() && p.CreatedAt.Before(from) {
				continue
			}
			if !to.IsZero() && p.CreatedAt.After(to) {
				continue
			}
			nick := strings.TrimSpace(p.SellerName)
			if nick == "" {
				continue
			}
			cp := agg[nick]
			if cp == nil {
				cp = &Counterparty{Nickname: nick, FirstSeen: p.CreatedAt, LastSeen: p.CreatedAt}
				agg[nick] = cp
			}
			cp.BuyCount++
			cp.TxCount++
			cp.TotalCents += p.Price
			if p.CreatedAt.Before(cp.FirstSeen) {
				cp.FirstSeen = p.CreatedAt
			}
			if p.CreatedAt.After(cp.LastSeen) {
				cp.LastSeen = p.CreatedAt
			}
			cp.Items = append(cp.Items, CounterpartyItem{
				Date:       p.CreatedAt,
				ItemName:   p.ItemName,
				Price:      p.Price,
				FloatValue: p.FloatValue,
				Direction:  "buy",
			})
		}
	}

	if includeSell {
		for _, s := range sales {
			if src != "" && s.Source != src {
				continue
			}
			if !from.IsZero() && s.CreatedAt.Before(from) {
				continue
			}
			if !to.IsZero() && s.CreatedAt.After(to) {
				continue
			}
			nick := strings.TrimSpace(s.BuyerName)
			if nick == "" {
				continue
			}
			cp := agg[nick]
			if cp == nil {
				cp = &Counterparty{Nickname: nick, FirstSeen: s.CreatedAt, LastSeen: s.CreatedAt}
				agg[nick] = cp
			}
			cp.SellCount++
			cp.TxCount++
			cp.TotalCents += s.Price
			if s.CreatedAt.Before(cp.FirstSeen) {
				cp.FirstSeen = s.CreatedAt
			}
			if s.CreatedAt.After(cp.LastSeen) {
				cp.LastSeen = s.CreatedAt
			}
			cp.Items = append(cp.Items, CounterpartyItem{
				Date:       s.CreatedAt,
				ItemName:   s.ItemName,
				Price:      s.Price,
				FloatValue: s.FloatValue,
				Direction:  "sell",
			})
		}
	}

	// Finalize: role, avg, uniqueItems, and sort items within each entry
	result := make([]Counterparty, 0, len(agg))
	totalTx := 0
	for _, cp := range agg {
		switch {
		case cp.BuyCount > 0 && cp.SellCount > 0:
			cp.Role = "both"
		case cp.SellCount > 0:
			cp.Role = "buyer"
		default:
			cp.Role = "seller"
		}
		if cp.TxCount > 0 {
			cp.AvgCents = cp.TotalCents / cp.TxCount
		}
		seen := make(map[string]struct{}, len(cp.Items))
		for _, it := range cp.Items {
			seen[it.ItemName] = struct{}{}
		}
		cp.UniqueItems = len(seen)
		sort.Slice(cp.Items, func(i, j int) bool {
			return cp.Items[i].Date.After(cp.Items[j].Date)
		})
		totalTx += cp.TxCount
		result = append(result, *cp)
	}

	// Primary sort: by TxCount desc, then TotalCents desc, then nickname
	sort.Slice(result, func(i, j int) bool {
		if result[i].TxCount != result[j].TxCount {
			return result[i].TxCount > result[j].TxCount
		}
		if result[i].TotalCents != result[j].TotalCents {
			return result[i].TotalCents > result[j].TotalCents
		}
		return result[i].Nickname < result[j].Nickname
	})

	return &CounterpartiesResult{
		Bot:            bot,
		Mode:           mode,
		Total:          len(result),
		TotalTx:        totalTx,
		Counterparties: result,
	}
}
