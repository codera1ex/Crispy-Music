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
	"time"
)

func setupStartedRoom(t *testing.T, chatID int64, playerCount int, roles map[int64]Role) (*GameRoom, *mockDispatcher) {
	t.Helper()
	disp := newMockDispatcher()
	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	cfg.MaxPlayers = 20
	cfg.KamikazeDuration = 100 * time.Millisecond
	room := NewGameRoom(chatID, 1, "testbot", cfg, disp)
	for uid := int64(1); uid <= int64(playerCount); uid++ {
		if _, err := room.Join(uid, "P"+string(rune('0'+uid)), ""); err != nil {
			t.Fatalf("Join(%d): %v", uid, err)
		}
	}
	if err := room.Start(1, true); err != nil {
		t.Fatalf("Start: %v", err)
	}
	room.mu.Lock()
	for uid, role := range roles {
		if p := room.players[uid]; p != nil {
			p.Role = role
			p.Team = GetTeam(role)
		}
	}
	room.mu.Unlock()
	return room, disp
}

func TestAll16RolesUniqueAndPoolScaling(t *testing.T) {
	all := AllRoles()
	if len(all) != 16 {
		t.Fatalf("expected 16 roles in AllRoles(), got %d", len(all))
	}
	seen := make(map[Role]bool, 16)
	for _, r := range all {
		if seen[r] {
			t.Fatalf("duplicate role in AllRoles(): %s", r)
		}
		seen[r] = true
	}
	for n := 4; n <= 16; n++ {
		pool := GetRolesPool(n)
		if len(pool) != n {
			t.Fatalf("GetRolesPool(%d) returned %d roles", n, len(pool))
		}
	}
}

func TestSergeantReceivesIntelAndPromotesOnDeathAndLeave(t *testing.T) {
	room, disp := setupStartedRoom(t, -2001, 5, map[int64]Role{
		1: RoleMafia,
		2: RoleDetective,
		3: RoleSergeant,
		4: RoleTown,
		5: RoleTown,
	})
	defer room.cancel()

	room.mu.Lock()
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{
		2: {Action: ActionDetectiveCheck, TargetID: 1},
		1: {Action: ActionMafiaKill, TargetID: 2},
	}
	room.mu.Unlock()

	room.EndNight()

	var sgtIntel, sgtPromo bool
	for _, dm := range disp.dms {
		if dm.userID == 3 && strings.Contains(dm.text, "Sergeant Intel") && strings.Contains(dm.text, "MAFIA!") {
			sgtIntel = true
		}
		if dm.userID == 3 && strings.Contains(dm.text, "Promoted to Acting Detective") {
			sgtPromo = true
		}
	}
	if !sgtIntel || !sgtPromo {
		t.Fatalf("expected Sergeant intel (%v) and promotion (%v) DMs", sgtIntel, sgtPromo)
	}
	if room.players[3].Role != RoleDetective {
		t.Fatalf("expected Sergeant promoted to RoleDetective, got %s", room.players[3].Role)
	}

	// Also verify promotion when Detective uses /leave.
	room2, disp2 := setupStartedRoom(t, -2002, 5, map[int64]Role{
		1: RoleMafia,
		2: RoleDetective,
		3: RoleSergeant,
		4: RoleTown,
		5: RoleTown,
	})
	defer room2.cancel()

	if _, err := room2.Leave(2); err != nil {
		t.Fatalf("Leave(Detective): %v", err)
	}
	if room2.players[3].Role != RoleDetective {
		t.Fatalf("expected Sergeant promoted on Detective /leave, got %s", room2.players[3].Role)
	}
	foundPromo := false
	for _, dm := range disp2.dms {
		if dm.userID == 3 && strings.Contains(dm.text, "Promoted to Acting Detective") {
			foundPromo = true
		}
	}
	if !foundPromo {
		t.Fatalf("expected promotion DM on Detective /leave")
	}
}

func TestMayorDoubleVoteInNominationAndJudgement(t *testing.T) {
	room, _ := setupStartedRoom(t, -2003, 4, map[int64]Role{
		1: RoleMafia,
		2: RoleMayor,
		3: RoleTown,
		4: RoleTown,
	})
	defer room.cancel()

	room.mu.Lock()
	room.phase = PhaseVote
	// Mayor (2) votes for player 1 (weight 2); player 1 votes for player 3 (weight 1).
	room.votes = map[int64]int64{
		2: 1,
		1: 3,
	}
	room.mu.Unlock()

	room.EndVote()
	if room.phase != PhaseDefense || room.nominatedID != 1 {
		t.Fatalf("expected Mayor 2x vote to nominate player 1 into PhaseDefense, got phase=%s nom=%d", room.phase, room.nominatedID)
	}

	room.mu.Lock()
	room.phase = PhaseJudgement
	// Mayor (2) votes Guilty (weight 2); player 3 votes Innocent (weight 1).
	room.defenseVotes = map[int64]Verdict{
		2: VerdictGuilty,
		3: VerdictInnocent,
	}
	room.mu.Unlock()

	room.EndJudgement()
	if room.players[1].Alive {
		t.Fatalf("expected Mayor 2x Guilty vote to execute player 1")
	}
}

