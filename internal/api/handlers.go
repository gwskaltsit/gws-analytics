package api

import (
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"gws-prod/internal/analytics"
	"gws-prod/internal/auth"
	"gws-prod/internal/fees"
	"gws-prod/internal/httputil"
	"gws-prod/internal/models"
	gwssync "gws-prod/internal/sync"
)

// RegisterRoutes registers all analytics API endpoints.
// authn is the auth middleware that puts the AuthCtx into request.Context().
func RegisterRoutes(mux *http.ServeMux, tradeRegistry *gwssync.TradeStoreRegistry, feesRegistry *fees.Registry, authn *auth.Authenticator) {
	tradeStoreRef = tradeRegistry
	feesRegistryRef = feesRegistry

	getOnly := func(handler http.HandlerFunc) http.HandlerFunc {
		return authn.Require(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			handler(w, r)
		})
	}

	mux.HandleFunc("/api/analytics/summary", getOnly(HandleAnalyticsSummary))
	mux.HandleFunc("/api/analytics/profit-chart", getOnly(HandleAnalyticsProfitChart))
	mux.HandleFunc("/api/analytics/top-items", getOnly(HandleAnalyticsTopItems))
	mux.HandleFunc("/api/analytics/worst-items", getOnly(HandleAnalyticsWorstItems))
	mux.HandleFunc("/api/analytics/by-account", getOnly(HandleAnalyticsByAccount))
	mux.HandleFunc("/api/analytics/matched-trades", getOnly(HandleAnalyticsMatchedTrades))
	mux.HandleFunc("/api/analytics/purchases", getOnly(HandleAnalyticsPurchases))
	mux.HandleFunc("/api/analytics/purchase-trend", getOnly(HandleAnalyticsPurchaseTrend))
	mux.HandleFunc("/api/analytics/purchases-list", getOnly(HandleAnalyticsPurchasesList))
	mux.HandleFunc("/api/analytics/sales-list", getOnly(HandleAnalyticsSalesList))
	mux.HandleFunc("/api/analytics/heatmap", getOnly(HandleAnalyticsHeatmap))
	mux.HandleFunc("/api/analytics/forecast", getOnly(HandleAnalyticsForecast))
	mux.HandleFunc("/api/analytics/data-freshness", getOnly(HandleAnalyticsDataFreshness))
	mux.HandleFunc("/api/analytics/counterparties", getOnly(HandleAnalyticsCounterparties))
	mux.HandleFunc("/api/fees", authn.Require(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			HandleGetFees(w, r)
		case http.MethodPut:
			HandleUpdateFees(w, r)
		default:
			httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	}))
}

// === Handlers ===

func HandleAnalyticsSummary(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	purchases, sales, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	from, to := parseTimeRange(r)
	accountID := r.URL.Query().Get("account_id")
	includeComparison := r.URL.Query().Get("compare") != "false"

	summary := analytics.CalculateSummary(purchases, sales, from, to, accountID, includeComparison, loadUserFees(ac))
	httputil.WriteJSON(w, http.StatusOK, summary)
}

func HandleAnalyticsProfitChart(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	purchases, sales, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	from, to := parseTimeRange(r)
	granularity := r.URL.Query().Get("granularity")
	if granularity == "" {
		granularity = "daily"
	}
	accountID := r.URL.Query().Get("account_id")
	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "sales"
	}

	if mode == "forecast" {
		forecastChart := analytics.CalculateForecastChart(purchases, sales, from, to, accountID, loadUserFees(ac))
		httputil.WriteJSON(w, http.StatusOK, forecastChart)
		return
	}

	var chartData *analytics.ProfitChartData
	if mode == "purchases" {
		chartData = analytics.CalculatePurchasesChart(purchases, from, to, granularity, accountID)
	} else {
		chartData = analytics.CalculateProfitChart(purchases, sales, from, to, granularity, accountID, loadUserFees(ac))
	}

	httputil.WriteJSON(w, http.StatusOK, chartData)
}

// HandleAnalyticsPurchaseTrend — GET /api/analytics/purchase-trend?source=X
// Purchases-per-day chart + projected profit (sales history, weighted median).
func HandleAnalyticsPurchaseTrend(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	purchases, _, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}
	// Sales from all sources: a skin's price is built from its sales history across every platform.
	_, sales, err := getAnalyticsData(ac, "all")
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	from, to := parseTimeRange(r)
	accountID := r.URL.Query().Get("account_id")
	data := analytics.CalculatePurchaseTrendChart(purchases, sales, from, to, accountID, loadUserFees(ac))
	httputil.WriteJSON(w, http.StatusOK, data)
}

