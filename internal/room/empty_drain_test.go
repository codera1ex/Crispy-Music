package room

import (
	"github.com/codera1ex/crispy-music/internal/utils"
	"testing"
)

func TestEmptyDrainTokenIsExactAndRoomLocal(t *testing.T) {
	c := newChatCacher()
	a, ok := c.BeginEmptyDrain(1)
	if !ok || a == 0 {
		t.Fatal("first drain failed")
	}
	if c.AddSong(1, &utils.PlayerCache{TrackID: "A"}) != QueueAdmissionClosed || c.AddSong(2, &utils.PlayerCache{TrackID: "B"}) != 1 {
		t.Fatal("admissions not isolated")
	}
	if !c.EndEmptyDrain(1, a) {
		t.Fatal("first release failed")
	}
	b, ok := c.BeginEmptyDrain(1)
	if !ok || b == a || c.EndEmptyDrain(1, a) {
		t.Fatal("stale token reopened newer drain")
	}
	if c.AddSong(1, &utils.PlayerCache{TrackID: "C"}) != QueueAdmissionClosed {
		t.Fatal("stale release let enqueue")
	}
	if !c.EndEmptyDrain(1, b) || c.AddSong(1, &utils.PlayerCache{TrackID: "D"}) != 1 {
		t.Fatal("exact release did not reopen")
	}
	if _, ok := c.BeginEmptyDrain(1); ok {
		t.Fatal("drain admitted over accepted occurrence")
	}
}
