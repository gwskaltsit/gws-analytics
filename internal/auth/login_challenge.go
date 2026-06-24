package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// LoginChallenges — step-up confirmation for logins from a new IP. The login handler creates a
// challenge, sends the user [It's me]/[Not me] buttons in Telegram, and BLOCKS on the result channel
// (long-poll). On callback the bot calls Resolve. The key identity is already verified by the API key —
// this is the second factor.
type LoginChallenges struct {
	mu sync.Mutex
	m  map[string]*loginChallenge
}

type loginChallenge struct {
	userTgID int64     // who is allowed to confirm (account owner)
	ch       chan bool // result: true=approve, false=deny
	created  time.Time
}

func NewLoginChallenges() *LoginChallenges {
	return &LoginChallenges{m: make(map[string]*loginChallenge)}
}

// Create registers a challenge and returns its id and the result channel (buffer 1 — Resolve never blocks).
func (c *LoginChallenges) Create(userTgID int64) (string, chan bool) {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	ch := make(chan bool, 1)
	c.mu.Lock()
	c.m[id] = &loginChallenge{userTgID: userTgID, ch: ch, created: time.Now()}
	c.mu.Unlock()
	return id, ch
}

// Resolve — approve/deny. Owner only (byTgID == userTgID). false if missing or not the owner.
func (c *LoginChallenges) Resolve(id string, byTgID int64, approve bool) bool {
	c.mu.Lock()
	e, ok := c.m[id]
	if !ok || e.userTgID != byTgID {
		c.mu.Unlock()
		return false
	}
	delete(c.m, id)
	c.mu.Unlock()
	select {
	case e.ch <- approve:
	default:
	}
	return true
}

// Cancel removes a challenge (timeout on the waiter side).
func (c *LoginChallenges) Cancel(id string) {
	c.mu.Lock()
	delete(c.m, id)
	c.mu.Unlock()
}

// StartEviction cleans up stale challenges (waiter left, Resolve never arrived).
func (c *LoginChallenges) StartEviction(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				cutoff := time.Now().Add(-5 * time.Minute)
				c.mu.Lock()
				for id, e := range c.m {
					if e.created.Before(cutoff) {
						delete(c.m, id)
					}
				}
				c.mu.Unlock()
			}
		}
	}()
}
