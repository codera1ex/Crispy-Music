/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package mafia

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedGroupMsg struct {
	chatID   int64
	text     string
	keyboard *InlineKeyboard
}

type recordedDM struct {
	userID   int64
	text     string
	keyboard *InlineKeyboard
}

type mockDispatcher struct {
	mu        sync.Mutex
	groupMsgs []recordedGroupMsg
	dms       []recordedDM
	failDMFor map[int64]bool
	ended     map[int64]bool
}

func newMockDispatcher() *mockDispatcher {
	return &mockDispatcher{
		failDMFor: make(map[int64]bool),
		ended:     make(map[int64]bool),
	}
}

func (m *mockDispatcher) SendGroupMessage(chatID int64, htmlText string, keyboard *InlineKeyboard) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.groupMsgs = append(m.groupMsgs, recordedGroupMsg{chatID: chatID, text: htmlText, keyboard: keyboard})
}

func (m *mockDispatcher) SendDM(userID int64, htmlText string, keyboard *InlineKeyboard) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failDMFor[userID] {
		return errors.New("user has not started bot")
	}
	m.dms = append(m.dms, recordedDM{userID: userID, text: htmlText, keyboard: keyboard})
	return nil
}

func (m *mockDispatcher) OnGameEnded(chatID int64, _ []int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ended[chatID] = true
}

func (m *mockDispatcher) lastGroupMsgFor(chatID int64) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.groupMsgs) - 1; i >= 0; i-- {
		if m.groupMsgs[i].chatID == chatID {
			return m.groupMsgs[i].text
		}
	}
	return ""
}

func (m *mockDispatcher) dmsFor(userID int64) []recordedDM {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []recordedDM
	for _, dm := range m.dms {
		if dm.userID == userID {
			out = append(out, dm)
		}
	}
	return out
}

func fastTestConfig() Config {
	return Config{
		MinPlayers:           4,
		MaxPlayers:           12,
		RegistrationDuration: 5 * time.Second,
		StartDelay:           15 * time.Millisecond,
		MorningDuration:      15 * time.Millisecond,
		NightDuration:        5 * time.Second,
		DayDuration:          5 * time.Second,
		VoteDuration:         5 * time.Second,
		DefenseDuration:      5 * time.Second,
		JudgementDuration:    5 * time.Second,
		ShowRolesOnDeath:     true,
	}
}

func countRole(pool []Role, r Role) int {
	c := 0
	for _, item := range pool {
		if item == r {
			c++
		}
	}
	return c
}

func TestGetRolesPoolScaling(t *testing.T) {
	for n := 1; n <= 14; n++ {
		pool := GetRolesPool(n)
		if len(pool) != n {
			t.Fatalf("expected pool len %d, got %d", n, len(pool))
		}
	}

	p4 := GetRolesPool(4)
	if countRole(p4, RoleMafia) != 1 || countRole(p4, RoleDetective) != 1 || countRole(p4, RoleDoctor) != 1 || countRole(p4, RoleTown) != 1 {
		t.Fatalf("unexpected 4-player pool: %v", p4)
	}

	p8 := GetRolesPool(8)
	if countRole(p8, RoleMafia) != 2 || countRole(p8, RoleDon) != 1 || countRole(p8, RoleEscort) != 1 || countRole(p8, RoleManiac) != 1 {
		t.Fatalf("unexpected 8-player pool: %v", p8)
	}

	p12 := GetRolesPool(12)
	if countRole(p12, RoleMafia) != 3 || countRole(p12, RoleDon) != 1 || countRole(p12, RoleBodyguard) != 1 || countRole(p12, RoleLawyer) != 1 {
		t.Fatalf("unexpected 12-player pool: %v", p12)
	}

	if GetTeam(RoleMafia) != TeamMafia || GetTeam(RoleDon) != TeamMafia {
		t.Fatal("Mafia and Don must belong to TeamMafia")
	}
	if GetTeam(RoleManiac) != TeamNeutral {
		t.Fatal("Maniac must belong to TeamNeutral")
	}
	if GetTeam(RoleDoctor) != TeamCivilian || GetTeam(RoleBodyguard) != TeamCivilian {
		t.Fatal("Doctor and Bodyguard must belong to TeamCivilian")
	}
}

