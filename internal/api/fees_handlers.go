package api

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"gws-prod/internal/fees"
	"gws-prod/internal/httputil"
)

// HandleGetFees → GET /api/fees
// Returns the user's current per-source fees (% of sale).
func HandleGetFees(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	f := loadUserFees(ac)
	if f == nil {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"pct":      fees.DefaultPct(),
			"defaults": true,
		})
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"pct":      f.Get(),
		"defaults": false,
	})
}

// HandleUpdateFees → PUT /api/fees
// Body: {"pct": {"CSF": 2.0, "DM": 5.0, "CSM": 0.0, "BF": 2.5}}
func HandleUpdateFees(w http.ResponseWriter, r *http.Request) {
	ac := requireAuthCtx(w, r)
	if ac == nil {
		return
	}
	f := loadUserFees(ac)
	if f == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, "fees registry unavailable")
		return
	}

	var req struct {
		Pct map[string]float64 `json:"pct"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if len(req.Pct) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "pct map required")
		return
	}

	if err := f.SetAll(req.Pct); err != nil {
		slog.Error("fees SetAll failed", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to save fees")
		return
	}

	// Invalidate the analytics cache — the numbers changed.
	InvalidateCache()

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"pct":     f.Get(),
		"updated": true,
	})
}