func TestJournalistTwoStepCompareLawyerCoverFakeIDAndEscortBlock(t *testing.T) {
	ctx := context.Background()
	bs := NewBuffStore(nil)
	_, _ = bs.GrantBuff(ctx, 1, BuffFakeID, 1)

	disp := newMockDispatcher()
	cfg := DefaultConfig()
	cfg.MinPlayers = 5
	room := NewGameRoom(-2004, 1, "testbot", cfg, disp)
	room.SetBuffStore(bs)
	for uid := int64(1); uid <= 5; uid++ {
		_, _ = room.Join(uid, "P"+string(rune('0'+uid)), "")
	}
	if err := room.Start(1, true); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer room.cancel()

	room.mu.Lock()
	room.players[1].Role, room.players[1].Team = RoleMafia, TeamMafia
	room.players[2].Role, room.players[2].Team = RoleJournalist, TeamCivilian
	room.players[3].Role, room.players[3].Team = RoleLawyer, TeamCivilian
	room.players[4].Role, room.players[4].Team = RoleEscort, TeamCivilian
	room.players[5].Role, room.players[5].Team = RoleTown, TeamCivilian
	room.phase = PhaseNight
	room.mu.Unlock()

	// Two-step flow: pick 1 -> reset -> pick 1 -> reject duplicate/self -> pick 5.
	if _, _, done, err := room.SelectJournalistPick(2, "1", 1); err != nil || done {
		t.Fatalf("step 1 failed: done=%v err=%v", done, err)
	}
	if _, _, done, err := room.SelectJournalistPick(2, "reset", 0); err != nil || done {
		t.Fatalf("reset failed: done=%v err=%v", done, err)
	}
	if _, _, _, err := room.SelectJournalistPick(2, "1", 1); err != nil {
		t.Fatalf("re-pick 1 failed: %v", err)
	}
	if _, _, _, err := room.SelectJournalistPick(2, "2", 1); err == nil {
		t.Fatalf("expected error picking same player twice")
	}
	if _, _, _, err := room.SelectJournalistPick(2, "2", 2); err == nil {
		t.Fatalf("expected error picking self")
	}
	if _, _, done, err := room.SelectJournalistPick(2, "2", 5); err != nil || !done {
		t.Fatalf("step 2 failed: done=%v err=%v", done, err)
	}

	// Night 1: Lawyer covers player 1 -> Same team, and FakeID is NOT consumed.
	room.mu.Lock()
	room.nightActions[3] = NightAction{Action: ActionLawyerDefend, TargetID: 1}
	room.mu.Unlock()
	room.EndNight()

	foundSame1 := false
	for _, dm := range disp.dms {
		if dm.userID == 2 && strings.Contains(dm.text, "Journalist Comparison") && strings.Contains(dm.text, "Same team") {
			foundSame1 = true
		}
	}
	if !foundSame1 {
		t.Fatalf("expected Same team under Lawyer cover, got %+v", disp.dms)
	}
	inv, _ := bs.GetInventory(ctx, 1)
	if inv.FakeID != 1 {
		t.Fatalf("expected FakeID preserved when Lawyer covered target, got %d", inv.FakeID)
	}

	// Night 2: No Lawyer cover, FakeID masks Mafia -> Same team & consumes FakeID.
	disp.mu.Lock()
	disp.dms = nil
	disp.mu.Unlock()
	room.mu.Lock()
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{}
	room.mu.Unlock()
	if _, err := room.SubmitJournalistAction(2, 1, 5); err != nil {
		t.Fatalf("SubmitJournalistAction: %v", err)
	}
	room.EndNight()

	foundSame2 := false
	for _, dm := range disp.dms {
		if dm.userID == 2 && strings.Contains(dm.text, "Journalist Comparison") && strings.Contains(dm.text, "Same team") {
			foundSame2 = true
		}
	}
	if !foundSame2 {
		t.Fatalf("expected Same team under FakeID, got %+v", disp.dms)
	}
	inv, _ = bs.GetInventory(ctx, 1)
	if inv.FakeID != 0 {
		t.Fatalf("expected FakeID consumed, got %d", inv.FakeID)
	}

	// Night 3: Escort blocks Journalist -> no comparison DM.
	disp.mu.Lock()
	disp.dms = nil
	disp.mu.Unlock()
	room.mu.Lock()
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{
		4: {Action: ActionEscortBlock, TargetID: 2},
	}
	room.mu.Unlock()
	if _, err := room.SubmitJournalistAction(2, 1, 5); err != nil {
		t.Fatalf("SubmitJournalistAction: %v", err)
	}
	room.EndNight()
	for _, dm := range disp.dms {
		if dm.userID == 2 && strings.Contains(dm.text, "Journalist Comparison") {
			t.Fatalf("expected Escort block to prevent Journalist comparison DM")
		}
	}
}

