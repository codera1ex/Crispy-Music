package stream

import (
	"time"

	"github.com/codera1ex/crispy-music/internal/stream/cooldown"
)

// providerCooldown allows a provider to recover without blocking fallback traffic.
type providerCooldown struct {
	tracker   *cooldown.Tracker
	threshold int
	ttl       time.Duration
	now       func() time.Time
}

func (c *providerCooldown) ensure() *cooldown.Tracker {
	if c.tracker == nil {
		c.tracker = cooldown.New(c.threshold, c.ttl, c.now)
	}
	return c.tracker
}

func (c *providerCooldown) active() bool {
	return c.ensure().Active()
}

func (c *providerCooldown) record(failed bool) {
	c.ensure().Record(failed)
}

var oneGrabCooldown = providerCooldown{tracker: cooldown.New(1, 75*time.Second, time.Now), threshold: 1, ttl: 75 * time.Second, now: time.Now}
var typeTubeMetaCooldown = providerCooldown{tracker: cooldown.New(2, 75*time.Second, time.Now), threshold: 2, ttl: 75 * time.Second, now: time.Now}
