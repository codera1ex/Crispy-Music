/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package mafia

import (
	"context"
	"strings"
	"testing"
)

type mockNotifyDispatcher struct {
	*mockDispatcher
	notified []int64
}

func (m *mockNotifyDispatcher) OnNotifyMePrompt(_ int64, userIDs []int64) {
	m.mu.Lock()
	m.notified = append(m.notified, userIDs...)
	m.mu.Unlock()
}

func TestRegistrationDeepLinkAndLobbyHTML(t *testing.T) {
	disp := newMockDispatcher()
	room := NewGameRoom(-100555, 1, "@CrispyMusicBot", DefaultConfig(), disp)
	_, _ = room.Join(1, "Alice", "alice")
	_, _ = room.Join(2, "Bob", "bob")

	kb := room.buildRegistrationKeyboardLocked()
	if kb == nil || len(kb.Rows) == 0 || kb.Rows[0][0].URL != "https://t.me/CrispyMusicBot?start=mafia_join_-100555" {
		t.Fatalf("unexpected registration deep-link button: %+v", kb)
	}
	lobbyHTML := room.RegistrationLobbyHTML()
	if !strings.Contains(lobbyHTML, "Alice") || !strings.Contains(lobbyHTML, "Bob") {
		t.Fatalf("expected joined players in RegistrationLobbyHTML, got %s", lobbyHTML)
	}
	room.cancel()
}

func TestDMVotingAndTwoStepLynchConfirmationPoll(t *testing.T) {
	disp := &mockNotifyDispatcher{mockDispatcher: newMockDispatcher()}
	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	room := NewGameRoom(-100556, 1, "CrispyMusicBot", cfg, disp)
	for uid := int64(1); uid <= 4; uid++ {
		_, _ = room.Join(uid, "Player"+string(rune('0'+uid)), "")
	}
	if err := room.Start(1, true); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer room.cancel()

	room.mu.Lock()
	room.players[1].Role, room.players[1].Team = RoleMafia, TeamMafia
	room.players[2].Role, room.players[2].Team = RoleTown, TeamCivilian
	room.players[3].Role, room.players[3].Team = RoleTown, TeamCivilian
	room.players[4].Role, room.players[4].Team = RoleTown, TeamCivilian
	room.mu.Unlock()

	disp.mu.Lock()
	disp.dms = nil
	disp.groupMsgs = nil
	disp.mu.Unlock()

	room.startVote()

	// Each alive player (4) should receive a DM voting prompt.
	if len(disp.dms) != 4 {
		t.Fatalf("expected 4 voting DMs, got %d", len(disp.dms))
	}

	_, _ = room.SubmitVote(2, 1)
	_, _ = room.SubmitVote(3, 1)
	room.EndVote()
	if room.Snapshot().Phase != PhaseDefense || room.Snapshot().NominatedID != 1 {
		t.Fatalf("expected PhaseDefense for player 1, got %+v", room.Snapshot())
	}

	room.StartJudgement()
	// Accused player 1 cannot vote.
	if _, err := room.SubmitDefenceVote(1, VerdictInnocent); err == nil {
		t.Fatal("expected accused player rejected in judgement poll")
	}

	// Player 2 votes No, then switches to Yes; player 3 votes Yes; player 4 votes No -> 2 👍 vs 1 👎 -> auto-resolves!
	_, _ = room.SubmitDefenceVote(2, VerdictInnocent)
	_, _ = room.SubmitDefenceVote(2, VerdictGuilty)
	yes, no := room.DefenceCounts()
	if yes != 1 || no != 0 {
		t.Fatalf("expected vote switch to yield 1 yes / 0 no, got %d / %d", yes, no)
	}
	_, _ = room.SubmitDefenceVote(3, VerdictGuilty)
	_, _ = room.SubmitDefenceVote(4, VerdictInnocent)

	if room.Snapshot().Phase != PhaseEnded {
		t.Fatalf("expected PhaseEnded after all eligible players voted and Mafia lynched, got %s", room.Snapshot().Phase)
	}

	foundPollResults := false
	foundRoleReveal := false
	disp.mu.Lock()
	for _, gm := range disp.groupMsgs {
		if strings.Contains(gm.text, "Poll results:") && strings.Contains(gm.text, "2 👍 | 1 👎") {
			foundPollResults = true
		}
		if strings.Contains(gm.text, "was a") && strings.Contains(gm.text, "Mafia") {
			foundRoleReveal = true
		}
	}
	disp.mu.Unlock()
	if !foundPollResults || !foundRoleReveal {
		t.Fatalf("expected poll results (%v) and role reveal (%v)", foundPollResults, foundRoleReveal)
	}
}

func TestNightActionFlavorDeduplication(t *testing.T) {
	room, disp := setupStartedRoom(t, -100557, 5, map[int64]Role{
		1: RoleMafia,
		2: RoleDon,
		3: RoleDoctor,
		4: RoleTown,
		5: RoleTown,
	})
	defer room.cancel()

	room.mu.Lock()
	room.phase = PhaseNight
	room.mu.Unlock()

	disp.mu.Lock()
	disp.groupMsgs = nil
	disp.mu.Unlock()

	_, _ = room.SubmitNightAction(1, RoleMafia, 4)
	_, _ = room.SubmitNightAction(2, RoleDon, 5)
	_, _ = room.SubmitNightAction(3, RoleDoctor, 4)

	mafiaFlavors := 0
	docFlavors := 0
	disp.mu.Lock()
	for _, gm := range disp.groupMsgs {
		if strings.Contains(gm.text, "Mafia chose a victim") {
			mafiaFlavors++
		}
		if strings.Contains(gm.text, "Doctor is heading out") {
			docFlavors++
		}
	}
	disp.mu.Unlock()
	if mafiaFlavors != 1 || docFlavors != 1 {
		t.Fatalf("expected 1 Mafia flavor and 1 Doctor flavor, got mafia=%d doc=%d", mafiaFlavors, docFlavors)
	}
}

func TestNotifyStoreLifecycle(t *testing.T) {
	ctx := context.Background()
	ns := NewNotifyStore(nil)
	_ = ns.Subscribe(ctx, -100999, 11)
	_ = ns.Subscribe(ctx, -100999, 22)
	_ = ns.Unsubscribe(ctx, -100999, 11)

	subs, err := ns.PopSubscribers(ctx, -100999)
	if err != nil || len(subs) != 1 || subs[0] != 22 {
		t.Fatalf("expected [22], got %v err=%v", subs, err)
	}
	subs2, _ := ns.PopSubscribers(ctx, -100999)
	if len(subs2) != 0 {
		t.Fatalf("expected empty after pop, got %v", subs2)
	}
}
