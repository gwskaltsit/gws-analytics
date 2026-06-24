// Package registry provides a shared TTL eviction helper for per-user registries.
// Every registry (accounts, sync, sda, fees) keeps an in-memory cache of stores,
// which without eviction would grow unbounded as the number of unique users rises.
package registry

import (
	"context"
	"sync"
	"time"
)

// EvictCallback runs one eviction pass and reports how many entries it removed.
// The registry supplies it, so the eviction loop stays decoupled from storage details.
type EvictCallback func(now time.Time) (evicted int)

// StartTTLEviction starts a goroutine that calls cb on every tick.
// It stops on ctx.Done(). The callback is responsible for its own locking.
func StartTTLEviction(ctx context.Context, period time.Duration, cb EvictCallback) {
	if period <= 0 {
		period = 5 * time.Minute
	}
	go func() {
		t := time.NewTicker(period)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				cb(time.Now())
			}
		}
	}()
}

// Tracker records the last-access timestamp per key.
// Registries use it to decide which entries to evict.
type Tracker struct {
	mu       sync.Mutex
	lastSeen map[string]time.Time
	ttl      time.Duration
}

func NewTracker(ttl time.Duration) *Tracker {
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	return &Tracker{
		lastSeen: make(map[string]time.Time),
		ttl:      ttl,
	}
}

// Touch updates the last-access time for key.
func (t *Tracker) Touch(key string) {
	t.mu.Lock()
	t.lastSeen[key] = time.Now()
	t.mu.Unlock()
}

// Forget drops a key (call this on explicit store removal, e.g. RemoveStore).
func (t *Tracker) Forget(key string) {
	t.mu.Lock()
	delete(t.lastSeen, key)
	t.mu.Unlock()
}

// Expired returns the keys whose last access is older than the TTL, removing them.
func (t *Tracker) Expired(now time.Time) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []string
	for k, ts := range t.lastSeen {
		if now.Sub(ts) > t.ttl {
			out = append(out, k)
		}
	}
	for _, k := range out {
		delete(t.lastSeen, k)
	}
	return out
}
