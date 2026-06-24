package analytics

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"gws-prod/internal/fees"
	"gws-prod/internal/models"
)

// AnalyticsSummary - KPI metrics
type AnalyticsSummary struct {
	Comparison     *SummaryComparison `json:"comparison,omitempty"`
	TotalProfit    int                `json:"total_profit"`
	ROI            float64            `json:"roi"`
	TradesCount    int                `json:"trades_count"`
	AvgHoldDays    float64            `json:"avg_hold_days"`
	WinRate        float64            `json:"win_rate"`
	AvgProfit      float64            `json:"avg_profit"`
	TotalPurchased int                `json:"total_purchased"`
	TotalSold      int                `json:"total_sold"`
	UnmatchedBuys  int                `json:"unmatched_buys"`
	UnmatchedSales int                `json:"unmatched_sales"`
	// Strictly within the period: both purchase and sale fall inside [from, to]
	StrictTrades   int `json:"strict_trades"`
	StrictProfit   int `json:"strict_profit"`
	StrictInvested int `json:"strict_invested"`
}

type SummaryComparison struct {
	ProfitChange      int     `json:"profit_change"`
	ROIChange         float64 `json:"roi_change"`
	TradesCountChange int     `json:"trades_count_change"`
	AvgHoldChange     float64 `json:"avg_hold_change"`
}

type ProfitChartData struct {
	Labels []string  `json:"labels"`
	Data   []float64 `json:"data"`
}

// PurchaseTrendData holds the Purchase Trend chart data (purchases/day + projected profit)
type PurchaseTrendData struct {
	Labels []string  `json:"labels"`
	Counts []int     `json:"counts"`
	Spent  []float64 `json:"spent"`
	Profit []float64 `json:"profit"`
}

type TopItemStats struct {
	ItemName        string   `json:"item_name"`
	PurchaseSources []string `json:"purchase_sources"`
	SaleSources     []string `json:"sale_sources"`
	TotalProfit     int      `json:"total_profit"`
	TradeCount      int      `json:"trade_count"`
	AvgProfit       float64  `json:"avg_profit"`
	AvgHoldDays     float64  `json:"avg_hold_days"`
	WinRate         float64  `json:"win_rate"`
}

type AccountAnalytics struct {
	AccountID   string  `json:"account_id"`
	AccountName string  `json:"account_name"`
	TotalProfit int     `json:"total_profit"`
	TradeCount  int     `json:"trade_count"`
	ROI         float64 `json:"roi"`
	AvgProfit   float64 `json:"avg_profit"`
}

