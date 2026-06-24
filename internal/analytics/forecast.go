package analytics

import (
	"fmt"
	"math"
	"sort"
	"time"

	"gws-prod/internal/fees"
	"gws-prod/internal/models"
)

// ForecastItem — forecast for a single unsold item
type ForecastItem struct {
	ItemName         string    `json:"item_name"`
	FloatValue       float64   `json:"float_value"`
	FloatRange       string    `json:"float_range"`
	PurchasePrice    int       `json:"purchase_price"`
	PurchaseDate     time.Time `json:"purchase_date"`
	DaysHeld         int       `json:"days_held"`
	AvgDaysToSell    int       `json:"avg_days_to_sell"`
	AvgSalePrice     int       `json:"avg_sale_price"`
	UnrealizedProfit int       `json:"unrealized_profit"`
	HistoricalSales  int       `json:"historical_sales"`
	AccountID        string    `json:"account_id"`
	AccountName      string    `json:"account_name"`
}

// ForecastSummary — overall forecast
type ForecastSummary struct {
	TotalUnsold         int     `json:"total_unsold"`
	WithForecast        int     `json:"with_forecast"`
	WithoutHistory      int     `json:"without_history"`
	TotalInvested       int     `json:"total_invested"`
	TotalUnsoldInvested int     `json:"total_unsold_invested"`
	TotalExpectedSale   int     `json:"total_expected_sale"`
	UnrealizedProfit    int     `json:"unrealized_profit"`
	AvgDaysHeld         float64 `json:"avg_days_held"`
}

// ForecastResult — the complete forecast result
type ForecastResult struct {
	Summary ForecastSummary `json:"summary"`
	Items   []ForecastItem  `json:"items"`
}

type avgPriceData struct {
	prices   []timedPrice // sale prices with dates (for the weighted median)
	daysHeld []int
}

// PredictData holds the data used to predict profit
type PredictData struct {
	AvgSalePrice int `json:"avg_sale_price"`
	SalesCount   int `json:"sales_count"`
}

func getFloatRange(f float64) string {
	if f >= 0.01 {
		min := math.Floor(f*100) / 100
		max := min + 0.01
		return fmt.Sprintf("%.2f-%.2f", min, max)
	}
	if f >= 0.001 {
		return "0.00x"
	}
	if f >= 0.0001 {
		return "0.000x"
	}
	if f >= 0.00001 {
		return "0.0000x"
	}
	return "0.00000x"
}

func makeKey(itemName string, floatValue float64) string {
	return itemName + "_" + getFloatRange(floatValue)
}

// getFallbackRanges returns fallback float ranges (only toward worse float)
// For example 0.000x → ["0.00x", "0.01-0.02"]
// For 0.03-0.04 → ["0.04-0.05", "0.05-0.06", "0.06-0.07"]
// At most 3 fallbacks, without crossing the wear category boundary
func getFallbackRanges(floatValue float64) []string {
	if floatValue < 0.00001 {
		return []string{"0.0000x", "0.000x", "0.00x"}
	}
	if floatValue < 0.0001 {
		return []string{"0.000x", "0.00x"}
	}
	if floatValue < 0.001 {
		return []string{"0.00x"}
	}
	if floatValue < 0.01 {
		return []string{"0.01-0.02"}
	}

	// For normal floats — take the next 3 ranges within the wear category
	wearMax := 1.0
	if floatValue < 0.07 {
		wearMax = 0.07
	} else if floatValue < 0.15 {
		wearMax = 0.15
	} else if floatValue < 0.38 {
		wearMax = 0.38
	} else if floatValue < 0.45 {
		wearMax = 0.45
	}

	min := math.Floor(floatValue*100)/100 + 0.01
	var ranges []string
	for i := 0; i < 3 && min < wearMax; i++ {
		max := min + 0.01
		ranges = append(ranges, fmt.Sprintf("%.2f-%.2f", min, max))
		min += 0.01
	}
	return ranges
}

// --- Weighted median with exponential decay ---

const (
	PRICE_HALF_LIFE_DAYS = 14 // Weight half-life: 2 weeks
	PRICE_MAX_AGE_DAYS   = 60 // Sales older than 60 days are discarded
)

// timedPrice — a sale price with its date (for the weighted median)
type timedPrice struct {
	price  int
	soldAt time.Time
}

