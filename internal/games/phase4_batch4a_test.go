package games

import (
	"testing"
	"time"
)

func TestSetBoardMessageForGameRejectsLateBoardResponse(t *testing.T) {
	m := NewGameManager(time.Minute, time.Second)
	first, err := m.StartGame(-100401, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.EndGame(-100401); !ok {
		t.Fatal("expected first round to end")
	}
	second, err := m.StartGame(-100401, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.SetBoardMessage(-100401, first.GameID, 101, false) {
		t.Fatalf("late response from first round was accepted: first=%q second=%q", first.GameID, second.GameID)
	}
	if second.Ready || second.BoardMessageID != 0 {
		t.Fatal("late response changed the replacement round")
	}
	if !m.SetBoardMessage(-100401, second.GameID, 202, false) {
		t.Fatal("current round board response was rejected")
	}
}

func TestOldWordGridCallbackIdentityCannotMutateReplacementRound(t *testing.T) {
	m := NewGameManager(time.Minute, time.Second)
	first, err := m.StartGame(-100402, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.SetBoardMessage(-100402, first.GameID, 1, false)
	if _, ok := m.EndGameForGame(-100402, first.GameID); !ok {
		t.Fatal("expected first round to end")
	}
	second, err := m.StartGame(-100402, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.SetBoardMessage(-100402, second.GameID, 2, false)
	if _, ok := m.EndGameForGame(-100402, first.GameID); ok {
		t.Fatalf("old end callback ended replacement round: first=%q second=%q", first.GameID, second.GameID)
	}
	if _, _, _, _, ok := m.TryAcquireGridCommandForGame(-100402, first.GameID, 0); ok {
		t.Fatal("old refresh callback acquired replacement round")
	}
	if _, err := m.AcquireHintPurchaseForGame(-100402, 1, first.GameID, nil, nil); err == nil {
		t.Fatal("old hint callback reserved a hint in replacement round")
	}
	if !m.HasActiveGame(-100402) {
		t.Fatal("replacement round was unexpectedly ended")
	}
}

func TestDuelSettlementDoesNotBlockOtherChats(t *testing.T) {
	dm := NewDuelManager(nil, nil)
	dm.SetDurationsForTest(time.Minute, time.Minute)
	first, err := dm.CreateChallenge(-100410, 1, "A", 2, "B", "", 5, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dm.AcceptChallenge(-100410, first.ID, 2, "B", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	dm.SetSettlementRecorder(func(s *DuelSummary) error {
		if s.ChatID == -100410 {
			close(entered)
			<-release
		}
		return nil
	})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		dm.FinishDuel(-100410, first.ID, false)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("settlement recorder was not entered")
	}
	second, err := dm.CreateChallenge(-100411, 3, "C", 4, "D", "", 0, nil)
	if err != nil {
		close(release)
		t.Fatalf("unrelated duel create blocked/failed: %v", err)
	}
	active, err := dm.AcceptChallenge(-100411, second.ID, 4, "D", "", nil, nil)
	if err != nil {
		close(release)
		t.Fatalf("unrelated duel accept blocked/failed: %v", err)
	}
	if len(active.Game.TargetOrder) == 0 {
		close(release)
		t.Fatal("expected playable second duel")
	}
	if _, ok := dm.ProcessDuelGuess(-100411, 3, "C", active.Game.TargetOrder[0]); !ok {
		close(release)
		t.Fatal("unrelated duel guess blocked/failed")
	}
	close(release)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("first duel did not finish after settlement release")
	}
}