func TestLucky50PercentSavePreservesShieldAndCapsAtOne(t *testing.T) {
	ctx := context.Background()
	bs := NewBuffStore(nil)
	_, _ = bs.GrantBuff(ctx, 2, BuffProtection, 1)

	disp := newMockDispatcher()
	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	room := NewGameRoom(-2005, 1, "testbot", cfg, disp)
	room.SetBuffStore(bs)
	room.SetLuckyRNG(func() float64 { return 0.1 })
	for uid := int64(1); uid <= 4; uid++ {
		_, _ = room.Join(uid, "P"+string(rune('0'+uid)), "")
	}
	if err := room.Start(1, true); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer room.cancel()

	room.mu.Lock()
	room.players[1].Role, room.players[1].Team = RoleMafia, TeamMafia
	room.players[2].Role, room.players[2].Team = RoleLucky, TeamCivilian
	room.players[3].Role, room.players[3].Team = RoleTown, TeamCivilian
	room.players[4].Role, room.players[4].Team = RoleTown, TeamCivilian
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{
		1: {Action: ActionMafiaKill, TargetID: 2},
	}
	room.mu.Unlock()

	// Night 1: Lucky fires (<0.5), preserves Protection buff!
	room.EndNight()
	if !room.players[2].Alive || !room.players[2].LuckyEscapeUsed {
		t.Fatalf("expected Lucky to survive night 1 and mark LuckyEscapeUsed")
	}
	inv, _ := bs.GetInventory(ctx, 2)
	if inv.Protection != 1 {
		t.Fatalf("expected Protection buff preserved when Lucky fired, got %d", inv.Protection)
	}

	// Night 2: Lucky already used -> falls back to Protection buff!
	room.mu.Lock()
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{
		1: {Action: ActionMafiaKill, TargetID: 2},
	}
	room.mu.Unlock()
	room.EndNight()
	if !room.players[2].Alive {
		t.Fatalf("expected Protection buff to save Lucky on night 2")
	}
	inv, _ = bs.GetInventory(ctx, 2)
	if inv.Protection != 0 {
		t.Fatalf("expected Protection buff consumed on night 2, got %d", inv.Protection)
	}

	// Night 3: Both used -> dies.
	room.mu.Lock()
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{
		1: {Action: ActionMafiaKill, TargetID: 2},
	}
	room.mu.Unlock()
	room.EndNight()
	if room.players[2].Alive {
		t.Fatalf("expected Lucky to die on night 3 after both Lucky and Protection used")
	}
}

func TestKamikazeRevengeOnLynchTimeoutAndLeaveSafety(t *testing.T) {
	// 1. Night kill does NOT trigger Kamikaze revenge.
	room1, _ := setupStartedRoom(t, -2006, 4, map[int64]Role{
		1: RoleMafia,
		2: RoleKamikaze,
		3: RoleTown,
		4: RoleTown,
	})
	defer room1.cancel()
	room1.mu.Lock()
	room1.phase = PhaseNight
	room1.nightActions = map[int64]NightAction{1: {Action: ActionMafiaKill, TargetID: 2}}
	room1.mu.Unlock()
	room1.EndNight()
	if room1.phase == PhaseKamikaze {
		t.Fatalf("night kill must not trigger PhaseKamikaze")
	}

	// 2. Day lynch triggers PhaseKamikaze; dragging last Mafia triggers Town win.
	room2, _ := setupStartedRoom(t, -2007, 4, map[int64]Role{
		1: RoleMafia,
		2: RoleKamikaze,
		3: RoleTown,
		4: RoleTown,
	})
	defer room2.cancel()
	room2.mu.Lock()
	room2.phase = PhaseJudgement
	room2.nominatedID = 2
	room2.defenseVotes = map[int64]Verdict{1: VerdictGuilty, 3: VerdictGuilty}
	room2.mu.Unlock()
	room2.EndJudgement()
	if room2.phase != PhaseKamikaze {
		t.Fatalf("expected PhaseKamikaze after lynching Kamikaze, got %s", room2.phase)
	}
	if _, err := room2.SubmitKamikazeRevenge(2, 1); err != nil {
		t.Fatalf("SubmitKamikazeRevenge: %v", err)
	}
	if room2.phase != PhaseEnded || room2.winnerTeam != TeamCivilian {
		t.Fatalf("expected Town win after Kamikaze dragged last Mafia, got phase=%s team=%s", room2.phase, room2.winnerTeam)
	}

	// 3. Timeout auto-skips cleanly.
	room3, _ := setupStartedRoom(t, -2008, 5, map[int64]Role{
		1: RoleMafia,
		2: RoleKamikaze,
		3: RoleTown,
		4: RoleTown,
		5: RoleTown,
	})
	defer room3.cancel()
	room3.mu.Lock()
	room3.phase = PhaseJudgement
	room3.nominatedID = 2
	room3.defenseVotes = map[int64]Verdict{1: VerdictGuilty, 3: VerdictGuilty}
	room3.mu.Unlock()
	room3.EndJudgement()
	room3.ResolveKamikazeTimeout()
	if room3.phase != PhaseNight {
		t.Fatalf("expected PhaseNight after Kamikaze timeout, got %s", room3.phase)
	}

	// 4. /leave during PhaseKamikaze aborts timer cleanly without panic.
	room4, _ := setupStartedRoom(t, -2009, 5, map[int64]Role{
		1: RoleMafia,
		2: RoleKamikaze,
		3: RoleTown,
		4: RoleTown,
		5: RoleTown,
	})
	defer room4.cancel()
	room4.mu.Lock()
	room4.phase = PhaseJudgement
	room4.nominatedID = 2
	room4.defenseVotes = map[int64]Verdict{1: VerdictGuilty, 3: VerdictGuilty}
	room4.mu.Unlock()
	room4.EndJudgement()
	if _, err := room4.Leave(2); err != nil {
		t.Fatalf("Leave(Kamikaze) during PhaseKamikaze: %v", err)
	}
	if room4.phase != PhaseNight {
		t.Fatalf("expected PhaseNight after Kamikaze /leave, got %s", room4.phase)
	}
}