func HandleAnalyticsTopItems(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	purchases, sales, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	from, to := parseTimeRange(r)
	limit := parseIntParam(r, "limit", 10)
	sortBy := r.URL.Query().Get("sort")
	if sortBy == "" {
		sortBy = "profit"
	}
	accountID := r.URL.Query().Get("account_id")

	topItems := analytics.CalculateTopItems(purchases, sales, from, to, accountID, limit, sortBy, loadUserFees(ac))
	httputil.WriteJSON(w, http.StatusOK, topItems)
}

func HandleAnalyticsWorstItems(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	purchases, sales, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	from, to := parseTimeRange(r)
	limit := parseIntParam(r, "limit", 5)
	accountID := r.URL.Query().Get("account_id")

	worstItems := analytics.CalculateWorstItems(purchases, sales, from, to, accountID, limit, loadUserFees(ac))
	httputil.WriteJSON(w, http.StatusOK, worstItems)
}

func HandleAnalyticsByAccount(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	purchases, sales, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	from, to := parseTimeRange(r)

	accountNames := make(map[string]string)
	for _, p := range purchases {
		if p.AccountID != "" && p.AccountName != "" {
			accountNames[p.AccountID] = p.AccountName
		}
	}
	for _, s := range sales {
		if s.AccountID != "" && s.AccountName != "" {
			accountNames[s.AccountID] = s.AccountName
		}
	}

	accountStats := analytics.CalculateByAccount(purchases, sales, from, to, accountNames, loadUserFees(ac))
	httputil.WriteJSON(w, http.StatusOK, accountStats)
}

func HandleAnalyticsMatchedTrades(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	purchases, sales, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	from, to := parseTimeRange(r)
	limit := parseIntParam(r, "limit", 10)
	offset := parseIntParam(r, "offset", 0)
	accountID := r.URL.Query().Get("account_id")

	allMatched := analytics.GetMatchedTrades(purchases, sales, from, to, accountID, 0, loadUserFees(ac))
	total := len(allMatched)

	start := offset
	start = min(start, total)
	end := start + limit
	end = min(end, total)
	pageMatched := allMatched[start:end]

	result := make([]map[string]any, 0, len(pageMatched))
	for _, m := range pageMatched {
		profitPct := 0.0
		if m.PurchasePrice > 0 {
			profitPct = float64(m.Profit) / float64(m.PurchasePrice) * 100
		}
		result = append(result, map[string]any{
			"item_name":       m.ItemName,
			"buy_price":       m.PurchasePrice,
			"sell_price":      m.SalePrice,
			"profit":          m.Profit,
			"profit_pct":      profitPct,
			"days_held":       m.DaysHeld,
			"float_value":     m.FloatValue,
			"buy_date":        m.PurchaseDate,
			"sell_date":       m.SaleDate,
			"buy_account":     m.PurchaseAccountID,
			"sell_account":    m.SaleAccountID,
			"purchase_source": m.PurchaseSource,
			"sale_source":     m.SaleSource,
		})
	}

	httputil.WriteJSONPayload(w, http.StatusOK, map[string]any{
		"data":   result,
		"total":  total,
		"offset": offset,
		"limit":  limit,
	})
}

func HandleAnalyticsPurchases(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	purchases, _, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	from, to := parseTimeRange(r)
	accountID := r.URL.Query().Get("account_id")

	now := time.Now()
	startOfToday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	var todayCount, periodCount, totalCount int
	var todaySpent, periodSpent, totalSpent int64

	for _, p := range purchases {
		if accountID != "" && p.AccountID != accountID {
			continue
		}

		totalCount++
		totalSpent += int64(p.Price)

		if p.CreatedAt.After(startOfToday) {
			todayCount++
			todaySpent += int64(p.Price)
		}

		if !from.IsZero() && !p.CreatedAt.Before(from) && !p.CreatedAt.After(to) {
			periodCount++
			periodSpent += int64(p.Price)
		}
	}

	periodDays := int(to.Sub(from).Hours() / 24)

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"today": map[string]any{
			"count": todayCount,
			"spent": todaySpent,
		},
		"period": map[string]any{
			"count": periodCount,
			"spent": periodSpent,
			"days":  periodDays,
		},
		"total": map[string]any{
			"count": totalCount,
			"spent": totalSpent,
		},
	})
}