// MatchSalesWithPurchases matches sales with purchases using three-pass logic:
//
//	Pass 1   — exact %.14f-key match on item_name + float (fast O(1) hash lookup)
//	Pass 1.5 — fuzzy float match for unmatched float sales (TM-rounding case)
//	Pass 2   — FIFO by item_name for unmatched null-float sales → null-float purchases
//
// Pass 1.5 is needed because gifts.tm (TM) rounds paintwear to 6-7 digits,
// while Buff/CSF/DM store 14-16. The exact %.14f key won't unify them. A fuzzy
// match with tolerance = 0.5 / 10^minPrec covers this while staying safe
// (see FloatsMatch — it won't merge two distinct physical skins in one bucket).
//
// False-positive protection in pass 1.5:
//   - bucket by item_name (different item_name is never a pair)
//   - 1:1 — the purchase used-flag is shared with pass 1, so one purchase is never reused
//   - chronological order: purchase.CreatedAt < sale.CreatedAt
//   - tolerance never drops below a floor of 4 digits → 0.5 won't match 0.500001
func MatchSalesWithPurchases(sales []models.SaleRecord, purchases []models.PurchaseRecord, f *fees.Fees) []models.MatchedTrade {
	var matched []models.MatchedTrade

	// === Pass 1: exact match on item_name + float ===

	// Index of purchases WITH a float: "itemName_0.12345678901234" → []PurchaseRecord
	floatPurchaseMap := make(map[string][]models.PurchaseRecord)
	for _, p := range purchases {
		if p.FloatValue != nil {
			key := fmt.Sprintf("%s_%.14f", p.ItemName, *p.FloatValue)
			floatPurchaseMap[key] = append(floatPurchaseMap[key], p)
		}
	}
	for key := range floatPurchaseMap {
		sort.Slice(floatPurchaseMap[key], func(i, j int) bool {
			return floatPurchaseMap[key][i].CreatedAt.Before(floatPurchaseMap[key][j].CreatedAt)
		})
	}
	floatPurchaseIdx := make(map[string]int)

	// Tracks which sales were already matched in pass 1
	matchedSaleIDs := make(map[string]bool)

	for _, sale := range sales {
		if sale.FloatValue == nil {
			continue // pass 1 only handles sales with a float
		}

		key := fmt.Sprintf("%s_%.14f", sale.ItemName, *sale.FloatValue)
		candidates := floatPurchaseMap[key]
		idx := floatPurchaseIdx[key]

		found := false
		var purchase models.PurchaseRecord
		for idx < len(candidates) {
			if candidates[idx].CreatedAt.Before(sale.CreatedAt) {
				purchase = candidates[idx]
				floatPurchaseIdx[key] = idx + 1
				found = true
				break
			}
			idx++
			floatPurchaseIdx[key] = idx
		}

		if !found {
			continue // no float match — try again in pass 2
		}

		matchedSaleIDs[sale.ID] = true
		matched = append(matched, buildMatchedTrade(purchase, sale, f))
	}

	// === Pass 1.5: fuzzy float match for unmatched float sales ===
	// Case: gifts.tm (CGM) rounds paintwear to 6-7 digits, while the original
	// purchase from Buff/CSF/DM stores 14-16 digits. Exact %.14f won't unify them.
	//
	// Safety: tolerance = 0.5 / 10^minPrec (with floor minPrec≥4),
	// 1:1 used-tracking shared with pass 1 (no float purchase is used
	// twice), bucket by item_name, chronological order.

	// fuzzyUsedID — float purchases already consumed in pass 1 (chronological idx).
	fuzzyUsedID := make(map[string]bool)
	for k, ps := range floatPurchaseMap {
		used := floatPurchaseIdx[k]
		for i := 0; i < used && i < len(ps); i++ {
			fuzzyUsedID[ps[i].ID] = true
		}
	}

	// fuzzyByName — remaining float purchases sorted chronologically per name.
	fuzzyByName := make(map[string][]models.PurchaseRecord)
	for _, p := range purchases {
		if p.FloatValue == nil || fuzzyUsedID[p.ID] {
			continue
		}
		fuzzyByName[p.ItemName] = append(fuzzyByName[p.ItemName], p)
	}
	for name := range fuzzyByName {
		sort.Slice(fuzzyByName[name], func(i, j int) bool {
			return fuzzyByName[name][i].CreatedAt.Before(fuzzyByName[name][j].CreatedAt)
		})
	}

	// AMBIGUITY GUARD: in prod ~34 / 818 buckets have purchase pairs with a
	// float difference < 5e-7 (two distinct physical skins of the same hash_name
	// with very close paintwears). With a TM-rounded sale float, fuzzy could grab
	// the wrong purchase → false match. Protection: for each sale, gather all valid
	// fuzzy candidates (chronological + FloatsMatch + not used). Match ONLY
	// if there is **exactly one** candidate (no double-take). 2+ → skip (the sale
	// stays unmatched; better to skip than bind it to the wrong one).
	// SCOPE GUARD: fuzzy match is needed ONLY when the sale has low precision —
	// that's the TM-rounding signature (gifts.tm rounds paintwear to 6-7 digits).
	// Sales from Buff/CSF/DM/CSM/etc arrive at full precision (14-16 digits) —
	// for those the strict pass would have already fired; running fuzzy would only
	// raise the false-positive risk with no payoff. Threshold 8 is a comfortable
	// middle: TM rounding ≤7, "honest" floats ≥10.
	const fuzzyMaxSalePrecision = 8

	for _, sale := range sales {
		if matchedSaleIDs[sale.ID] || sale.FloatValue == nil {
			continue
		}
		if floatPrecision(*sale.FloatValue) > fuzzyMaxSalePrecision {
			continue // full-precision sale — no fuzzy needed (strict would have fired)
		}
		candidates := fuzzyByName[sale.ItemName]
		var hits []models.PurchaseRecord
		for _, p := range candidates {
			if fuzzyUsedID[p.ID] {
				continue
			}
			if !p.CreatedAt.Before(sale.CreatedAt) {
				continue
			}
			if !FloatsMatch(*p.FloatValue, *sale.FloatValue) {
				continue
			}
			hits = append(hits, p)
			if len(hits) > 1 {
				break // enough to know it's ambiguous
			}
		}
		if len(hits) != 1 {
			continue // 0 or ≥2 candidates — don't match
		}
		p := hits[0]
		fuzzyUsedID[p.ID] = true
		matchedSaleIDs[sale.ID] = true
		matched = append(matched, buildMatchedTrade(p, sale, f))
	}

	// === Pass 2: fallback FIFO by item_name for unmatched sales ===
	// Use ONLY purchases WITHOUT a float (so we don't steal a float purchase)

	noFloatPurchaseMap := make(map[string][]models.PurchaseRecord)
	for _, p := range purchases {
		if p.FloatValue == nil {
			noFloatPurchaseMap[p.ItemName] = append(noFloatPurchaseMap[p.ItemName], p)
		}
	}
	for key := range noFloatPurchaseMap {
		sort.Slice(noFloatPurchaseMap[key], func(i, j int) bool {
			return noFloatPurchaseMap[key][i].CreatedAt.Before(noFloatPurchaseMap[key][j].CreatedAt)
		})
	}
	noFloatPurchaseIdx := make(map[string]int)

	for _, sale := range sales {
		if matchedSaleIDs[sale.ID] {
			continue // already matched in pass 1
		}

		// A sale with a float comes from the float world (CSF/DM/BF).
		// If no exact float match was found in pass 1, don't match it to a null-float purchase.
		if sale.FloatValue != nil {
			continue
		}

		candidates := noFloatPurchaseMap[sale.ItemName]
		idx := noFloatPurchaseIdx[sale.ItemName]

		found := false
		var purchase models.PurchaseRecord
		for idx < len(candidates) {
			if candidates[idx].CreatedAt.Before(sale.CreatedAt) {
				purchase = candidates[idx]
				noFloatPurchaseIdx[sale.ItemName] = idx + 1
				found = true
				break
			}
			idx++
			noFloatPurchaseIdx[sale.ItemName] = idx
		}

		if !found {
			continue
		}

		matched = append(matched, buildMatchedTrade(purchase, sale, f))
	}

	// Sort: newest sales first
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].SaleDate.Equal(matched[j].SaleDate) {
			return matched[i].SaleID > matched[j].SaleID
		}
		return matched[i].SaleDate.After(matched[j].SaleDate)
	})

	return matched
}

