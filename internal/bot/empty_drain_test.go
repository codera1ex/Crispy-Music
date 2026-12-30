package bot

import (
	"errors"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/utils"
	"testing"
)

func TestEmptyDrainRejectedBotQueueRequests(t *testing.T) {
	const id int64 = -902110
	token, ok := room.ChatCache.BeginEmptyDrain(id)
	if !ok {
		t.Fatal("missing synthetic drain")
	}
	defer room.ChatCache.ClearChat(id)
	defer room.ChatCache.EndEmptyDrain(id, token)
	for _, force := range []bool{false, true} {
		tr := &utils.PlayerCache{TrackID: "fixture"}
		queued, err := enqueueTrack(nil, nil, id, tr, force)
		if !queued || !errors.Is(err, session.ErrVCCleanupPending) || tr.QueueEntryID != "" || room.ChatCache.GetQueueLength(id) != 0 {
			t.Fatal("ordinary or forced enqueue mutated closed queue")
		}
	}
}
