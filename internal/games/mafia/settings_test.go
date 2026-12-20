/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package mafia

import (
	"context"
	"testing"
	"time"
)

type mockNightMuteDispatcher struct {
	*mockDispatcher
	muteCalls   int
	unmuteCalls int
}

func (m *mockNightMuteDispatcher) OnNightMute(chatID int64) {
	m.mu.Lock()
	m.muteCalls++
	m.mu.Unlock()
}

func (m *mockNightMuteDispatcher) OnNightUnmute(chatID int64) {
	m.mu.Lock()
	m.unmuteCalls++
	m.mu.Unlock()
}

func TestRolesPoolBalance4To20(t *testing.T) {
	for n := 4; n <= 20; n++ {
		pool := GetRolesPool(n)
		if len(pool) != n {
			t.Fatalf("GetRolesPool(%d) length = %d", n, len(pool))
		}
		mafiaCount := countRole(pool, RoleMafia) + countRole(pool, RoleDon)
		townCount := 0
		for _, r := range pool {
			if GetTeam(r) == TeamCivilian {
				townCount++
			}
		}
		if mafiaCount >= townCount {
			t.Fatalf("GetRolesPool(%d) imbalanced at start: mafia=%d >= town=%d", n, mafiaCount, townCount)
		}
		// Even after 1 Town death on Night 1, Mafia must not immediately equal Town at 5, 7, or 12.
		if (n == 5 || n == 7 || n == 12) && mafiaCount >= townCount-1 {
			t.Fatalf("GetRolesPool(%d) loses after single Night 1 kill: mafia=%d town=%d", n, mafiaCount, townCount)
		}

		// Verify checkWinLocked does not trigger immediately at start.
		disp := newMockDispatcher()
		cfg := DefaultConfig()
		cfg.MinPlayers = 4
		cfg.MaxPlayers = 25
		room := NewGameRoom(-3000-int64(n), 1, "testbot", cfg, disp)
		for uid := int64(1); uid <= int64(n); uid++ {
			if _, err := room.Join(uid, "P", ""); err != nil {
				t.Fatalf("n=%d Join(%d): %v", n, uid, err)
			}
		}
		if err := room.Start(1, true); err != nil {
			t.Fatalf("n=%d Start: %v", n, err)
		}
		room.mu.Lock()
		ended, _, _, _ := room.checkWinLocked()
		room.mu.Unlock()
		room.cancel()
		if ended {
			t.Fatalf("GetRolesPool(%d) triggered immediate win at game start", n)
		}
	}
}

func TestGroupSettingsPersistenceAndRoomApplication(t *testing.T) {
	ctx := context.Background()
	ss := NewGroupSettingsStore(nil)
	const chatID int64 = -4001

	def, err := ss.GetGroupSettings(ctx, chatID)
	if err != nil {
		t.Fatalf("GetGroupSettings default: %v", err)
	}
	if !def.BuffsEnabled || def.NightMuteEnabled || def.DetectiveShootEnabled || def.PhaseSpeed != PhaseSpeedNormal {
		t.Fatalf("unexpected default settings: %+v", def)
	}

	def.BuffsEnabled = false
	def.NightMuteEnabled = true
	def.DetectiveShootEnabled = true
	def.PhaseSpeed = PhaseSpeedFast
	if err := ss.SaveGroupSettings(ctx, def); err != nil {
		t.Fatalf("SaveGroupSettings: %v", err)
	}

	mgr := NewManager(DefaultConfig())
	mgr.SetGroupSettingsStore(ss)
	room, err := mgr.CreateRoom(chatID, 1, "testbot", newMockDispatcher())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	defer room.cancel()

	if room.cfg.BuffsEnabled || !room.cfg.DetectiveShootEnabled || room.cfg.NightDuration != 35*time.Second {
		t.Fatalf("expected group settings applied to room config, got %+v", room.cfg)
	}
}

