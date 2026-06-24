package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"gws-prod/internal/httputil"
)

const (
	AUTH_FAIL_LIMIT     = 5                // max failed auth attempts per window
	AUTH_FAIL_WINDOW    = 1 * time.Minute  // rate limit window
	AUTH_FAILS_MAX_IPS  = 100_000          // hard cap so the map cannot grow unbounded
	AUTH_CLEANUP_PERIOD = 30 * time.Second // frequent cleanup (5 minutes was too late for DoS)
)

// === Rate limiter (bounded map + frequent cleanup) ===
var (
	authFails   = make(map[string][]time.Time)
	authFailsMu sync.Mutex
)

// === IP extraction (trusted proxy CIDR validation) ===

// IPExtractor resolves the client IP, validating the trusted proxy chain.
type IPExtractor struct {
	trusted []*net.IPNet
}

var defaultIPExtractor atomic[IPExtractor]

// atomic is a simple holder with lazy init (no sync.OnceValue, for compatibility).
type atomic[T any] struct {
	mu sync.RWMutex
	v  *T
}

func (a *atomic[T]) load() *T {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.v
}

func (a *atomic[T]) store(v *T) {
	a.mu.Lock()
	a.v = v
	a.mu.Unlock()
}

// InitIPExtractor is called from main.go after reading env. If unset, ExtractIP
// falls back to RemoteAddr only (no silent permissive default trusting headers).
func InitIPExtractor() error {
	raw := os.Getenv("GWS_TRUSTED_PROXIES")
	e := &IPExtractor{}

	if raw == "" {
		// Safe default: trust NO proxy. XFF/X-Real-IP are ignored.
		// Correct when the server is exposed directly. Behind a reverse proxy, set the env.
		defaultIPExtractor.store(e)
		slog.Warn("auth: GWS_TRUSTED_PROXIES not set — X-Forwarded-For/X-Real-IP are ignored. " +
			"If running behind a reverse proxy, set the CIDR of trusted proxies.")
		return nil
	}

	for _, cidr := range strings.Split(raw, ",") {
		cidr = strings.TrimSpace(cidr)
		if cidr == "" {
			continue
		}
		_, ipnet, err := net.ParseCIDR(cidr)
		if err != nil {
			return fmt.Errorf("invalid CIDR %q in GWS_TRUSTED_PROXIES: %w", cidr, err)
		}
		e.trusted = append(e.trusted, ipnet)
	}
	defaultIPExtractor.store(e)
	slog.Info("auth: trusted proxies configured", "count", len(e.trusted))
	return nil
}

// ExtractIP resolves the client IP, correctly walking the trusted proxy chain.
// Without the trusted env set, XFF/X-Real-IP are fully ignored.
func ExtractIP(r *http.Request) string {
	e := defaultIPExtractor.load()
	if e == nil {
		// Fallback (InitIPExtractor not called): RemoteAddr only, headers not trusted.
		return extractRemoteIP(r.RemoteAddr)
	}
	return e.extract(r)
}

func (e *IPExtractor) extract(r *http.Request) string {
	remoteIP := extractRemoteIP(r.RemoteAddr)

	if !e.isTrusted(remoteIP) {
		// Direct connection or untrusted proxy — ignore XFF.
		return remoteIP
	}

	// RemoteAddr is a trusted proxy. Walk the XFF chain right to left,
	// looking for the first untrusted hop = the real client.
	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" {
		// Trusted proxy without XFF — odd; return the proxy itself (best-effort).
		return remoteIP
	}
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := strings.TrimSpace(parts[i])
		if ip != "" && !e.isTrusted(ip) {
			return ip
		}
	}
	// All hops trusted — take the leftmost (originator).
	return strings.TrimSpace(parts[0])
}

func (e *IPExtractor) isTrusted(ipStr string) bool {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	for _, n := range e.trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// extractRemoteIP correctly parses host:port (including IPv6 [::1]:1234).
func extractRemoteIP(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		// Possibly no port — return as is.
		return addr
	}
	return host
}