// buildMatchedTrade assembles a MatchedTrade from a purchase and a sale
func buildMatchedTrade(purchase models.PurchaseRecord, sale models.SaleRecord, f *fees.Fees) models.MatchedTrade {
	daysHeld := int(sale.CreatedAt.Sub(purchase.CreatedAt).Hours() / 24)

	// LEGACY: old records without a Source default to CSF
	purchaseSource := purchase.Source
	if purchaseSource == "" {
		purchaseSource = "CSF"
	}
	saleSource := sale.Source
	if saleSource == "" {
		saleSource = "CSF"
	}

	// Net revenue after the per-user per-source fee. f.Apply is nil-safe → returns gross when nil.
	netSalePrice := f.Apply(saleSource, sale.Price)

	return models.MatchedTrade{
		PurchaseID:        purchase.ID,
		PurchaseDate:      purchase.CreatedAt,
		PurchasePrice:     purchase.Price,
		PurchaseAccountID: purchase.AccountID,
		SaleID:            sale.ID,
		SaleDate:          sale.CreatedAt,
		SalePrice:         sale.Price,
		SaleAccountID:     sale.AccountID,
		ItemName:          sale.ItemName,
		FloatValue:        sale.FloatValue,
		DaysHeld:          daysHeld,
		Profit:            netSalePrice - purchase.Price,
		PurchaseSource:    purchaseSource,
		SaleSource:        saleSource,
	}
}

// GetMatchedStats calculates stats from matched trades
func GetMatchedStats(matched []models.MatchedTrade) models.MatchedStats {
	if len(matched) == 0 {
		return models.MatchedStats{}
	}

	var stats models.MatchedStats
	stats.TotalMatched = len(matched)

	var totalProfit, totalDays, totalPurchased, totalSold int64

	for _, m := range matched {
		totalProfit += int64(m.Profit)
		totalDays += int64(m.DaysHeld)
		totalPurchased += int64(m.PurchasePrice)
		totalSold += int64(m.SalePrice)
	}

	stats.TotalProfit = int(totalProfit)
	stats.AverageProfit = float64(totalProfit) / float64(stats.TotalMatched) / 100.0
	stats.AverageDaysHeld = float64(totalDays) / float64(stats.TotalMatched)
	stats.TotalPurchased = int(totalPurchased)
	stats.TotalSold = int(totalSold)

	if totalPurchased > 0 {
		stats.ProfitPercentage = float64(totalProfit) / float64(totalPurchased) * 100.0
	}

	return stats
}