func TestDetectiveShootModeCapAndProtections(t *testing.T) {
	disp := newMockDispatcher()
	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	cfg.DetectiveShootEnabled = false
	room := NewGameRoom(-4002, 1, "testbot", cfg, disp)
	for uid := int64(1); uid <= 5; uid++ {
		_, _ = room.Join(uid, "P", "")
	}
	_ = room.Start(1, true)
	defer room.cancel()

	room.mu.Lock()
	room.players[1].Role, room.players[1].Team = RoleMafia, TeamMafia
	room.players[2].Role, room.players[2].Team = RoleDetective, TeamCivilian
	room.players[3].Role, room.players[3].Team = RoleDoctor, TeamCivilian
	room.players[4].Role, room.players[4].Team = RoleEscort, TeamCivilian
	room.players[5].Role, room.players[5].Team = RoleTown, TeamCivilian
	room.phase = PhaseNight
	room.mu.Unlock()

	// Disabled by default -> SetDetectiveShootMode(true) rejected.
	if _, _, err := room.SetDetectiveShootMode(2, true); err == nil {
		t.Fatalf("expected error switching to shoot mode when DetectiveShootEnabled=false")
	}

	// Enable shoot mode.
	room.mu.Lock()
	room.cfg.DetectiveShootEnabled = true
	room.mu.Unlock()

	if _, _, err := room.SetDetectiveShootMode(2, true); err != nil {
		t.Fatalf("SetDetectiveShootMode(true): %v", err)
	}

	// Escort blocks Detective -> shot does NOT fire and shot count stays 0.
	room.mu.Lock()
	room.nightActions[4] = NightAction{Action: ActionEscortBlock, TargetID: 2}
	room.mu.Unlock()
	if _, err := room.SubmitDetectiveShoot(2, 5); err != nil {
		t.Fatalf("SubmitDetectiveShoot: %v", err)
	}
	room.EndNight()
	if !room.players[5].Alive || room.players[2].DetectiveShotsUsed != 0 {
		t.Fatalf("expected Escort block to prevent shot & preserve shot count, alive=%v shots=%d", room.players[5].Alive, room.players[2].DetectiveShotsUsed)
	}

	// Night 2: Doctor heals target 5 -> shot absorbed, 1 shot consumed.
	room.mu.Lock()
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{
		3: {Action: ActionDoctorHeal, TargetID: 5},
	}
	room.mu.Unlock()
	if _, err := room.SubmitDetectiveShoot(2, 5); err != nil {
		t.Fatalf("SubmitDetectiveShoot: %v", err)
	}
	room.EndNight()
	if !room.players[5].Alive || room.players[2].DetectiveShotsUsed != 1 {
		t.Fatalf("expected Doctor to save target 5 and consume 1 shot, alive=%v shots=%d", room.players[5].Alive, room.players[2].DetectiveShotsUsed)
	}

	// Night 3: Unprotected target 5 -> killed, 2 shots consumed.
	room.mu.Lock()
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{}
	room.mu.Unlock()
	if _, err := room.SubmitDetectiveShoot(2, 5); err != nil {
		t.Fatalf("SubmitDetectiveShoot: %v", err)
	}
	room.EndNight()
	if room.players[5].Alive || room.players[2].DetectiveShotsUsed != 2 {
		t.Fatalf("expected target 5 killed and 2 shots used, alive=%v shots=%d", room.players[5].Alive, room.players[2].DetectiveShotsUsed)
	}

	// Night 4: Cap reached (2 shots) -> SetDetectiveShootMode(true) rejected.
	room.mu.Lock()
	room.phase = PhaseNight
	room.mu.Unlock()
	if _, _, err := room.SetDetectiveShootMode(2, true); err == nil {
		t.Fatalf("expected error switching to shoot mode after 2-shot cap")
	}
}