// getWeightedMedian computes the weighted median of prices.
// Weight = exp(-ln(2) / HALF_LIFE * days_ago). Sales older than MAX_AGE are discarded.
// If filtering leaves no data — fall back to the plain median of all prices.
func getWeightedMedian(prices []timedPrice) int {
	if len(prices) == 0 {
		return 0
	}

	now := time.Now()
	lambda := math.Ln2 / float64(PRICE_HALF_LIFE_DAYS)

	// Filter by age and compute weights
	type weightedPrice struct {
		price  int
		weight float64
	}
	var weighted []weightedPrice
	var allPrices []int // fallback if everything is filtered out

	for _, tp := range prices {
		allPrices = append(allPrices, tp.price)

		daysAgo := now.Sub(tp.soldAt).Hours() / 24
		if daysAgo > PRICE_MAX_AGE_DAYS {
			continue
		}
		daysAgo = max(daysAgo, 0)

		w := math.Exp(-lambda * daysAgo)
		weighted = append(weighted, weightedPrice{price: tp.price, weight: w})
	}

	// Fallback: if every sale is older than 60 days — plain median
	if len(weighted) == 0 {
		return getMedian(allPrices)
	}

	// Sort by price
	sort.Slice(weighted, func(i, j int) bool {
		return weighted[i].price < weighted[j].price
	})

	// Sum the total weight
	totalWeight := 0.0
	for _, wp := range weighted {
		totalWeight += wp.weight
	}

	// Find the weighted median: the price at which cumulative weight reaches >= 50%
	halfWeight := totalWeight / 2
	cumWeight := 0.0
	for _, wp := range weighted {
		cumWeight += wp.weight
		if cumWeight >= halfWeight {
			return wp.price
		}
	}

	return weighted[len(weighted)-1].price
}

func getUnsoldPurchases(purchases []models.PurchaseRecord, sales []models.SaleRecord) []models.PurchaseRecord {
	soldKeys := make(map[string]bool)
	for _, sale := range sales {
		if sale.FloatValue != nil {
			key := fmt.Sprintf("%s_%.14f", sale.ItemName, *sale.FloatValue)
			soldKeys[key] = true
		}
	}

	var unsold []models.PurchaseRecord
	for _, p := range purchases {
		if p.FloatValue != nil {
			key := fmt.Sprintf("%s_%.14f", p.ItemName, *p.FloatValue)
			if !soldKeys[key] {
				unsold = append(unsold, p)
			}
		}
	}
	return unsold
}

func buildAvgSalePriceMap(purchases []models.PurchaseRecord, sales []models.SaleRecord, f *fees.Fees) map[string]avgPriceData {
	priceMap := make(map[string]avgPriceData)

	purchaseMap := make(map[string]models.PurchaseRecord)
	for _, p := range purchases {
		if p.FloatValue != nil {
			key := fmt.Sprintf("%s_%.14f", p.ItemName, *p.FloatValue)
			if existing, exists := purchaseMap[key]; !exists || p.CreatedAt.Before(existing.CreatedAt) {
				purchaseMap[key] = p
			}
		}
	}

	for _, s := range sales {
		if s.FloatValue == nil {
			continue
		}

		rangeKey := makeKey(s.ItemName, *s.FloatValue)
		exactKey := fmt.Sprintf("%s_%.14f", s.ItemName, *s.FloatValue)

		// Net price after the per-user per-source fee. nil-safe.
		netPrice := f.Apply(s.Source, s.Price)

		data := priceMap[rangeKey]
		data.prices = append(data.prices, timedPrice{price: netPrice, soldAt: s.CreatedAt})

		if purchase, found := purchaseMap[exactKey]; found && s.CreatedAt.After(purchase.CreatedAt) {
			daysHeld := int(s.CreatedAt.Sub(purchase.CreatedAt).Hours() / 24)
			data.daysHeld = append(data.daysHeld, daysHeld)
		}

		priceMap[rangeKey] = data
	}

	return priceMap
}

func getMedian(prices []int) int {
	n := len(prices)
	if n == 0 {
		return 0
	}
	sort.Ints(prices)
	if n%2 == 1 {
		return prices[n/2]
	}
	return (prices[n/2-1] + prices[n/2]) / 2
}

// GetPredictMap returns a predict map keyed by item_name + float_range
func GetPredictMap(sales []models.SaleRecord) map[string]PredictData {
	result := make(map[string]PredictData)

	pricesByKey := make(map[string][]timedPrice)

	for _, s := range sales {
		if s.FloatValue == nil {
			continue
		}
		key := makeKey(s.ItemName, *s.FloatValue)
		pricesByKey[key] = append(pricesByKey[key], timedPrice{price: s.Price, soldAt: s.CreatedAt})
	}

	for key, prices := range pricesByKey {
		if len(prices) > 0 {
			result[key] = PredictData{
				AvgSalePrice: getWeightedMedian(prices),
				SalesCount:   len(prices),
			}
		}
	}

	return result
}