// CalculateSummary computes KPI metrics
func CalculateSummary(
	purchases []models.PurchaseRecord,
	sales []models.SaleRecord,
	from, to time.Time,
	accountID string,
	includeComparison bool,
	f *fees.Fees,
) *AnalyticsSummary {
	filteredSales := FilterSales(sales, from, to, accountID)
	filteredPurchases := FilterPurchasesByAccount(purchases, accountID)

	matched := MatchSalesWithPurchases(filteredSales, filteredPurchases, f)
	stats := GetMatchedStats(matched)

	winCount := 0
	for _, m := range matched {
		if m.Profit > 0 {
			winCount++
		}
	}
	winRate := 0.0
	if len(matched) > 0 {
		winRate = float64(winCount) / float64(len(matched)) * 100
	}

	periodPurchases := filterPurchases(purchases, from, to, accountID)

	// Strict: trades where both purchase and sale fall strictly within the period
	var strictTrades, strictProfit, strictInvested int
	if !from.IsZero() {
		for _, m := range matched {
			if !m.PurchaseDate.Before(from) && !m.PurchaseDate.After(to) {
				strictTrades++
				strictProfit += m.Profit
				strictInvested += m.PurchasePrice
			}
		}
	}

	summary := &AnalyticsSummary{
		TotalProfit:    stats.TotalProfit,
		ROI:            stats.ProfitPercentage,
		TradesCount:    stats.TotalMatched,
		AvgHoldDays:    stats.AverageDaysHeld,
		WinRate:        winRate,
		AvgProfit:      stats.AverageProfit,
		TotalPurchased: stats.TotalPurchased,
		TotalSold:      stats.TotalSold,
		UnmatchedBuys:  countUnmatchedPurchases(periodPurchases, sales, f),
		UnmatchedSales: len(filteredSales) - len(matched),
		StrictTrades:   strictTrades,
		StrictProfit:   strictProfit,
		StrictInvested: strictInvested,
	}

	if includeComparison && !from.IsZero() {
		prevSales := filterSalesPrevPeriod(sales, from, to, accountID)
		prevMatched := MatchSalesWithPurchases(prevSales, filteredPurchases, f)
		prevStats := GetMatchedStats(prevMatched)

		summary.Comparison = &SummaryComparison{
			ProfitChange:      stats.TotalProfit - prevStats.TotalProfit,
			ROIChange:         stats.ProfitPercentage - prevStats.ProfitPercentage,
			TradesCountChange: stats.TotalMatched - prevStats.TotalMatched,
			AvgHoldChange:     stats.AverageDaysHeld - prevStats.AverageDaysHeld,
		}
	}

	return summary
}

// CalculateProfitChart builds profit chart data
func CalculateProfitChart(
	purchases []models.PurchaseRecord,
	sales []models.SaleRecord,
	from, to time.Time,
	granularity string,
	accountID string,
	f *fees.Fees,
) *ProfitChartData {
	filteredSales := FilterSales(sales, from, to, accountID)
	filteredPurchases := FilterPurchasesByAccount(purchases, accountID)

	matched := MatchSalesWithPurchases(filteredSales, filteredPurchases, f)

	var buckets map[string]float64

	if granularity == "weekly" {
		buckets = groupByWeek(matched)
	} else {
		buckets = groupByDay(matched)
	}

	labels, data := bucketsToArrays(buckets, from, to, granularity)

	return &ProfitChartData{
		Labels: labels,
		Data:   data,
	}
}

