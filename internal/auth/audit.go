package auth

import (
	"log/slog"
	"time"
)

// Audit event types for forensics / security audit.
// Every critical user action is logged through this function with a unique action.
// PII (telegram_name, IP, raw apiKey) is NOT logged here — only action + masked metadata.
const (
	ActionUserCreated   = "user.created"
	ActionUserRemoved   = "user.removed"
	ActionKeyRotated    = "user.key_rotated"
	ActionUserUpdated   = "user.updated"
	ActionAdminCreated  = "admin.created"
	ActionAuthRateLimit = "auth.rate_limited"
	ActionStoreMigrated = "store.migrated"
	ActionStoreRemoved  = "store.removed"
	ActionFeesUpdated   = "fees.updated"
)

// Audit writes an event to the log with a fixed "audit" event field and a timestamp.
// Structured output, suitable for grep, fluentd, splunk parsing.
// All arguments must be NON-PII (masked id instead of username, hash instead of key).
func Audit(action string, attrs ...any) {
	base := []any{
		"event", "audit",
		"action", action,
		"ts", time.Now().UTC().Format(time.RFC3339),
	}
	slog.Info("audit", append(base, attrs...)...)
}
