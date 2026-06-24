package api

import (
	"sort"
	"strings"

	"gws-prod/internal/models"
	gwssync "gws-prod/internal/sync"
)

// ValidSources holds the accepted values for the "source" param (and "bot" for backward compat).
var ValidSources = map[string]bool{
	"csfloat": true,
	"dmarket": true,
	"csmoney": true,
	"buff163": true,
	"youpin":  true,
	"all":     true,
}

// SourcePrefix maps a source to the prefix used in record IDs.
var SourcePrefix = map[string]string{
	"csfloat": "CSF",
	"dmarket": "DM",
	"csmoney": "CSM",
	"buff163": "BF",
	"youpin":  "YP",
}

// loadUserPurchases loads purchases from the encrypted store, filtered by source.
func loadUserPurchases(store *gwssync.TradeStore, source string) ([]models.PurchaseRecord, error) {
	all, err := store.LoadPurchases()
	if err != nil {
		return nil, err
	}

	if source == "" || source == "all" {
		return all, nil
	}

	prefix, ok := SourcePrefix[source]
	if !ok {
		return all, nil
	}

	var filtered []models.PurchaseRecord
	for _, p := range all {
		if strings.HasPrefix(p.Source, prefix) {
			filtered = append(filtered, p)
		}
	}
	return filtered, nil
}

// loadUserSales loads sales from the encrypted store, filtered by source.
func loadUserSales(store *gwssync.TradeStore, source string) ([]models.SaleRecord, error) {
	all, err := store.LoadSales()
	if err != nil {
		return nil, err
	}

	var result []models.SaleRecord
	if source == "" || source == "all" {
		result = all
	} else if prefix, ok := SourcePrefix[source]; ok {
		for _, s := range all {
			if strings.HasPrefix(s.Source, prefix) {
				result = append(result, s)
			}
		}
	} else {
		result = all
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].CreatedAt.After(result[j].CreatedAt)
	})
	return result, nil
}