// === Validation ===

// ValidateAPIKey [DEPRECATED] — kept only for compatibility. Uses ONLY the
// X-API-Key header (rate-limit + ResolveKey). Does NOT read the cookie session.
// Uniform error messages.
//
// New code should use the Authenticator.Require middleware + auth.FromCtx(r.Context())
// to obtain AuthCtx{User, Cipher, SID}.
//
// Remove once all handlers are migrated to the new pattern.
func ValidateAPIKey(w http.ResponseWriter, r *http.Request, users *UserManager) (*User, string) {
	ip := ExtractIP(r)
	if isRateLimited(ip) {
		Audit(ActionAuthRateLimit, "ip_hash", hashIP(ip))
		httputil.WriteError(w, http.StatusTooManyRequests, "too many failed auth attempts")
		return nil, ""
	}
	apiKey := r.Header.Get("X-API-Key")
	const unauthorizedMsg = "unauthorized"
	if apiKey == "" {
		recordAuthFailure(ip)
		httputil.WriteError(w, http.StatusUnauthorized, unauthorizedMsg)
		return nil, ""
	}
	user := users.ResolveKey(apiKey)
	if user == nil {
		recordAuthFailure(ip)
		httputil.WriteError(w, http.StatusUnauthorized, unauthorizedMsg)
		return nil, ""
	}
	users.TouchAccessByHash(user.APIKeyHash, ip)
	return user, apiKey
}

// === Bounded rate limiter ===

func isRateLimited(ip string) bool {
	authFailsMu.Lock()
	defer authFailsMu.Unlock()

	now := time.Now()
	times := authFails[ip]

	valid := times[:0]
	for _, t := range times {
		if now.Sub(t) < AUTH_FAIL_WINDOW {
			valid = append(valid, t)
		}
	}
	if len(valid) == 0 {
		delete(authFails, ip)
		return false
	}
	authFails[ip] = valid

	return len(valid) >= AUTH_FAIL_LIMIT
}

// recordAuthFailure guards against unbounded growth. If the map hits the limit,
// we drop the oldest half of entries (forced eviction).
func recordAuthFailure(ip string) {
	authFailsMu.Lock()
	defer authFailsMu.Unlock()

	if len(authFails) >= AUTH_FAILS_MAX_IPS {
		evictHalfLocked()
	}

	authFails[ip] = append(authFails[ip], time.Now())
}

// evictHalfLocked removes ~50% of entries with the oldest last failure.
// Call under authFailsMu.Lock.
type ipAge struct {
	ip   string
	last time.Time
}

func evictHalfLocked() {
	all := make([]ipAge, 0, len(authFails))
	for ip, times := range authFails {
		last := times[len(times)-1]
		all = append(all, ipAge{ip, last})
	}
	sort.Slice(all, func(i, j int) bool {
		return all[i].last.Before(all[j].last)
	})
	target := len(all) / 2
	for i := 0; i < target; i++ {
		delete(authFails, all[i].ip)
	}
}

// StartAuthCleanup runs background cleanup of expired entries. ctx.Done() = graceful stop.
func StartAuthCleanup(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(AUTH_CLEANUP_PERIOD)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cleanupExpired()
			}
		}
	}()
}

func cleanupExpired() {
	authFailsMu.Lock()
	defer authFailsMu.Unlock()

	now := time.Now()
	for ip, times := range authFails {
		valid := times[:0]
		for _, t := range times {
			if now.Sub(t) < AUTH_FAIL_WINDOW {
				valid = append(valid, t)
			}
		}
		if len(valid) == 0 {
			delete(authFails, ip)
		} else {
			authFails[ip] = valid
		}
	}
}

// === Errors ===

// ErrNoTrustedProxies is exported for tests.
var ErrNoTrustedProxies = errors.New("no trusted proxies configured")

// hashIP returns a short sha256 hash of the IP — for audit logs without full PII.
func hashIP(ip string) string {
	h := sha256.Sum256([]byte(ip))
	return hex.EncodeToString(h[:6])
}