// CalculateTopItems returns top items by profit
func CalculateTopItems(
	purchases []models.PurchaseRecord,
	sales []models.SaleRecord,
	from, to time.Time,
	accountID string,
	limit int,
	sortBy string,
	f *fees.Fees,
) []TopItemStats {
	filteredSales := FilterSales(sales, from, to, accountID)
	filteredPurchases := FilterPurchasesByAccount(purchases, accountID)

	matched := MatchSalesWithPurchases(filteredSales, filteredPurchases, f)

	type itemData struct {
		stats           *TopItemStats
		purchaseSources map[string]bool
		saleSources     map[string]bool
	}
	itemMap := make(map[string]*itemData)
	for _, m := range matched {
		data, exists := itemMap[m.ItemName]
		if !exists {
			data = &itemData{
				stats:           &TopItemStats{ItemName: m.ItemName},
				purchaseSources: make(map[string]bool),
				saleSources:     make(map[string]bool),
			}
			itemMap[m.ItemName] = data
		}
		data.stats.TotalProfit += m.Profit
		data.stats.TradeCount++
		data.stats.AvgHoldDays += float64(m.DaysHeld)
		if m.Profit > 0 {
			data.stats.WinRate++
		}
		if m.PurchaseSource != "" {
			data.purchaseSources[m.PurchaseSource] = true
		}
		if m.SaleSource != "" {
			data.saleSources[m.SaleSource] = true
		}
	}

	items := make([]TopItemStats, 0, len(itemMap))
	for _, data := range itemMap {
		if data.stats.TradeCount > 0 {
			data.stats.AvgProfit = float64(data.stats.TotalProfit) / float64(data.stats.TradeCount) / 100.0
			data.stats.AvgHoldDays = data.stats.AvgHoldDays / float64(data.stats.TradeCount)
			data.stats.WinRate = data.stats.WinRate / float64(data.stats.TradeCount) * 100
		}
		for src := range data.purchaseSources {
			data.stats.PurchaseSources = append(data.stats.PurchaseSources, src)
		}
		for src := range data.saleSources {
			data.stats.SaleSources = append(data.stats.SaleSources, src)
		}
		items = append(items, *data.stats)
	}

	switch sortBy {
	case "count":
		sort.Slice(items, func(i, j int) bool {
			return items[i].TradeCount > items[j].TradeCount
		})
	case "avg_profit":
		sort.Slice(items, func(i, j int) bool {
			return items[i].AvgProfit > items[j].AvgProfit
		})
	default:
		sort.Slice(items, func(i, j int) bool {
			return items[i].TotalProfit > items[j].TotalProfit
		})
	}

	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}

	return items
}

// CalculateWorstItems returns items with lowest profit
func CalculateWorstItems(
	purchases []models.PurchaseRecord,
	sales []models.SaleRecord,
	from, to time.Time,
	accountID string,
	limit int,
	f *fees.Fees,
) []TopItemStats {
	filteredSales := FilterSales(sales, from, to, accountID)
	filteredPurchases := FilterPurchasesByAccount(purchases, accountID)

	matched := MatchSalesWithPurchases(filteredSales, filteredPurchases, f)

	type itemData struct {
		stats           *TopItemStats
		purchaseSources map[string]bool
		saleSources     map[string]bool
	}
	itemMap := make(map[string]*itemData)
	for _, m := range matched {
		data, exists := itemMap[m.ItemName]
		if !exists {
			data = &itemData{
				stats:           &TopItemStats{ItemName: m.ItemName},
				purchaseSources: make(map[string]bool),
				saleSources:     make(map[string]bool),
			}
			itemMap[m.ItemName] = data
		}
		data.stats.TotalProfit += m.Profit
		data.stats.TradeCount++
		data.stats.AvgHoldDays += float64(m.DaysHeld)
		if m.Profit > 0 {
			data.stats.WinRate++
		}
		if m.PurchaseSource != "" {
			data.purchaseSources[m.PurchaseSource] = true
		}
		if m.SaleSource != "" {
			data.saleSources[m.SaleSource] = true
		}
	}

	items := make([]TopItemStats, 0, len(itemMap))
	for _, data := range itemMap {
		if data.stats.TradeCount > 0 {
			data.stats.AvgProfit = float64(data.stats.TotalProfit) / float64(data.stats.TradeCount) / 100.0
			data.stats.AvgHoldDays = data.stats.AvgHoldDays / float64(data.stats.TradeCount)
			data.stats.WinRate = data.stats.WinRate / float64(data.stats.TradeCount) * 100
		}
		for src := range data.purchaseSources {
			data.stats.PurchaseSources = append(data.stats.PurchaseSources, src)
		}
		for src := range data.saleSources {
			data.stats.SaleSources = append(data.stats.SaleSources, src)
		}
		items = append(items, *data.stats)
	}

	sort.Slice(items, func(i, j int) bool {
		return items[i].TotalProfit < items[j].TotalProfit
	})

	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}

	return items
}

