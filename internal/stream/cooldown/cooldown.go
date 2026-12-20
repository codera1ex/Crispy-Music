package cooldown

import (
	"sync"
	"time"
)

// Tracker allows a provider to recover without blocking fallback traffic.
type Tracker struct {
	mu        sync.Mutex
	until     time.Time
	failures  int
	threshold int
	ttl       time.Duration
	now       func() time.Time
}

// New creates a Tracker that opens for ttl after threshold consecutive failures.
func New(threshold int, ttl time.Duration, now func() time.Time) *Tracker {
	if now == nil {
		now = time.Now
	}
	return &Tracker{threshold: threshold, ttl: ttl, now: now}
}

func (c *Tracker) Active() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.until.IsZero() {
		return false
	}
	if !c.now().Before(c.until) {
		c.until, c.failures = time.Time{}, 0
		return false
	}
	return true
}

func (c *Tracker) Record(failed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// In-flight requests must not extend or clear an already open cooldown.
	if !c.until.IsZero() && c.now().Before(c.until) {
		return
	}
	if !c.until.IsZero() {
		c.until, c.failures = time.Time{}, 0
	}
	if !failed {
		c.failures = 0
		return
	}
	c.failures++
	if c.failures >= c.threshold {
		c.until = c.now().Add(c.ttl)
	}
}