// GetPredictMapNet — same as GetPredictMap, but applies the per-source fee
// to each sale BEFORE computing the median. The returned AvgSalePrice is net.
// Used where an honest profit prediction is needed (for example, purchases-list).
func GetPredictMapNet(sales []models.SaleRecord, f *fees.Fees) map[string]PredictData {
	result := make(map[string]PredictData)

	pricesByKey := make(map[string][]timedPrice)
	for _, s := range sales {
		if s.FloatValue == nil {
			continue
		}
		key := makeKey(s.ItemName, *s.FloatValue)
		netPrice := f.Apply(s.Source, s.Price)
		pricesByKey[key] = append(pricesByKey[key], timedPrice{price: netPrice, soldAt: s.CreatedAt})
	}

	for key, prices := range pricesByKey {
		if len(prices) > 0 {
			result[key] = PredictData{
				AvgSalePrice: getWeightedMedian(prices),
				SalesCount:   len(prices),
			}
		}
	}
	return result
}

// MakePredictKey builds a key for the predict map
func MakePredictKey(itemName string, floatValue float64) string {
	return makeKey(itemName, floatValue)
}

// GetSoldKeys returns the set of sold purchases keyed by exact float
func GetSoldKeys(sales []models.SaleRecord) map[string]bool {
	soldKeys := make(map[string]bool)
	for _, sale := range sales {
		if sale.FloatValue != nil {
			key := fmt.Sprintf("%s_%.14f", sale.ItemName, *sale.FloatValue)
			soldKeys[key] = true
		}
	}
	return soldKeys
}

// MakeExactKey builds an exact key for matching
func MakeExactKey(itemName string, floatValue float64) string {
	return fmt.Sprintf("%s_%.14f", itemName, floatValue)
}

// CalculateForecast computes the profit forecast from unsold items
func CalculateForecast(purchases []models.PurchaseRecord, sales []models.SaleRecord, f *fees.Fees) *ForecastResult {
	unsold := getUnsoldPurchases(purchases, sales)
	avgPriceMap := buildAvgSalePriceMap(purchases, sales, f)

	totalUnsoldInvested := 0
	for _, p := range unsold {
		totalUnsoldInvested += p.Price
	}

	now := time.Now()
	var items []ForecastItem
	var withForecast, withoutHistory int
	var totalInvested, totalExpectedSale, totalUnrealizedProfit int
	var totalHistoricalDays, historicalDaysCount int

	for _, p := range unsold {
		if p.FloatValue == nil {
			withoutHistory++
			continue
		}

		key := makeKey(p.ItemName, *p.FloatValue)
		priceData, hasHistory := avgPriceMap[key]

		// Fallback: if there's no data for the exact range, take the next one (worse float)
		if !hasHistory || len(priceData.prices) == 0 {
			for _, fallbackRange := range getFallbackRanges(*p.FloatValue) {
				fallbackKey := p.ItemName + "_" + fallbackRange
				if fbData, ok := avgPriceMap[fallbackKey]; ok && len(fbData.prices) > 0 {
					priceData = fbData
					hasHistory = true
					break
				}
			}
		}

		daysHeld := int(now.Sub(p.CreatedAt).Hours() / 24)

		if !hasHistory || len(priceData.prices) == 0 {
			withoutHistory++
			items = append(items, ForecastItem{
				ItemName:      p.ItemName,
				FloatValue:    *p.FloatValue,
				FloatRange:    getFloatRange(*p.FloatValue),
				PurchasePrice: p.Price,
				PurchaseDate:  p.CreatedAt,
				DaysHeld:      daysHeld,
				AccountID:     p.AccountID,
				AccountName:   p.AccountName,
			})
			continue
		}

		medianSalePrice := getWeightedMedian(priceData.prices)
		unrealizedProfit := medianSalePrice - p.Price

		medianDaysToSell := 0
		if len(priceData.daysHeld) > 0 {
			medianDaysToSell = getMedian(priceData.daysHeld)
			for _, d := range priceData.daysHeld {
				totalHistoricalDays += d
			}
			historicalDaysCount += len(priceData.daysHeld)
		}

		items = append(items, ForecastItem{
			ItemName:         p.ItemName,
			FloatValue:       *p.FloatValue,
			FloatRange:       getFloatRange(*p.FloatValue),
			PurchasePrice:    p.Price,
			PurchaseDate:     p.CreatedAt,
			DaysHeld:         daysHeld,
			AvgDaysToSell:    medianDaysToSell,
			AvgSalePrice:     medianSalePrice,
			UnrealizedProfit: unrealizedProfit,
			HistoricalSales:  len(priceData.prices),
			AccountID:        p.AccountID,
			AccountName:      p.AccountName,
		})

		withForecast++
		totalInvested += p.Price
		totalExpectedSale += medianSalePrice
		totalUnrealizedProfit += unrealizedProfit
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].ItemName != items[j].ItemName {
			return items[i].ItemName < items[j].ItemName
		}
		return items[i].FloatValue < items[j].FloatValue
	})

	avgDaysHeld := 0.0
	if historicalDaysCount > 0 {
		avgDaysHeld = float64(totalHistoricalDays) / float64(historicalDaysCount)
	}

	return &ForecastResult{
		Summary: ForecastSummary{
			TotalUnsold:         len(unsold),
			WithForecast:        withForecast,
			WithoutHistory:      withoutHistory,
			TotalInvested:       totalInvested,
			TotalUnsoldInvested: totalUnsoldInvested,
			TotalExpectedSale:   totalExpectedSale,
			UnrealizedProfit:    totalUnrealizedProfit,
			AvgDaysHeld:         avgDaysHeld,
		},
		Items: items,
	}
}