// CalculateByAccount returns stats grouped by account
func CalculateByAccount(
	purchases []models.PurchaseRecord,
	sales []models.SaleRecord,
	from, to time.Time,
	accountNames map[string]string,
	f *fees.Fees,
) []AccountAnalytics {
	filteredSales := FilterSales(sales, from, to, "")
	matched := MatchSalesWithPurchases(filteredSales, purchases, f)

	accountMap := make(map[string]*AccountAnalytics)
	purchaseSumByAccount := make(map[string]int)

	for _, m := range matched {
		accID := m.SaleAccountID
		if accID == "" {
			accID = m.PurchaseAccountID
		}
		if accID == "" {
			continue
		}

		acc, exists := accountMap[accID]
		if !exists {
			accName := accountNames[accID]
			if accName == "" {
				accName = accID
			}
			acc = &AccountAnalytics{
				AccountID:   accID,
				AccountName: accName,
			}
			accountMap[accID] = acc
		}
		acc.TotalProfit += m.Profit
		acc.TradeCount++
		purchaseSumByAccount[accID] += m.PurchasePrice
	}

	accounts := make([]AccountAnalytics, 0, len(accountMap))
	for accID, acc := range accountMap {
		if acc.TradeCount > 0 {
			acc.AvgProfit = float64(acc.TotalProfit) / float64(acc.TradeCount) / 100.0
			if purchaseSumByAccount[accID] > 0 {
				acc.ROI = float64(acc.TotalProfit) / float64(purchaseSumByAccount[accID]) * 100
			}
		}
		accounts = append(accounts, *acc)
	}

	sort.Slice(accounts, func(i, j int) bool {
		return accounts[i].TotalProfit > accounts[j].TotalProfit
	})

	return accounts
}

// GetMatchedTrades returns matched trades with filtering
func GetMatchedTrades(
	purchases []models.PurchaseRecord,
	sales []models.SaleRecord,
	from, to time.Time,
	accountID string,
	limit int,
	f *fees.Fees,
) []models.MatchedTrade {
	filteredSales := FilterSales(sales, from, to, "")
	matched := MatchSalesWithPurchases(filteredSales, purchases, f)

	if accountID != "" {
		filtered := make([]models.MatchedTrade, 0)
		for _, m := range matched {
			effectiveAccountID := m.SaleAccountID
			if effectiveAccountID == "" {
				effectiveAccountID = m.PurchaseAccountID
			}
			if effectiveAccountID == accountID {
				filtered = append(filtered, m)
			}
		}
		matched = filtered
	}

	if limit > 0 && len(matched) > limit {
		matched = matched[:limit]
	}

	return matched
}

// === Helper functions ===

func FilterPurchasesByAccount(purchases []models.PurchaseRecord, accountID string) []models.PurchaseRecord {
	if accountID == "" {
		return purchases
	}
	result := make([]models.PurchaseRecord, 0)
	for _, p := range purchases {
		if p.AccountID == accountID {
			result = append(result, p)
		}
	}
	return result
}

func filterPurchases(purchases []models.PurchaseRecord, from, to time.Time, accountID string) []models.PurchaseRecord {
	result := make([]models.PurchaseRecord, 0)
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
		result = append(result, p)
	}
	return result
}

func FilterSales(sales []models.SaleRecord, from, to time.Time, accountID string) []models.SaleRecord {
	result := make([]models.SaleRecord, 0)
	for _, s := range sales {
		// Exclude invalid sales (failed, cancelled, refunded)
		switch s.State {
		case "failed", "cancelled", "refunded":
			continue
		}
		if !from.IsZero() && s.CreatedAt.Before(from) {
			continue
		}
		if !to.IsZero() && s.CreatedAt.After(to) {
			continue
		}
		if accountID != "" && s.AccountID != accountID {
			continue
		}
		result = append(result, s)
	}
	return result
}

func filterSalesPrevPeriod(sales []models.SaleRecord, from, to time.Time, accountID string) []models.SaleRecord {
	duration := to.Sub(from)
	prevFrom := from.Add(-duration)
	prevTo := from

	result := make([]models.SaleRecord, 0)
	for _, s := range sales {
		switch s.State {
		case "failed", "cancelled", "refunded":
			continue
		}
		if s.CreatedAt.Before(prevFrom) || s.CreatedAt.After(prevTo) {
			continue
		}
		if accountID != "" && s.AccountID != accountID {
			continue
		}
		result = append(result, s)
	}
	return result
}

