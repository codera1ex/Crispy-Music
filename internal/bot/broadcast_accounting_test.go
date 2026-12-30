package bot

import (
	"errors"
	td "github.com/AshokShau/gotdbot"
	"testing"
)

func TestBroadcastAccountingEvidence(t *testing.T) {
	var a broadcastAccounting
	a.observe(1, 8, nil)
	a.observe(2, 0, nil)
	a.observe(3, 0, &td.Error{Code: 403, Message: "BOT_BLOCKED"})
	a.observe(-4, 0, td.Error{Code: 403, Message: "BOT_WAS_KICKED"})
	a.observe(5, 0, &td.Error{Code: 400, Message: "PEER_ID_INVALID"})
	a.observe(-6, 0, &td.Error{Code: 403, Message: "CHAT_WRITE_FORBIDDEN"})
	a.observe(7, 0, &td.Error{Code: 429, Message: "BOT_BLOCKED"})
	a.observe(8, 0, errors.New("blocked"))
	a.observe(9, 0, errors.New("timeout"))
	if a.accepted != 1 || a.unconfirmed != 1 || a.departed != 2 || a.failed != 5 || a.processed() != 9 {
		t.Fatalf("unexpected accounting: %+v", a)
	}
	if remaining := 12 - a.processed(); remaining != 3 {
		t.Fatalf("remaining %d", remaining)
	}
}