func HandleAnalyticsPurchasesList(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	purchases, sales, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	from, to := parseTimeRange(r)
	accountID := r.URL.Query().Get("account_id")
	limit := parseIntParam(r, "limit", 10)
	offset := parseIntParam(r, "offset", 0)
	search := strings.ToLower(r.URL.Query().Get("search"))
	statusFilter := r.URL.Query().Get("status")
	sortBy := r.URL.Query().Get("sort")
	sortOrder := r.URL.Query().Get("order")
	if sortBy == "" {
		sortBy = "date"
	}
	if sortOrder == "" {
		sortOrder = "desc"
	}

	predictMap := analytics.GetPredictMap(sales)
	soldKeys := analytics.GetSoldKeys(sales)

	saleByKey := make(map[string]models.SaleRecord)
	for _, s := range sales {
		if s.FloatValue != nil {
			key := analytics.MakeExactKey(s.ItemName, *s.FloatValue)
			if _, exists := saleByKey[key]; !exists {
				saleByKey[key] = s
			}
		}
	}

	var filtered []models.PurchaseRecord
	for _, p := range purchases {
		if accountID != "" && p.AccountID != accountID {
			continue
		}
		if !from.IsZero() && p.CreatedAt.Before(from) {
			continue
		}
		if !to.IsZero() && p.CreatedAt.After(to) {
			continue
		}
		if search != "" && !strings.Contains(strings.ToLower(p.ItemName), search) {
			continue
		}
		filtered = append(filtered, p)
	}

	type enrichedPurchase struct {
		record           models.PurchaseRecord
		status           string
		unrealizedProfit int
		salesCount       int
		salePrice        int
		actualProfit     int
	}

	enriched := make([]enrichedPurchase, 0, len(filtered))
	for _, p := range filtered {
		ep := enrichedPurchase{record: p, status: "no_history"}

		if p.FloatValue != nil {
			exactKey := analytics.MakeExactKey(p.ItemName, *p.FloatValue)
			if soldKeys[exactKey] {
				ep.status = "sold"
				if sale, ok := saleByKey[exactKey]; ok {
					ep.salePrice = sale.Price
					ep.actualProfit = sale.Price - p.Price
				}
			} else {
				predictKey := analytics.MakePredictKey(p.ItemName, *p.FloatValue)
				if predict, ok := predictMap[predictKey]; ok {
					ep.status = "unsold"
					ep.unrealizedProfit = predict.AvgSalePrice - p.Price
					ep.salesCount = predict.SalesCount
				}
			}
		}

		if statusFilter != "" && ep.status != statusFilter {
			continue
		}

		enriched = append(enriched, ep)
	}

	asc := sortOrder == "asc"
	sort.Slice(enriched, func(i, j int) bool {
		var less bool
		switch sortBy {
		case "price":
			less = enriched[i].record.Price < enriched[j].record.Price
		case "name":
			less = enriched[i].record.ItemName < enriched[j].record.ItemName
		case "profit":
			pi := enriched[i].unrealizedProfit
			if enriched[i].status == "sold" {
				pi = enriched[i].actualProfit
			}
			pj := enriched[j].unrealizedProfit
			if enriched[j].status == "sold" {
				pj = enriched[j].actualProfit
			}
			less = pi < pj
		case "float":
			fi, fj := 0.0, 0.0
			if enriched[i].record.FloatValue != nil {
				fi = *enriched[i].record.FloatValue
			}
			if enriched[j].record.FloatValue != nil {
				fj = *enriched[j].record.FloatValue
			}
			less = fi < fj
		default:
			less = enriched[i].record.CreatedAt.Before(enriched[j].record.CreatedAt)
		}
		if asc {
			return less
		}
		return !less
	})

	total := len(enriched)

	start := offset
	start = min(start, total)
	end := start + limit
	end = min(end, total)
	paginated := enriched[start:end]

	result := make([]map[string]any, 0, len(paginated))
	for _, ep := range paginated {
		p := ep.record
		item := map[string]any{
			"id":           p.ID,
			"item_name":    p.ItemName,
			"price":        p.Price,
			"float_value":  p.FloatValue,
			"created_at":   p.CreatedAt,
			"account_id":   p.AccountID,
			"account_name": p.AccountName,
			"seller_name":  p.SellerName,
			"source":       p.Source,
			"status":       ep.status,
		}

		if ep.status == "sold" && ep.salePrice > 0 {
			item["sale_price"] = ep.salePrice
			item["actual_profit"] = ep.actualProfit
			if p.Price > 0 {
				item["profit_pct"] = float64(ep.actualProfit) / float64(p.Price) * 100
			}
		}

		if ep.status == "unsold" {
			item["unrealized_profit"] = ep.unrealizedProfit
			item["predict_sales_count"] = ep.salesCount
			if p.Price > 0 {
				item["profit_pct"] = float64(ep.unrealizedProfit) / float64(p.Price) * 100
			}
		}

		result = append(result, item)
	}

	httputil.WriteJSONPayload(w, http.StatusOK, map[string]any{
		"data":   result,
		"total":  total,
		"offset": offset,
		"limit":  limit,
	})
}

