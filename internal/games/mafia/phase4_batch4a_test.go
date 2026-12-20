package mafia

import (
	"errors"
	"testing"
)

func TestOldMafiaRoundCallbackCannotMutateNextRound(t *testing.T) {
	r := NewGameRoom(-100501, 1, "", fastTestConfig(), newMockDispatcher())
	r.mu.Lock()
	r.phase = PhaseVote
	r.round = 4
	r.players[1] = &Player{ID: 1, Name: "A", Alive: true, Role: RoleTown}
	r.players[2] = &Player{ID: 2, Name: "B", Alive: true, Role: RoleTown}
	r.playerOrder = []int64{1, 2}
	oldNonce := r.callbackNonceLocked()
	r.round++
	newNonce := r.callbackNonceLocked()
	r.mu.Unlock()

	if oldNonce == newNonce {
		t.Fatal("round nonce did not change")
	}
	if _, err := r.SubmitVoteForRound(oldNonce, 1, 2); !errors.Is(err, ErrStaleCallback) {
		t.Fatalf("old vote callback error = %v, want ErrStaleCallback", err)
	}
	r.mu.RLock()
	if len(r.votes) != 0 {
		t.Fatalf("old callback changed current vote state: %#v", r.votes)
	}
	r.mu.RUnlock()
}

func TestManagerRejectsJoiningSecondActiveLobby(t *testing.T) {
	m := NewManager(fastTestConfig())
	first, err := m.CreateRoom(-100510, 7, "", newMockDispatcher())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.JoinRoom(-100510, 42, "Player", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateRoom(-100511, 8, "", newMockDispatcher()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.JoinRoom(-100511, 42, "Player", ""); !errors.Is(err, ErrAlreadyInRoom) {
		t.Fatalf("second lobby join error = %v, want ErrAlreadyInRoom", err)
	}
	routed, ok := m.GetRoomForUser(42)
	if !ok || routed != first {
		t.Fatal("first room DM route was overwritten")
	}
}