func countUnmatchedPurchases(periodPurchases []models.PurchaseRecord, allSales []models.SaleRecord, f *fees.Fees) int {
	matched := MatchSalesWithPurchases(allSales, periodPurchases, f)
	matchedIDs := make(map[string]bool)
	for _, m := range matched {
		matchedIDs[m.PurchaseID] = true
	}

	count := 0
	for _, p := range periodPurchases {
		if !matchedIDs[p.ID] {
			count++
		}
	}
	return count
}

func groupByDay(matched []models.MatchedTrade) map[string]float64 {
	buckets := make(map[string]float64)
	for _, m := range matched {
		key := m.SaleDate.Format("2006-01-02")
		buckets[key] += float64(m.Profit) / 100.0
	}
	return buckets
}

func toMonday(t time.Time) time.Time {
	weekday := int(t.Weekday())
	if weekday == 0 {
		weekday = 7
	}
	return time.Date(t.Year(), t.Month(), t.Day()-(weekday-1), 0, 0, 0, 0, time.UTC)
}

func groupByWeek(matched []models.MatchedTrade) map[string]float64 {
	buckets := make(map[string]float64)
	for _, m := range matched {
		key := toMonday(m.SaleDate).Format("2006-01-02")
		buckets[key] += float64(m.Profit) / 100.0
	}
	return buckets
}

// CalculatePurchasesChart builds purchases spending chart data
func CalculatePurchasesChart(
	purchases []models.PurchaseRecord,
	from, to time.Time,
	granularity string,
	accountID string,
) *ProfitChartData {
	filteredPurchases := filterPurchases(purchases, from, to, accountID)

	var buckets map[string]float64

	if granularity == "weekly" {
		buckets = groupPurchasesByWeek(filteredPurchases)
	} else {
		buckets = groupPurchasesByDay(filteredPurchases)
	}

	labels, data := bucketsToArrays(buckets, from, to, granularity)

	return &ProfitChartData{
		Labels: labels,
		Data:   data,
	}
}

func groupPurchasesByDay(purchases []models.PurchaseRecord) map[string]float64 {
	buckets := make(map[string]float64)
	for _, p := range purchases {
		key := p.CreatedAt.Format("2006-01-02")
		buckets[key] += float64(p.Price) / 100.0
	}
	return buckets
}

func groupPurchasesByWeek(purchases []models.PurchaseRecord) map[string]float64 {
	buckets := make(map[string]float64)
	for _, p := range purchases {
		key := toMonday(p.CreatedAt).Format("2006-01-02")
		buckets[key] += float64(p.Price) / 100.0
	}
	return buckets
}

func bucketsToArrays(buckets map[string]float64, from, to time.Time, granularity string) ([]string, []float64) {
	var labels []string
	var data []float64

	numDays := int(math.Ceil(to.Sub(from).Hours() / 24))
	numDays = max(numDays, 1)

	numPoints := numDays
	if granularity == "weekly" {
		numPoints = (numDays + 6) / 7
	}
	numPoints = min(numPoints, 90)

	step := 1
	if granularity == "weekly" {
		step = 7
	}

	for i := 0; i < numPoints; i++ {
		date := from.AddDate(0, 0, i*step)
		if granularity == "weekly" {
			date = toMonday(date)
		}
		key := date.Format("2006-01-02")

		labels = append(labels, key)
		data = append(data, buckets[key])
	}

	return labels, data
}