func HandleAnalyticsSalesList(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	purchases, sales, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	from, to := parseTimeRange(r)
	accountID := r.URL.Query().Get("account_id")
	limit := parseIntParam(r, "limit", 50)
	offset := parseIntParam(r, "offset", 0)
	search := strings.ToLower(r.URL.Query().Get("search"))
	sourceFilter := r.URL.Query().Get("source_filter")
	purchaseSourceFilter := r.URL.Query().Get("purchase_source")
	sortBy := r.URL.Query().Get("sort")
	sortOrder := r.URL.Query().Get("order")
	if sortBy == "" {
		sortBy = "date"
	}
	if sortOrder == "" {
		sortOrder = "desc"
	}

	accountNames := make(map[string]string)
	for _, p := range purchases {
		if p.AccountID != "" && p.AccountName != "" {
			accountNames[p.AccountID] = p.AccountName
		}
	}
	for _, s := range sales {
		if s.AccountID != "" && s.AccountName != "" {
			accountNames[s.AccountID] = s.AccountName
		}
	}

	filteredSales := analytics.FilterSales(sales, from, to, accountID)
	filteredPurchases := analytics.FilterPurchasesByAccount(purchases, accountID)
	allMatched := analytics.MatchSalesWithPurchases(filteredSales, filteredPurchases, loadUserFees(ac))

	filtered := make([]models.MatchedTrade, 0, len(allMatched))
	for _, m := range allMatched {
		if search != "" && !strings.Contains(strings.ToLower(m.ItemName), search) {
			continue
		}
		if sourceFilter != "" && m.SaleSource != sourceFilter {
			continue
		}
		if purchaseSourceFilter != "" && m.PurchaseSource != purchaseSourceFilter {
			continue
		}
		filtered = append(filtered, m)
	}

	asc := sortOrder == "asc"
	sort.Slice(filtered, func(i, j int) bool {
		var less bool
		switch sortBy {
		case "name":
			less = filtered[i].ItemName < filtered[j].ItemName
		case "sell_price":
			less = filtered[i].SalePrice < filtered[j].SalePrice
		case "buy_price":
			less = filtered[i].PurchasePrice < filtered[j].PurchasePrice
		case "profit":
			less = filtered[i].Profit < filtered[j].Profit
		case "float":
			fi, fj := 0.0, 0.0
			if filtered[i].FloatValue != nil {
				fi = *filtered[i].FloatValue
			}
			if filtered[j].FloatValue != nil {
				fj = *filtered[j].FloatValue
			}
			less = fi < fj
		case "days":
			less = filtered[i].DaysHeld < filtered[j].DaysHeld
		default:
			less = filtered[i].SaleDate.Before(filtered[j].SaleDate)
		}
		if asc {
			return less
		}
		return !less
	})

	total := len(filtered)

	// Aggregates over the ENTIRE filtered set (not just the page) — for the summary above the table.
	var sumBuy, sumProfit int64
	for i := range filtered {
		sumBuy += int64(filtered[i].PurchasePrice)
		sumProfit += int64(filtered[i].Profit)
	}
	var roi float64
	if sumBuy > 0 {
		roi = float64(sumProfit) / float64(sumBuy) * 100.0
	}

	start := offset
	start = min(start, total)
	end := start + limit
	end = min(end, total)
	paginated := filtered[start:end]

	result := make([]map[string]any, 0, len(paginated))
	for _, m := range paginated {
		profitPct := 0.0
		if m.PurchasePrice > 0 {
			profitPct = float64(m.Profit) / float64(m.PurchasePrice) * 100
		}
		result = append(result, map[string]any{
			"item_name":             m.ItemName,
			"sell_price":            m.SalePrice,
			"buy_price":             m.PurchasePrice,
			"profit":                m.Profit,
			"profit_pct":            profitPct,
			"float_value":           m.FloatValue,
			"sale_date":             m.SaleDate,
			"purchase_date":         m.PurchaseDate,
			"days_held":             m.DaysHeld,
			"sale_account":          m.SaleAccountID,
			"purchase_account":      m.PurchaseAccountID,
			"sale_account_name":     accountNames[m.SaleAccountID],
			"purchase_account_name": accountNames[m.PurchaseAccountID],
			"sale_source":           m.SaleSource,
			"purchase_source":       m.PurchaseSource,
		})
	}

	httputil.WriteJSONPayload(w, http.StatusOK, map[string]any{
		"data":       result,
		"total":      total,
		"offset":     offset,
		"limit":      limit,
		"sum_buy":    sumBuy,
		"sum_profit": sumProfit,
		"roi":        roi,
	})
}

