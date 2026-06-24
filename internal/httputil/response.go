package httputil

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// WriteJSON sends a success response in the standard format:
// {"success": true, "data": <data>}
func WriteJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]any{
		"success": true,
		"data":    data,
	}); err != nil {
		slog.Debug("write response", "err", err)
	}
}

// WriteJSONPayload sends a success response with extra top-level fields:
// {"success": true, "data": ..., "total": ..., "offset": ...}
// Used for pagination and other cases that need meta fields.
func WriteJSONPayload(w http.ResponseWriter, status int, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	result := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		result[k] = v
	}
	result["success"] = true
	if err := json.NewEncoder(w).Encode(result); err != nil {
		slog.Debug("write response", "err", err)
	}
}

// WriteError sends an error to the client in the standard format.
// For 4xx, msg is public (validation, "not found"). For 5xx use WriteInternalError.
func WriteError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]any{
		"success": false,
		"error":   msg,
	}); err != nil {
		slog.Debug("write response", "err", err)
	}
}

// WriteInternalError handles 5xx: generic message to the client, details logged.
// Avoids leaking internal state (paths, errors, stack traces) in the response.
// op is a short operation label for the log (e.g. "load store", "merge purchases").
func WriteInternalError(w http.ResponseWriter, op string, err error) {
	slog.Error("internal error", "op", op, "err", err)
	WriteError(w, http.StatusInternalServerError, "internal error")
}