func TestStartDistributesRolesAlliesAndDMFallback(t *testing.T) {
	disp := newMockDispatcher()
	disp.failDMFor[103] = true // simulate user who never started DM with bot

	mgr := NewManager(fastTestConfig())
	room, err := mgr.CreateRoom(-1001, 101, "CrispyMusicBot", disp)
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	defer room.Shutdown()

	for i := int64(101); i <= 105; i++ {
		if _, _, err := mgr.JoinRoom(-1001, i, fmt.Sprintf("User%d", i), ""); err != nil {
			t.Fatalf("JoinRoom(%d) failed: %v", i, err)
		}
	}

	if err := room.Start(101, false); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	snap := room.Snapshot()
	if len(snap.Players) != 5 {
		t.Fatalf("expected 5 players, got %d", len(snap.Players))
	}

	// Verify Mafia & Don know each other in 5-player game (1 Mafia + 1 Don)
	for _, p := range snap.Players {
		if p.ID == 103 {
			continue
		}
		dms := disp.dmsFor(p.ID)
		if len(dms) == 0 {
			t.Fatalf("expected DM for player %d", p.ID)
		}
		if p.Team == TeamMafia && !strings.Contains(dms[0].text, "Mafia Allies") {
			t.Fatalf("expected Mafia ally reveal DM for %s (%d), got: %s", p.Role, p.ID, dms[0].text)
		}
	}

	// Verify fallback notice and deep-link button in group chat for user 103
	foundFallback := false
	foundDeepLink := false
	disp.mu.Lock()
	for _, gm := range disp.groupMsgs {
		if strings.Contains(gm.text, "Could not DM") && strings.Contains(gm.text, "User103") {
			foundFallback = true
			if gm.keyboard != nil && len(gm.keyboard.Rows) > 0 && len(gm.keyboard.Rows[0]) > 0 {
				if gm.keyboard.Rows[0][0].URL == "https://t.me/CrispyMusicBot?start=mafia" {
					foundDeepLink = true
				}
			}
			break
		}
	}
	disp.mu.Unlock()
	if !foundFallback {
		t.Fatal("expected group DM fallback notice for User103")
	}
	if !foundDeepLink {
		t.Fatal("expected DM deep-link URL button on fallback notice")
	}
}

func setupDeterministicRoom(t *testing.T, roles map[int64]Role) (*GameRoom, *mockDispatcher) {
	t.Helper()
	disp := newMockDispatcher()
	room := NewGameRoom(-2001, 1, "TestBot", fastTestConfig(), disp)
	for uid, role := range roles {
		room.players[uid] = &Player{
			ID:    uid,
			Name:  fmt.Sprintf("P%d", uid),
			Alive: true,
			Role:  role,
			Team:  GetTeam(role),
		}
		room.playerOrder = append(room.playerOrder, uid)
	}
	room.round = 1
	room.phase = PhaseDay
	return room, disp
}