func HandleAnalyticsHeatmap(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	purchases, sales, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "purchases"
	}
	from, to := parseTimeRange(r)
	accountID := r.URL.Query().Get("account_id")

	var heatmapData *analytics.HeatmapData
	switch mode {
	case "sales":
		heatmapData = analytics.CalculateSalesHeatmap(purchases, sales, from, to, accountID, loadUserFees(ac))
	default:
		heatmapData = analytics.CalculatePurchasesHeatmap(purchases, from, to, accountID)
	}

	httputil.WriteJSON(w, http.StatusOK, heatmapData)
}

func HandleAnalyticsForecast(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	purchases, sales, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	from, to := parseTimeRange(r)
	accountID := r.URL.Query().Get("account_id")

	if !from.IsZero() || accountID != "" {
		var filteredP []models.PurchaseRecord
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
			filteredP = append(filteredP, p)
		}
		purchases = filteredP
	}

	forecast := analytics.CalculateForecast(purchases, sales, loadUserFees(ac))

	httputil.WriteJSON(w, http.StatusOK, forecast)
}

func HandleAnalyticsDataFreshness(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}

	type sourceFreshness struct {
		LatestPurchase *time.Time `json:"latest_purchase"`
		LatestSale     *time.Time `json:"latest_sale"`
		PurchaseCount  int        `json:"purchase_count"`
		SaleCount      int        `json:"sale_count"`
	}

	result := make(map[string]sourceFreshness)

	// Load all of the user's data.
	purchases, sales, err := getAnalyticsData(ac, "all")
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	// Group by source prefix.
	for sourceID, prefix := range SourcePrefix {
		var sf sourceFreshness
		for _, p := range purchases {
			if strings.HasPrefix(p.Source, prefix) {
				sf.PurchaseCount++
				if sf.LatestPurchase == nil || p.CreatedAt.After(*sf.LatestPurchase) {
					t := p.CreatedAt
					sf.LatestPurchase = &t
				}
			}
		}
		for _, s := range sales {
			if strings.HasPrefix(s.Source, prefix) {
				sf.SaleCount++
				if sf.LatestSale == nil || s.CreatedAt.After(*sf.LatestSale) {
					t := s.CreatedAt
					sf.LatestSale = &t
				}
			}
		}
		result[sourceID] = sf
	}

	httputil.WriteJSON(w, http.StatusOK, result)
}

func HandleAnalyticsCounterparties(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	source := validateSource(w, r)
	if source == "" {
		return
	}

	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "combined"
	}
	if mode != "purchases" && mode != "sales" && mode != "combined" {
		httputil.WriteError(w, http.StatusBadRequest, "invalid mode: purchases|sales|combined")
		return
	}

	purchases, sales, err := getAnalyticsData(ac, source)
	if err != nil {
		slog.Error("analytics data load failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to load analytics data")
		return
	}

	from, to := parseTimeRange(r)
	result := analytics.CalculateCounterparties(purchases, sales, from, to, source, mode)
	httputil.WriteJSON(w, http.StatusOK, result)
}
