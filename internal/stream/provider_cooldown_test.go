package stream

import (
	"testing"
	"time"
)

func TestProviderCooldownThresholdAndExpiry(t *testing.T) {
	now := time.Unix(100, 0)
	c := providerCooldown{threshold: 2, ttl: 75 * time.Second, now: func() time.Time { return now }}
	c.record(true)
	if c.active() {
		t.Fatal("opened after one failure")
	}
	c.record(false)
	c.record(true)
	if c.active() {
		t.Fatal("success did not reset consecutive failures")
	}
	c.record(true)
	if !c.active() {
		t.Fatal("did not open after consecutive failures")
	}
	c.record(false)
	now = now.Add(75 * time.Second)
	if c.active() {
		t.Fatal("cooldown did not expire")
	}
	c.record(true)
	if c.active() {
		t.Fatal("failure count did not reset after expiry")
	}
}

func TestOneGrabTimeoutCooldownThreshold(t *testing.T) {
	now := time.Unix(100, 0)
	c := providerCooldown{threshold: 1, ttl: 75 * time.Second, now: func() time.Time { return now }}
	c.record(true)
	if !c.active() {
		t.Fatal("timeout should open cooldown immediately")
	}
	now = now.Add(76 * time.Second)
	if c.active() {
		t.Fatal("timeout cooldown did not expire")
	}
}