// ==================== Forecast Chart ====================

// ForecastChartSummary — forecast chart statistics
type ForecastChartSummary struct {
	TotalPurchased   int `json:"total_purchased"`
	AlreadySold      int `json:"already_sold"`
	RealizedProfit   int `json:"realized_profit"`
	PendingSale      int `json:"pending_sale"`
	ForecastedProfit int `json:"forecasted_profit"`
	NoHistory        int `json:"no_history"`
}

// ForecastChartData — data for the profit forecast chart
type ForecastChartData struct {
	Labels     []string             `json:"labels"`
	Realized   []float64            `json:"realized"`
	Forecast   []float64            `json:"forecast"`
	TodayIndex int                  `json:"today_index"`
	Summary    ForecastChartSummary `json:"summary"`
}

// CalculateForecastChart builds the profit forecast chart.
//
// Two-cohort logic:
//   - Previous period [from - period_len, from]: purchases whose sales land in [from, to]
//   - Current period [from, to]: purchases whose sales land in [to, to + period_len]
//
// The chart spans [from, to + period_len] (2x the period length).
// Two cumulative lines:
//   - Forecast (upper) = expected profit (realized + unrealized)
//   - Realized (lower) = actually realized profit
//
// Realized gradually catches up to Forecast as real sales come in.
func CalculateForecastChart(
	purchases []models.PurchaseRecord,
	sales []models.SaleRecord,
	from, to time.Time,
	accountID string,
	f *fees.Fees,
) *ForecastChartData {
	// 1. Determine the period length and chart bounds
	periodLen := to.Sub(from)
	if periodLen < 24*time.Hour {
		periodLen = 24 * time.Hour
	}
	periodDays := int(math.Ceil(periodLen.Hours() / 24))

	// The chart extends forward by 2x the period to show when items will sell
	chartEnd := to.Add(periodLen * 2)

	// Cap to a reasonable range (max 120 chart days)
	maxDays := 120
	totalDays := int(math.Ceil(chartEnd.Sub(from).Hours() / 24))
	if totalDays > maxDays {
		chartEnd = from.AddDate(0, 0, maxDays)
		totalDays = maxDays
	}

	// 2. Purchases ONLY within the selected period (no lookback — numbers match the KPIs)
	allPurchases := FilterPurchasesByAccount(purchases, accountID)
	currPurchases := filterPurchases(purchases, from, to, accountID)
	cohortPurchases := currPurchases

	if len(cohortPurchases) == 0 {
		return &ForecastChartData{}
	}

	// 3. Find matched trades to identify what's sold
	matched := MatchSalesWithPurchases(sales, allPurchases, f)
	matchedByPurchaseID := make(map[string]models.MatchedTrade)
	for _, m := range matched {
		matchedByPurchaseID[m.PurchaseID] = m
	}

	// 4. Map of average prices and days-to-sell
	avgPriceMap := buildAvgSalePriceMap(allPurchases, sales, f)

	// 5. Current date
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	// 6. Categorize each purchase
	type profitEvent struct {
		date   time.Time
		profit float64
	}

	var realizedEvents []profitEvent // actual sales
	var forecastEvents []profitEvent // all events (realized + forecast)

	var summary ForecastChartSummary
	summary.TotalPurchased = len(currPurchases) // summary covers the current period only

	// chartStartDate — used to clamp forecast events to the chart start
	chartStartDate := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)

	for _, p := range cohortPurchases {
		// Determine the predicted sell date for the Expected line (for every purchase)
		var predictedDate time.Time
		var predictedProfit float64
		var predictedProfitCents int
		hasPrediction := false

		if p.FloatValue != nil {
			// Historical median of sales
			key := makeKey(p.ItemName, *p.FloatValue)
			priceData, hasHistory := avgPriceMap[key]
			if hasHistory && len(priceData.prices) > 0 {
				medianSalePrice := getWeightedMedian(priceData.prices)
				predictedProfitCents = medianSalePrice - p.Price
				predictedProfit = float64(predictedProfitCents) / 100.0

				medianDaysToSell := periodDays
				if len(priceData.daysHeld) > 0 {
					medianDaysToSell = getMedian(priceData.daysHeld)
				}
				predictedDate = p.CreatedAt.AddDate(0, 0, medianDaysToSell)
				hasPrediction = true
			}
		}

		// Check whether it's sold
		if trade, found := matchedByPurchaseID[p.ID]; found {
			saleDate := trade.SaleDate
			realProfit := float64(trade.Profit) / 100.0

			// Realized: only actual sales within [from, chartEnd]
			if !saleDate.Before(chartStartDate) && !saleDate.After(chartEnd) {
				realizedEvents = append(realizedEvents, profitEvent{date: saleDate, profit: realProfit})
			}

			// Expected: use the predicted (model) date, not the actual one
			if hasPrediction {
				fDate := predictedDate
				if fDate.Before(chartStartDate) {
					fDate = chartStartDate
				}
				if !fDate.After(chartEnd) {
					forecastEvents = append(forecastEvents, profitEvent{date: fDate, profit: predictedProfit})
				}
			} else {
				// No prediction — use the actual profit on the actual date
				fDate := saleDate
				if fDate.Before(chartStartDate) {
					fDate = chartStartDate
				}
				if !fDate.After(chartEnd) {
					forecastEvents = append(forecastEvents, profitEvent{date: fDate, profit: realProfit})
				}
			}

			summary.AlreadySold++
			summary.RealizedProfit += trade.Profit
			continue
		}

		// Not sold — forecast only
		if !hasPrediction {
			summary.NoHistory++
			continue
		}

		// Clamp to the chart start (not to today!)
		fDate := predictedDate
		if fDate.Before(chartStartDate) {
			fDate = chartStartDate
		}

		if !fDate.After(chartEnd) {
			forecastEvents = append(forecastEvents, profitEvent{date: fDate, profit: predictedProfit})
		}

		summary.PendingSale++
		summary.ForecastedProfit += predictedProfitCents
	}

	if len(forecastEvents) == 0 && len(realizedEvents) == 0 {
		return &ForecastChartData{Summary: summary}
	}

	// 7. Per-day buckets
	realizedBuckets := make(map[string]float64)
	forecastBuckets := make(map[string]float64)

	for _, e := range realizedEvents {
		realizedBuckets[e.date.Format("2006-01-02")] += e.profit
	}
	for _, e := range forecastEvents {
		forecastBuckets[e.date.Format("2006-01-02")] += e.profit
	}

	// 8. Build cumulative arrays
	numDays := totalDays + 1
	numDays = max(numDays, 1)

	labels := make([]string, numDays)
	realized := make([]float64, numDays)
	forecast := make([]float64, numDays)

	todayIdx := -1
	var cumRealized, cumForecast float64

	for i := 0; i < numDays; i++ {
		date := from.AddDate(0, 0, i)
		dateKey := date.Format("2006-01-02")
		labels[i] = dateKey

		dateOnly := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.UTC)

		cumRealized += realizedBuckets[dateKey]
		cumForecast += forecastBuckets[dateKey]

		realized[i] = math.Round(cumRealized*100) / 100
		forecast[i] = math.Round(cumForecast*100) / 100

		if dateOnly.Equal(today) {
			todayIdx = i
		}
	}

	// If today falls outside the chart
	if todayIdx == -1 {
		if today.Before(from) {
			todayIdx = 0
		} else {
			todayIdx = numDays - 1
		}
	}

	return &ForecastChartData{
		Labels:     labels,
		Realized:   realized,
		Forecast:   forecast,
		TodayIndex: todayIdx,
		Summary:    summary,
	}
}