// CalculatePurchaseTrendChart computes purchases/day and projected profit over the period
func CalculatePurchaseTrendChart(
	purchases []models.PurchaseRecord,
	sales []models.SaleRecord,
	from, to time.Time,
	accountID string,
	f *fees.Fees,
) *PurchaseTrendData {
	filtered := filterPurchases(purchases, from, to, accountID)

	// Build a map of average sale prices for the forecast
	avgPriceMap := buildAvgSalePriceMap(purchases, sales, f)

	// Exclude already-sold items from the predict calculation (as in CalculateForecast)
	soldKeys := GetSoldKeys(sales)

	// Group by day
	type dayBucket struct {
		count  int
		spent  float64
		profit float64
	}
	buckets := make(map[string]*dayBucket)

	for _, p := range filtered {
		key := p.CreatedAt.Format("2006-01-02")
		b, ok := buckets[key]
		if !ok {
			b = &dayBucket{}
			buckets[key] = b
		}
		b.count++
		b.spent += float64(p.Price) / 100.0

		// Projected profit (only for unsold items)
		var predictedSalePrice int
		found := false

		// Skip already-sold items — they need no predict
		if p.FloatValue != nil {
			exactKey := fmt.Sprintf("%s_%.14f", p.ItemName, *p.FloatValue)
			if soldKeys[exactKey] {
				continue
			}
		}

		// Forecast from sales history (historical median mode)
		if p.FloatValue != nil {
			rangeKey := makeKey(p.ItemName, *p.FloatValue)
			if data, ok := avgPriceMap[rangeKey]; ok && len(data.prices) > 0 {
				predictedSalePrice = getWeightedMedian(data.prices)
				found = true
			}
			// Fallback: take data from a worse float range
			if !found {
				for _, fallbackRange := range getFallbackRanges(*p.FloatValue) {
					fbKey := p.ItemName + "_" + fallbackRange
					if fbData, ok := avgPriceMap[fbKey]; ok && len(fbData.prices) > 0 {
						predictedSalePrice = getWeightedMedian(fbData.prices)
						found = true
						break
					}
				}
			}
		}

		if found {
			profit := float64(predictedSalePrice-p.Price) / 100.0
			b.profit += profit
		}
	}

	// Collect into per-day arrays
	numDays := int(math.Ceil(to.Sub(from).Hours() / 24))
	numDays = max(numDays, 1)
	numDays = min(numDays, 90)

	labels := make([]string, 0, numDays)
	counts := make([]int, 0, numDays)
	spent := make([]float64, 0, numDays)
	profit := make([]float64, 0, numDays)

	for i := 0; i < numDays; i++ {
		date := from.AddDate(0, 0, i)
		key := date.Format("2006-01-02")
		labels = append(labels, key)

		if b, ok := buckets[key]; ok {
			counts = append(counts, b.count)
			spent = append(spent, math.Round(b.spent*100)/100)
			profit = append(profit, math.Round(b.profit*100)/100)
		} else {
			counts = append(counts, 0)
			spent = append(spent, 0)
			profit = append(profit, 0)
		}
	}

	return &PurchaseTrendData{
		Labels: labels,
		Counts: counts,
		Spent:  spent,
		Profit: profit,
	}
}

// FloatsMatch — fuzzy paintwear comparison that accounts for differing source precision.
//
// Context: gifts.tm (CGM) rounds paintwear to 6-7 digits ("0.374409"), while
// Buff/CSF/DM store 14-16 digits ("0.3744093179702759"). The same physical skin
// yields different keys under an exact %.14f match and won't unify.
//
// Algorithm: precision = digits-after-dot in FormatFloat(-1) → minPrec of the two
// (with a floor of 4 so 0.5 doesn't match 0.500001) → tolerance = 0.5 / 10^minPrec
// (half the rounding step). Match if |a-b| < tolerance.
//
// Examples:
//
//	0.374409 vs 0.3744093179702759 → minPrec=6, tol=5e-7, |Δ|=0.00000031 → match
//	0.374409 vs 0.374508          → minPrec=6, tol=5e-7, |Δ|=0.0001 → no
//	0.5 vs 0.500001                → floor minPrec=4, tol=5e-5, |Δ|=1e-6 → match
//	                                  (defensible: both in the .5xxx range)
func FloatsMatch(a, b float64) bool {
	if a == b {
		return true
	}
	pa := floatPrecision(a)
	pb := floatPrecision(b)
	minPrec := pa
	minPrec = min(pb, minPrec)
	minPrec = max(minPrec, 4)
	tolerance := 0.5 / math.Pow10(minPrec)
	return math.Abs(a-b) < tolerance
}

// floatPrecision — number of significant digits after the dot in the default FormatFloat(-1).
// Shortest representation: round-tripping through float64 yields the same bits.
// For truncated values (0.374409) returns 6, for a full WS capture (0.3744093179702759) returns 16.
func floatPrecision(f float64) int {
	s := strconv.FormatFloat(f, 'f', -1, 64)
	dot := strings.IndexByte(s, '.')
	if dot < 0 {
		return 0
	}
	return len(s) - dot - 1
}