func TestNightMuteHandlerLifecycle(t *testing.T) {
	disp := &mockNightMuteDispatcher{mockDispatcher: newMockDispatcher()}
	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	room := NewGameRoom(-4003, 1, "testbot", cfg, disp)
	for uid := int64(1); uid <= 4; uid++ {
		_, _ = room.Join(uid, "P", "")
	}
	_ = room.Start(1, true)
	room.StartNight()
	room.EndNight()
	_ = room.Cancel(1, true)

	disp.mu.Lock()
	mutes := disp.muteCalls
	unmutes := disp.unmuteCalls
	disp.mu.Unlock()
	if mutes != 1 || unmutes < 1 {
		t.Fatalf("expected OnNightMute=1 and OnNightUnmute>=1, got mute=%d unmute=%d", mutes, unmutes)
	}
}

func TestJournalistFakeIDNotConsumedWhenResultUnchanged(t *testing.T) {
	ctx := context.Background()
	bs := NewBuffStore(nil)
	_, _ = bs.GrantBuff(ctx, 1, BuffFakeID, 1)

	disp := newMockDispatcher()
	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	room := NewGameRoom(-4004, 1, "testbot", cfg, disp)
	room.SetBuffStore(bs)
	for uid := int64(1); uid <= 4; uid++ {
		_, _ = room.Join(uid, "P", "")
	}
	if err := room.Start(1, true); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer room.cancel()

	room.mu.Lock()
	room.players[1].Role, room.players[1].Team = RoleMafia, TeamMafia
	room.players[2].Role, room.players[2].Team = RoleJournalist, TeamCivilian
	room.players[3].Role, room.players[3].Team = RoleManiac, TeamNeutral
	room.players[4].Role, room.players[4].Team = RoleTown, TeamCivilian
	room.phase = PhaseNight
	room.mu.Unlock()

	// Comparing Mafia (with FakeID) vs Maniac (Neutral): Different teams either way -> FakeID NOT consumed.
	if _, err := room.SubmitJournalistAction(2, 1, 3); err != nil {
		t.Fatalf("SubmitJournalistAction(1,3): %v", err)
	}
	room.EndNight()
	inv, _ := bs.GetInventory(ctx, 1)
	if inv.FakeID != 1 {
		t.Fatalf("expected FakeID preserved when comparison result unchanged, got %d", inv.FakeID)
	}

	// Comparing Mafia (with FakeID) vs Town: flips Different -> Same -> FakeID IS consumed.
	room.mu.Lock()
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{}
	room.mu.Unlock()
	if _, err := room.SubmitJournalistAction(2, 1, 4); err != nil {
		t.Fatalf("SubmitJournalistAction(1,4): %v", err)
	}
	room.EndNight()
	inv, _ = bs.GetInventory(ctx, 1)
	if inv.FakeID != 0 {
		t.Fatalf("expected FakeID consumed when comparison result flipped, got %d", inv.FakeID)
	}
}

func TestProtectionNotConsumedWhenHealedByDoctor(t *testing.T) {
	ctx := context.Background()
	bs := NewBuffStore(nil)
	_, _ = bs.GrantBuff(ctx, 2, BuffProtection, 1)

	disp := newMockDispatcher()
	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	room := NewGameRoom(-4005, 1, "testbot", cfg, disp)
	room.SetBuffStore(bs)
	for uid := int64(1); uid <= 4; uid++ {
		_, _ = room.Join(uid, "P", "")
	}
	if err := room.Start(1, true); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer room.cancel()

	room.mu.Lock()
	room.players[1].Role, room.players[1].Team = RoleMafia, TeamMafia
	room.players[2].Role, room.players[2].Team = RoleTown, TeamCivilian
	room.players[3].Role, room.players[3].Team = RoleDoctor, TeamCivilian
	room.players[4].Role, room.players[4].Team = RoleTown, TeamCivilian
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{
		1: {Action: ActionMafiaKill, TargetID: 2},
		3: {Action: ActionDoctorHeal, TargetID: 2},
	}
	room.mu.Unlock()

	room.EndNight()
	if !room.players[2].Alive {
		t.Fatalf("expected Doctor heal to save player 2")
	}
	inv, _ := bs.GetInventory(ctx, 2)
	if inv.Protection != 1 {
		t.Fatalf("expected Protection buff preserved when Doctor healed target, got %d", inv.Protection)
	}
}
