package stream

import (
	"sync"
	"time"
)

// providerCooldown allows a provider to recover without blocking fallback traffic.
type providerCooldown struct {
	mu        sync.Mutex
	until     time.Time
	failures  int
	threshold int
	ttl       time.Duration
	now       func() time.Time
}

func (c *providerCooldown) active() bool {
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

func (c *providerCooldown) record(failed bool) {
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

var oneGrabCooldown = providerCooldown{threshold: 1, ttl: 75 * time.Second, now: time.Now}
var typeTubeMetaCooldown = providerCooldown{threshold: 2, ttl: 75 * time.Second, now: time.Now}