func TestNightResolutionBlockHealBodyguardManiac(t *testing.T) {
	// Scenario 1: Escort blocks Mafia, Doctor heals Maniac victim, Bodyguard vs Mafia
	room, disp := setupDeterministicRoom(t, map[int64]Role{
		1: RoleMafia,
		2: RoleDon,
		3: RoleDoctor,
		4: RoleEscort,
		5: RoleBodyguard,
		6: RoleManiac,
		7: RoleDetective,
		8: RoleTown,
	})
	defer room.Shutdown()

	room.StartNight()

	// Escort (4) blocks Don (2)
	if _, err := room.SubmitNightAction(4, RoleEscort, 2); err != nil {
		t.Fatal(err)
	}
	// Mafia (1) targets Town (8)
	if _, err := room.SubmitNightAction(1, RoleMafia, 8); err != nil {
		t.Fatal(err)
	}
	// Don (2) targets Detective (7) - should be blocked!
	if _, err := room.SubmitNightAction(2, RoleDon, 7); err != nil {
		t.Fatal(err)
	}
	// Bodyguard (5) protects Town (8) -> Bodyguard should die instead of Town (8)!
	if _, err := room.SubmitNightAction(5, RoleBodyguard, 8); err != nil {
		t.Fatal(err)
	}
	// Maniac (6) targets Detective (7)
	if _, err := room.SubmitNightAction(6, RoleManiac, 7); err != nil {
		t.Fatal(err)
	}
	// Doctor (3) heals Detective (7) -> Detective survives!
	if _, err := room.SubmitNightAction(3, RoleDoctor, 7); err != nil {
		t.Fatal(err)
	}
	// Detective (7) checks Mafia (1)
	if _, err := room.SubmitNightAction(7, RoleDetective, 1); err != nil {
		t.Fatal(err)
	}

	room.EndNight()

	snap := room.Snapshot()
	aliveMap := make(map[int64]bool)
	for _, p := range snap.Players {
		aliveMap[p.ID] = p.Alive
	}

	if aliveMap[5] {
		t.Fatal("expected Bodyguard (5) to die protecting Town (8)")
	}
	if !aliveMap[8] {
		t.Fatal("expected Town (8) to survive via Bodyguard sacrifice")
	}
	if !aliveMap[7] {
		t.Fatal("expected Detective (7) to survive via Doctor heal")
	}

	// Detective (7) should have received MAFIA result for player 1
	detDMs := disp.dmsFor(7)
	foundCheck := false
	for _, dm := range detDMs {
		if strings.Contains(dm.text, "MAFIA!") {
			foundCheck = true
		}
	}
	if !foundCheck {
		t.Fatal("expected Detective to receive MAFIA! result DM")
	}

	// Don (2) was blocked so should NOT receive investigation DM
	donDMs := disp.dmsFor(2)
	for _, dm := range donDMs {
		if strings.Contains(dm.text, "Detective") {
			t.Fatal("blocked Don should not receive investigation DM")
		}
	}
}