func TestSuicideSoloWinOnLynchOverridesAndNoWinOnNightOrKamikaze(t *testing.T) {
	// Night kill of Suicide does NOT win.
	room1, _ := setupStartedRoom(t, -2010, 4, map[int64]Role{
		1: RoleMafia,
		2: RoleSuicide,
		3: RoleTown,
		4: RoleTown,
	})
	defer room1.cancel()
	room1.mu.Lock()
	room1.phase = PhaseNight
	room1.nightActions = map[int64]NightAction{1: {Action: ActionMafiaKill, TargetID: 2}}
	room1.mu.Unlock()
	room1.EndNight()
	if room1.winnerName == "Suicide" {
		t.Fatalf("night kill must not trigger Suicide win")
	}

	// Day lynch of Suicide triggers immediate solo win, overriding Mafia/Town win.
	bs := NewBuffStore(nil)
	room2, _ := setupStartedRoom(t, -2011, 4, map[int64]Role{
		1: RoleMafia,
		2: RoleSuicide,
		3: RoleTown,
		4: RoleTown,
	})
	room2.SetBuffStore(bs)
	defer room2.cancel()
	room2.mu.Lock()
	room2.phase = PhaseJudgement
	room2.nominatedID = 2
	room2.defenseVotes = map[int64]Verdict{1: VerdictGuilty, 3: VerdictGuilty}
	room2.mu.Unlock()
	room2.EndJudgement()
	if room2.phase != PhaseEnded || room2.winnerName != "Suicide" {
		t.Fatalf("expected Suicide solo win on lynch, got phase=%s winner=%s", room2.phase, room2.winnerName)
	}
	stSuicide, _ := bs.GetStats(context.Background(), 2)
	stTown, _ := bs.GetStats(context.Background(), 3)
	if stSuicide.Wins != 1 || stTown.Wins != 0 {
		t.Fatalf("expected only Suicide credited with win, got suicide=%+v town=%+v", stSuicide, stTown)
	}
}

func TestActiveRoleBuffWorksAcross16Roles(t *testing.T) {
	ctx := context.Background()
	bs := NewBuffStore(nil)
	if _, err := bs.GrantBuff(ctx, 1, BuffActiveRole, 1); err != nil {
		t.Fatalf("GrantBuff: %v", err)
	}
	disp := newMockDispatcher()
	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	cfg.MaxPlayers = 16
	room := NewGameRoom(-2012, 1, "testbot", cfg, disp)
	room.SetBuffStore(bs)
	for uid := int64(1); uid <= 12; uid++ {
		if _, err := room.Join(uid, "P", ""); err != nil {
			t.Fatalf("Join(%d): %v", uid, err)
		}
	}
	if err := room.Start(1, true); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer room.cancel()

	if room.players[1].Role == RoleTown {
		t.Fatalf("expected ActiveRole buff to assign non-RoleTown role")
	}
	inv, _ := bs.GetInventory(ctx, 1)
	if inv.ActiveRole != 0 {
		t.Fatalf("expected ActiveRole buff consumed, got %d", inv.ActiveRole)
	}
}
