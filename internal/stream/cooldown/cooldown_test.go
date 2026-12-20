package cooldown

import (
	"testing"
	"time"
)

func TestProviderCooldownThresholdAndExpiry(t *testing.T) {
	now := time.Unix(100, 0)
	c := New(2, 75*time.Second, func() time.Time { return now })
	c.Record(true)
	if c.Active() {
		t.Fatal("opened after one failure")
	}
	c.Record(false)
	c.Record(true)
	if c.Active() {
		t.Fatal("success did not reset consecutive failures")
	}
	c.Record(true)
	if !c.Active() {
		t.Fatal("did not open after consecutive failures")
	}
	c.Record(false)
	now = now.Add(75 * time.Second)
	if c.Active() {
		t.Fatal("cooldown did not expire")
	}
	c.Record(true)
	if c.Active() {
		t.Fatal("failure count did not reset after expiry")
	}
}

func TestOneGrabTimeoutCooldownThreshold(t *testing.T) {
	now := time.Unix(100, 0)
	c := New(1, 75*time.Second, func() time.Time { return now })
	c.Record(true)
	if !c.Active() {
		t.Fatal("timeout should open cooldown immediately")
	}
	now = now.Add(76 * time.Second)
	if c.Active() {
		t.Fatal("timeout cooldown did not expire")
	}
}