func TestEscortDiesVisitingManiac(t *testing.T) {
	room, _ := setupDeterministicRoom(t, map[int64]Role{
		1: RoleMafia,
		2: RoleEscort,
		3: RoleManiac,
		4: RoleTown,
		5: RoleTown,
	})
	defer room.Shutdown()

	room.StartNight()
	if _, err := room.SubmitNightAction(2, RoleEscort, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := room.SubmitNightAction(3, RoleManiac, 4); err != nil {
		t.Fatal(err)
	}
	room.EndNight()

	snap := room.Snapshot()
	for _, p := range snap.Players {
		if p.ID == 2 && p.Alive {
			t.Fatal("expected Escort to die when visiting Maniac")
		}
		if p.ID == 4 && !p.Alive {
			t.Fatal("expected Maniac to be blocked by Escort and not kill Town (4)")
		}
	}
}

func TestVotingSkipTieDefenseAndJudgement(t *testing.T) {
	room, disp := setupDeterministicRoom(t, map[int64]Role{
		1: RoleMafia,
		2: RoleDetective,
		3: RoleDoctor,
		4: RoleTown,
	})
	defer room.Shutdown()

	// 1. Tie vote -> goes to night
	room.startVote()
	_, _ = room.SubmitVote(1, 2)
	_, _ = room.SubmitVote(2, 1)
	room.EndVote()
	if room.Snapshot().Phase != PhaseNight {
		t.Fatalf("expected PhaseNight after tie vote, got %s", room.Snapshot().Phase)
	}
	if !strings.Contains(disp.lastGroupMsgFor(-2001), "Night 1") {
		t.Fatalf("expected Night 1 announcement")
	}

	// 2. Skip-only vote -> goes to night
	room.startVote()
	_, _ = room.SubmitVote(1, 0)
	_, _ = room.SubmitVote(2, 0)
	room.EndVote()
	if room.Snapshot().Phase != PhaseNight {
		t.Fatalf("expected PhaseNight after all-skip vote, got %s", room.Snapshot().Phase)
	}

	// 3. Majority nominates Mafia (1) -> Defense -> Judgement (Guilty) -> Town wins!
	room.startVote()
	_, _ = room.SubmitVote(2, 1)
	_, _ = room.SubmitVote(3, 1)
	_, _ = room.SubmitVote(4, 0)
	room.EndVote()

	if room.Snapshot().Phase != PhaseDefense {
		t.Fatalf("expected PhaseDefense, got %s", room.Snapshot().Phase)
	}
	room.StartJudgement()
	if room.Snapshot().Phase != PhaseJudgement {
		t.Fatalf("expected PhaseJudgement, got %s", room.Snapshot().Phase)
	}
	_, _ = room.SubmitDefenceVote(2, VerdictGuilty)
	_, _ = room.SubmitDefenceVote(3, VerdictGuilty)
	_, _ = room.SubmitDefenceVote(4, VerdictInnocent)
	room.EndJudgement()

	snap := room.Snapshot()
	if snap.Phase != PhaseEnded {
		t.Fatalf("expected PhaseEnded after executing last Mafia, got %s", snap.Phase)
	}
	if snap.WinnerTeam != TeamCivilian || snap.WinnerName != "Town" {
		t.Fatalf("expected Town win, got team=%s name=%s", snap.WinnerTeam, snap.WinnerName)
	}
}

func TestWinConditionsMafiaAndManiac(t *testing.T) {
	// Mafia >= Civilian -> Mafia wins
	roomMafia, _ := setupDeterministicRoom(t, map[int64]Role{
		1: RoleMafia,
		2: RoleDon,
		3: RoleTown,
		4: RoleDoctor,
	})
	defer roomMafia.Shutdown()
	roomMafia.players[3].Alive = false // 2 Mafia vs 1 Town
	ended, _, _, _ := roomMafia.checkWinLocked()
	if !ended || roomMafia.winnerTeam != TeamMafia {
		t.Fatalf("expected Mafia win when mafia >= town, got ended=%v team=%s", ended, roomMafia.winnerTeam)
	}

	// Maniac alone -> Maniac wins
	roomManiac, _ := setupDeterministicRoom(t, map[int64]Role{
		1: RoleMafia,
		2: RoleManiac,
		3: RoleTown,
		4: RoleDoctor,
	})
	defer roomManiac.Shutdown()
	roomManiac.players[1].Alive = false
	roomManiac.players[3].Alive = false
	roomManiac.players[4].Alive = false
	ended, _, _, _ = roomManiac.checkWinLocked()
	if !ended || roomManiac.winnerTeam != TeamNeutral {
		t.Fatalf("expected Maniac solo win, got ended=%v team=%s", ended, roomManiac.winnerTeam)
	}
}

func TestConcurrentChatIsolationAndCancel(t *testing.T) {
	disp := newMockDispatcher()
	mgr := NewManager(fastTestConfig())

	var wg sync.WaitGroup
	for c := int64(1); c <= 5; c++ {
		chatID := -5000 - c
		wg.Add(1)
		go func(cid, starter int64) {
			defer wg.Done()
			room, err := mgr.CreateRoom(cid, starter, "Bot", disp)
			if err != nil {
				t.Errorf("CreateRoom(%d) failed: %v", cid, err)
				return
			}
			for u := int64(0); u < 4; u++ {
				uid := starter*100 + u
				if _, _, err := mgr.JoinRoom(cid, uid, fmt.Sprintf("P%d", uid), ""); err != nil {
					t.Errorf("JoinRoom(%d, %d) failed: %v", cid, uid, err)
				}
			}
			if err := room.Start(starter*100, true); err != nil {
				t.Errorf("Start(%d) failed: %v", cid, err)
			}
			if err := room.Cancel(starter*100, true); err != nil {
				t.Errorf("Cancel(%d) failed: %v", cid, err)
			}
		}(chatID, c)
	}
	wg.Wait()

	for c := int64(1); c <= 5; c++ {
		chatID := -5000 - c
		if _, ok := mgr.GetRoom(chatID); ok {
			t.Fatalf("expected room %d to be removed after Cancel", chatID)
		}
	}
}

func TestLawyerNightActionAndSacrifice(t *testing.T) {
	if code := ActionCodeForRole(RoleLawyer); code != "lawyer" {
		t.Fatalf("expected lawyer action code, got %q", code)
	}
	if role, ok := RoleFromActionCode("lawyer"); !ok || role != RoleLawyer {
		t.Fatalf("expected RoleLawyer from action code, got %v %v", role, ok)
	}

	room, disp := setupDeterministicRoom(t, map[int64]Role{
		1: RoleMafia,
		2: RoleLawyer,
		3: RoleTown,
		4: RoleDoctor,
	})
	defer room.Shutdown()

	room.StartNight()
	if _, err := room.SubmitNightAction(2, RoleLawyer, 3); err != nil {
		t.Fatalf("Lawyer SubmitNightAction failed: %v", err)
	}
	room.EndNight()

	room.startVote()
	_, _ = room.SubmitVote(1, 3)
	_, _ = room.SubmitVote(4, 3)
	room.EndVote()

	snap := room.Snapshot()
	if snap.Phase != PhaseNight {
		t.Fatalf("expected PhaseNight after Lawyer sacrifice, got %s", snap.Phase)
	}
	for _, p := range snap.Players {
		if p.ID == 2 && p.Alive {
			t.Fatal("expected Lawyer (2) to die sacrificing for ward (3)")
		}
		if p.ID == 3 && !p.Alive {
			t.Fatal("expected ward (3) to survive Lawyer sacrifice")
		}
	}
	if !strings.Contains(disp.lastGroupMsgFor(-2001), "Night 2") {
		t.Fatalf("expected Night 2 announcement after Lawyer sacrifice")
	}
}

func TestSubmitDefenceVoteRejectsSelfAndDead(t *testing.T) {
	room, _ := setupDeterministicRoom(t, map[int64]Role{
		1: RoleMafia,
		2: RoleDetective,
		3: RoleDoctor,
		4: RoleTown,
	})
	defer room.Shutdown()

	room.players[4].Alive = false

	room.startVote()
	_, _ = room.SubmitVote(2, 1)
	_, _ = room.SubmitVote(3, 1)
	room.EndVote()
	room.StartJudgement()

	if _, err := room.SubmitDefenceVote(1, VerdictInnocent); !errors.Is(err, ErrCannotVoteSelf) {
		t.Fatalf("expected ErrCannotVoteSelf for nominated player, got %v", err)
	}
	if _, err := room.SubmitDefenceVote(4, VerdictGuilty); !errors.Is(err, ErrPlayerNotAlive) {
		t.Fatalf("expected ErrPlayerNotAlive for dead player, got %v", err)
	}
	if _, err := room.SubmitDefenceVote(999, VerdictGuilty); !errors.Is(err, ErrPlayerNotAlive) {
		t.Fatalf("expected ErrPlayerNotAlive for non-participant, got %v", err)
	}
}

func TestSmallGroupTimerScaling(t *testing.T) {
	base := 30 * time.Second
	if got := scaleSmallGroupDuration(base, 4); got != 20*time.Second {
		t.Fatalf("expected 20s for 4 alive players, got %v", got)
	}
	if got := scaleSmallGroupDuration(base, 6); got != 20*time.Second {
		t.Fatalf("expected 20s for 6 alive players, got %v", got)
	}
	if got := scaleSmallGroupDuration(base, 7); got != 30*time.Second {
		t.Fatalf("expected 30s for 7 alive players, got %v", got)
	}

	room, _ := setupDeterministicRoom(t, map[int64]Role{
		1: RoleMafia,
		2: RoleDetective,
		3: RoleDoctor,
		4: RoleTown,
	})
	defer room.Shutdown()
	room.cfg.VoteDuration = 30 * time.Second
	room.cfg.DefenseDuration = 30 * time.Second

	room.mu.RLock()
	voteDur := room.effectiveVoteDurationLocked()
	defDur := room.effectiveDefenseDurationLocked()
	room.mu.RUnlock()

	if voteDur != 20*time.Second || defDur != 20*time.Second {
		t.Fatalf("expected 20s scaled vote/defense for 4-player room, got vote=%v def=%v", voteDur, defDur)
	}
}

func TestOnGameEndedHookWinVsCancelAndSmallLobby(t *testing.T) {
	disp := newMockDispatcher()
	mgr := NewManager(fastTestConfig())

	var mu sync.Mutex
	var results []GameResult
	mgr.SetOnGameEnded(func(res GameResult) {
		mu.Lock()
		results = append(results, res)
		mu.Unlock()
	})

	// 1. Normal win (4 players) -> Cancelled=false, deterministic GameID, WinnerIDs populated
	room1, err := mgr.CreateRoom(-6001, 1, "Bot", disp)
	if err != nil {
		t.Fatal(err)
	}
	for uid := int64(1); uid <= 4; uid++ {
		if _, _, err := mgr.JoinRoom(-6001, uid, fmt.Sprintf("U%d", uid), ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := room1.Start(1, false); err != nil {
		t.Fatal(err)
	}
	// Force deterministic roles for quick judgement win
	room1.mu.Lock()
	var mafiaID int64
	var townIDs []int64
	for _, uid := range room1.playerOrder {
		if room1.players[uid].Team == TeamMafia {
			mafiaID = uid
		} else {
			townIDs = append(townIDs, uid)
		}
	}
	room1.mu.Unlock()

	room1.startVote()
	for _, tid := range townIDs {
		_, _ = room1.SubmitVote(tid, mafiaID)
	}
	room1.EndVote()
	room1.StartJudgement()
	for _, tid := range townIDs {
		_, _ = room1.SubmitDefenceVote(tid, VerdictGuilty)
	}
	room1.EndJudgement()

	// 2. Cancelled game -> Cancelled=true, WinnerIDs empty
	room2, err := mgr.CreateRoom(-6002, 10, "Bot", disp)
	if err != nil {
		t.Fatal(err)
	}
	for uid := int64(10); uid <= 13; uid++ {
		_, _, _ = mgr.JoinRoom(-6002, uid, fmt.Sprintf("U%d", uid), "")
	}
	if err := room2.Cancel(10, false); err != nil {
		t.Fatal(err)
	}

	// 3. Small lobby (<4 players) -> PlayerCount < 4
	smallCfg := fastTestConfig()
	smallCfg.MinPlayers = 3
	smallMgr := NewManager(smallCfg)
	smallMgr.SetOnGameEnded(func(res GameResult) {
		mu.Lock()
		results = append(results, res)
		mu.Unlock()
	})
	room3, err := smallMgr.CreateRoom(-6003, 20, "Bot", disp)
	if err != nil {
		t.Fatal(err)
	}
	for uid := int64(20); uid <= 22; uid++ {
		_, _, _ = smallMgr.JoinRoom(-6003, uid, fmt.Sprintf("U%d", uid), "")
	}
	_ = room3.Start(20, false)
	room3.Shutdown()

	mu.Lock()
	defer mu.Unlock()
	if len(results) != 3 {
		t.Fatalf("expected 3 GameResult callbacks, got %d", len(results))
	}
	if results[0].Cancelled || results[0].GameID == "" || results[0].PlayerCount != 4 || len(results[0].WinnerIDs) == 0 {
		t.Fatalf("unexpected win GameResult: %+v", results[0])
	}
	if !results[1].Cancelled || len(results[1].WinnerIDs) != 0 {
		t.Fatalf("unexpected cancel GameResult: %+v", results[1])
	}
	if results[2].PlayerCount >= 4 {
		t.Fatalf("expected PlayerCount < 4 for small lobby, got %d", results[2].PlayerCount)
	}
}

func TestActiveStatsAndUserToChatCleanup(t *testing.T) {
	disp := newMockDispatcher()
	mgr := NewManager(fastTestConfig())

	var wg sync.WaitGroup
	for c := int64(1); c <= 3; c++ {
		chatID := -7000 - c
		wg.Add(1)
		go func(cid, idx int64) {
			defer wg.Done()
			if _, err := mgr.CreateRoom(cid, idx*100, "Bot", disp); err != nil {
				t.Errorf("CreateRoom(%d) failed: %v", cid, err)
				return
			}
			for u := int64(0); u < 4; u++ {
				uid := idx*100 + u
				if _, _, err := mgr.JoinRoom(cid, uid, fmt.Sprintf("P%d", uid), ""); err != nil {
					t.Errorf("JoinRoom(%d, %d) failed: %v", cid, uid, err)
				}
			}
		}(chatID, c)
	}
	wg.Wait()

	stats := mgr.ActiveStats()
	if stats.ActiveRooms != 3 || stats.ActivePlayers != 12 {
		t.Fatalf("expected ActiveRooms=3 ActivePlayers=12, got %+v", stats)
	}

	mgr.ShutdownAll()

	after := mgr.ActiveStats()
	if after.ActiveRooms != 0 || after.ActivePlayers != 0 {
		t.Fatalf("expected zero active stats after ShutdownAll, got %+v", after)
	}
	for c := int64(1); c <= 3; c++ {
		for u := int64(0); u < 4; u++ {
			uid := c*100 + u
			if _, ok := mgr.GetRoomForUser(uid); ok {
				t.Fatalf("expected userToChat entry for %d to be cleared", uid)
			}
		}
	}
}

func TestStartClosesRegistrationImmediately(t *testing.T) {
	disp := newMockDispatcher()
	cfg := fastTestConfig()
	cfg.StartDelay = 200 * time.Millisecond
	mgr := NewManager(cfg)

	room, err := mgr.CreateRoom(-8001, 1, "Bot", disp)
	if err != nil {
		t.Fatal(err)
	}
	defer room.Shutdown()

	for uid := int64(1); uid <= 4; uid++ {
		if _, _, err := mgr.JoinRoom(-8001, uid, fmt.Sprintf("P%d", uid), ""); err != nil {
			t.Fatal(err)
		}
	}

	if err := room.Start(1, false); err != nil {
		t.Fatal(err)
	}

	snap := room.Snapshot()
	if snap.Phase != PhaseMorning || snap.Round != 1 {
		t.Fatalf("expected PhaseMorning Round 1 immediately after Start, got phase=%s round=%d", snap.Phase, snap.Round)
	}
	if _, _, err := mgr.JoinRoom(-8001, 5, "LateUser", ""); !errors.Is(err, ErrNotRegistration) {
		t.Fatalf("expected ErrNotRegistration during StartDelay, got %v", err)
	}
	if err := room.Start(1, false); !errors.Is(err, ErrInvalidPhase) {
		t.Fatalf("expected ErrInvalidPhase on duplicate Start during StartDelay, got %v", err)
	}
}

func TestLeaveRegistrationAndActiveMatch(t *testing.T) {
	disp := newMockDispatcher()
	mgr := NewManager(fastTestConfig())

	room, err := mgr.CreateRoom(-9001, 1, "Bot", disp)
	if err != nil {
		t.Fatal(err)
	}
	for uid := int64(1); uid <= 5; uid++ {
		if _, _, err := mgr.JoinRoom(-9001, uid, fmt.Sprintf("P%d", uid), ""); err != nil {
			t.Fatal(err)
		}
	}

	// Leave during registration removes player and clears userToChat
	if _, err := mgr.LeaveRoom(-9001, 5); err != nil {
		t.Fatalf("LeaveRoom in registration failed: %v", err)
	}
	if len(room.Snapshot().Players) != 4 {
		t.Fatalf("expected 4 players after leave, got %d", len(room.Snapshot().Players))
	}
	if _, ok := mgr.GetRoomForUser(5); ok {
		t.Fatal("expected userToChat cleared for player 5")
	}

	// Start with 4 players; if the lone Mafia leaves, Town wins immediately
	if err := room.Start(1, false); err != nil {
		t.Fatal(err)
	}
	var mafiaID int64
	for _, p := range room.Snapshot().Players {
		if p.Team == TeamMafia {
			mafiaID = p.ID
			break
		}
	}
	if _, err := mgr.LeaveRoom(-9001, mafiaID); err != nil {
		t.Fatalf("LeaveRoom for active Mafia failed: %v", err)
	}
	if stats := mgr.ActiveStats(); stats.ActiveRooms != 0 {
		t.Fatalf("expected room to end when last Mafia left, got ActiveRooms=%d", stats.ActiveRooms)
	}
}
