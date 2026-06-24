package analytics

import (
	"sort"
	"time"

	"gws-prod/internal/fees"
	"gws-prod/internal/models"
)

// HeatmapTopItem represents a top item in a heatmap cell
type HeatmapTopItem struct {
	Name        string  `json:"name"`
	Count       int     `json:"count"`
	TotalAmount int     `json:"total_amount"`
	AvgProfit   float64 `json:"avg_profit"`
}

// HeatmapCell represents data for one cell (hour × day_of_week)
type HeatmapCell struct {
	Hour      int              `json:"hour"`
	DayOfWeek int              `json:"day_of_week"`
	Count     int              `json:"count"`
	Total     int              `json:"total"`
	AvgAmount float64          `json:"avg_amount"`
	AvgProfit float64          `json:"avg_profit"`
	AvgROI    float64          `json:"avg_roi"`
	TopItems  []HeatmapTopItem `json:"top_items"`
}

// HeatmapSummary contains aggregated statistics
type HeatmapSummary struct {
	TotalCount     int     `json:"total_count"`
	TotalAmount    float64 `json:"total_amount"`
	AvgProfit      float64 `json:"avg_profit"`
	BestTime       string  `json:"best_time"`
	BestTimeValue  float64 `json:"best_time_value"`
	WorstTime      string  `json:"worst_time"`
	WorstTimeValue float64 `json:"worst_time_value"`
}

// HeatmapData contains the full heatmap response
type HeatmapData struct {
	Mode    string          `json:"mode"`
	Cells   [][]HeatmapCell `json:"cells"`
	Summary HeatmapSummary  `json:"summary"`
}

var dayNames = []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

func toMondayBasedIndex(weekday int) int {
	if weekday == 0 {
		return 6
	}
	return weekday - 1
}

// CalculatePurchasesHeatmap generates heatmap data for purchases
func CalculatePurchasesHeatmap(purchases []models.PurchaseRecord, from, to time.Time, accountID string) *HeatmapData {
	cells := make([][]HeatmapCell, 24)
	for h := 0; h < 24; h++ {
		cells[h] = make([]HeatmapCell, 7)
		for d := 0; d < 7; d++ {
			cells[h][d] = HeatmapCell{
				Hour:      h,
				DayOfWeek: d,
				TopItems:  []HeatmapTopItem{},
			}
		}
	}

	type cellKey struct {
		hour int
		day  int
	}
	itemStats := make(map[cellKey]map[string]*HeatmapTopItem)

	var totalCount int
	var totalAmount int

	for _, p := range purchases {
		if !from.IsZero() && p.CreatedAt.Before(from) {
			continue
		}
		if !to.IsZero() && p.CreatedAt.After(to) {
			continue
		}
		if accountID != "" && p.AccountID != accountID {
			continue
		}

		hour := p.CreatedAt.Hour()
		day := toMondayBasedIndex(int(p.CreatedAt.Weekday()))

		cells[hour][day].Count++
		cells[hour][day].Total += p.Price
		totalCount++
		totalAmount += p.Price

		key := cellKey{hour, day}
		if itemStats[key] == nil {
			itemStats[key] = make(map[string]*HeatmapTopItem)
		}
		if itemStats[key][p.ItemName] == nil {
			itemStats[key][p.ItemName] = &HeatmapTopItem{Name: p.ItemName}
		}
		itemStats[key][p.ItemName].Count++
		itemStats[key][p.ItemName].TotalAmount += p.Price
	}

	var bestCell, worstCell *HeatmapCell
	var bestValue, worstValue float64 = -1, -1

	for h := 0; h < 24; h++ {
		for d := 0; d < 7; d++ {
			cell := &cells[h][d]
			if cell.Count > 0 {
				cell.AvgAmount = float64(cell.Total) / float64(cell.Count) / 100.0

				key := cellKey{h, d}
				if items, ok := itemStats[key]; ok {
					topItems := make([]HeatmapTopItem, 0, len(items))
					for _, item := range items {
						topItems = append(topItems, *item)
					}
					sort.Slice(topItems, func(i, j int) bool {
						return topItems[i].Count > topItems[j].Count
					})
					if len(topItems) > 5 {
						topItems = topItems[:5]
					}
					cell.TopItems = topItems
				}

				if bestValue < 0 || float64(cell.Count) > bestValue {
					bestValue = float64(cell.Count)
					bestCell = cell
				}
				if worstValue < 0 || float64(cell.Count) < worstValue {
					worstValue = float64(cell.Count)
					worstCell = cell
				}
			}
		}
	}

	summary := HeatmapSummary{
		TotalCount:  totalCount,
		TotalAmount: float64(totalAmount) / 100.0,
	}

	if bestCell != nil {
		summary.BestTime = formatTimeSlot(bestCell.Hour, bestCell.DayOfWeek)
		summary.BestTimeValue = float64(bestCell.Count)
	}
	if worstCell != nil && worstCell.Count > 0 {
		summary.WorstTime = formatTimeSlot(worstCell.Hour, worstCell.DayOfWeek)
		summary.WorstTimeValue = float64(worstCell.Count)
	}

	return &HeatmapData{
		Mode:    "purchases",
		Cells:   cells,
		Summary: summary,
	}
}

// CalculateSalesHeatmap generates heatmap data for matched sales with profit
func CalculateSalesHeatmap(purchases []models.PurchaseRecord, sales []models.SaleRecord, from, to time.Time, accountID string, f *fees.Fees) *HeatmapData {
	matched := MatchSalesWithPurchases(sales, purchases, f)

	cells := make([][]HeatmapCell, 24)
	for h := 0; h < 24; h++ {
		cells[h] = make([]HeatmapCell, 7)
		for d := 0; d < 7; d++ {
			cells[h][d] = HeatmapCell{
				Hour:      h,
				DayOfWeek: d,
				TopItems:  []HeatmapTopItem{},
			}
		}
	}

	type cellKey struct {
		hour int
		day  int
	}
	type itemProfit struct {
		name        string
		count       int
		totalAmount int
		totalProfit int
	}
	itemStats := make(map[cellKey]map[string]*itemProfit)

	var totalCount int
	var totalSaleAmount int
	var totalProfit int
	var totalPurchaseAmount int

	for _, m := range matched {
		if !from.IsZero() && m.SaleDate.Before(from) {
			continue
		}
		if !to.IsZero() && m.SaleDate.After(to) {
			continue
		}
		if accountID != "" {
			if m.PurchaseAccountID != accountID && m.SaleAccountID != accountID {
				continue
			}
		}

		hour := m.SaleDate.Hour()
		day := toMondayBasedIndex(int(m.SaleDate.Weekday()))

		profit := m.SalePrice - m.PurchasePrice

		cells[hour][day].Count++
		cells[hour][day].Total += m.SalePrice
		totalCount++
		totalSaleAmount += m.SalePrice
		totalProfit += profit
		totalPurchaseAmount += m.PurchasePrice

		key := cellKey{hour, day}
		if itemStats[key] == nil {
			itemStats[key] = make(map[string]*itemProfit)
		}
		if itemStats[key][m.ItemName] == nil {
			itemStats[key][m.ItemName] = &itemProfit{name: m.ItemName}
		}
		itemStats[key][m.ItemName].count++
		itemStats[key][m.ItemName].totalAmount += m.SalePrice
		itemStats[key][m.ItemName].totalProfit += profit
	}

	type cellProfit struct {
		totalProfit   int
		totalPurchase int
		count         int
	}
	cellProfits := make(map[cellKey]*cellProfit)

	for _, m := range matched {
		if !from.IsZero() && m.SaleDate.Before(from) {
			continue
		}
		if !to.IsZero() && m.SaleDate.After(to) {
			continue
		}
		if accountID != "" && m.PurchaseAccountID != accountID && m.SaleAccountID != accountID {
			continue
		}

		hour := m.SaleDate.Hour()
		day := toMondayBasedIndex(int(m.SaleDate.Weekday()))
		key := cellKey{hour, day}

		if cellProfits[key] == nil {
			cellProfits[key] = &cellProfit{}
		}
		cellProfits[key].totalProfit += m.SalePrice - m.PurchasePrice
		cellProfits[key].totalPurchase += m.PurchasePrice
		cellProfits[key].count++
	}

	var bestCell, worstCell *HeatmapCell
	var bestROI, worstROI float64 = -999, 999

	for h := 0; h < 24; h++ {
		for d := 0; d < 7; d++ {
			cell := &cells[h][d]
			key := cellKey{h, d}

			if cell.Count > 0 {
				cell.AvgAmount = float64(cell.Total) / float64(cell.Count) / 100.0

				if cp, ok := cellProfits[key]; ok && cp.count > 0 {
					cell.AvgProfit = float64(cp.totalProfit) / float64(cp.count) / 100.0
					if cp.totalPurchase > 0 {
						cell.AvgROI = float64(cp.totalProfit) / float64(cp.totalPurchase) * 100.0
					}
				}

				if items, ok := itemStats[key]; ok {
					topItems := make([]HeatmapTopItem, 0, len(items))
					for _, item := range items {
						avgProfit := 0.0
						if item.count > 0 {
							avgProfit = float64(item.totalProfit) / float64(item.count) / 100.0
						}
						topItems = append(topItems, HeatmapTopItem{
							Name:        item.name,
							Count:       item.count,
							TotalAmount: item.totalAmount,
							AvgProfit:   avgProfit,
						})
					}
					sort.Slice(topItems, func(i, j int) bool {
						return topItems[i].AvgProfit > topItems[j].AvgProfit
					})
					if len(topItems) > 5 {
						topItems = topItems[:5]
					}
					cell.TopItems = topItems
				}

				if cell.Count >= 3 {
					if cell.AvgROI > bestROI {
						bestROI = cell.AvgROI
						bestCell = cell
					}
					if cell.AvgROI < worstROI {
						worstROI = cell.AvgROI
						worstCell = cell
					}
				}
			}
		}
	}

	summary := HeatmapSummary{
		TotalCount:  totalCount,
		TotalAmount: float64(totalSaleAmount) / 100.0,
	}

	if totalCount > 0 {
		summary.AvgProfit = float64(totalProfit) / float64(totalCount) / 100.0
	}

	if bestCell != nil {
		summary.BestTime = formatTimeSlot(bestCell.Hour, bestCell.DayOfWeek)
		summary.BestTimeValue = bestCell.AvgROI
	}
	if worstCell != nil {
		summary.WorstTime = formatTimeSlot(worstCell.Hour, worstCell.DayOfWeek)
		summary.WorstTimeValue = worstCell.AvgROI
	}

	return &HeatmapData{
		Mode:    "sales",
		Cells:   cells,
		Summary: summary,
	}
}

func formatTimeSlot(hour, dayOfWeek int) string {
	dayName := dayNames[dayOfWeek]
	return dayName + " " + formatHour(hour)
}

func formatHour(hour int) string {
	if hour < 10 {
		return "0" + string(rune('0'+hour)) + ":00"
	}
	return string([]rune{rune('0' + hour/10), rune('0' + hour%10)}) + ":00"
}
