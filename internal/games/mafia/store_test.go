/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package mafia

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/economy"
)

type failingGrantStore struct {
	BuffStore
}

type uncertainGrantStore struct {
	BuffStore
	fail bool
}

func (s *uncertainGrantStore) ApplyBuffPurchase(ctx context.Context, uid int64, buff BuffType, id string, grant bool) (Inventory, bool, error) {
	inv, granted, err := s.BuffStore.ApplyBuffPurchase(ctx, uid, buff, id, grant)
	if err == nil && grant && s.fail {
		s.fail = false
		return Inventory{}, false, context.DeadlineExceeded
	}
	return inv, granted, err
}

func TestBuffPurchaseRecoversUncertainGrant(t *testing.T) {
	ctx := context.Background()
	eco := economy.NewStore(nil, economy.DefaultConfig())
	if _, err := eco.CreditRoundReward(ctx, economy.CreditRequest{RewardID: "seed", UserID: 42, RequestedCoins: 100, BypassCaps: true}); err != nil {
		t.Fatal(err)
	}
	store := &uncertainGrantStore{BuffStore: NewBuffStore(nil), fail: true}
	if _, err := PurchaseBuff(ctx, eco, store, 42, BuffProtection, "purchase"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected uncertain grant, got %v", err)
	}
	res, err := ResumeBuffPurchase(ctx, eco, store, "purchase")
	if err != nil || res.Inventory.Protection != 1 || res.Balance != 60 {
		t.Fatalf("recovery: %+v %v", res, err)
	}
	res, err = ResumeBuffPurchase(ctx, eco, store, "purchase")
	if err != nil || !res.AlreadyApplied || res.Inventory.Protection != 1 {
		t.Fatalf("duplicate: %+v %v", res, err)
	}
}

func (f *failingGrantStore) GrantBuff(ctx context.Context, userID int64, buff BuffType, qty int) (Inventory, error) {
	return Inventory{}, errors.New("simulated db write error")
}

func (f *failingGrantStore) ApplyBuffPurchase(ctx context.Context, userID int64, buff BuffType, id string, grant bool) (Inventory, bool, error) {
	if grant {
		return Inventory{}, false, ErrGrantRejected
	}
	return f.BuffStore.ApplyBuffPurchase(ctx, userID, buff, id, false)
}

func TestPurchaseBuffAtomicAndRollback(t *testing.T) {
	ctx := context.Background()
	ecoCfg := economy.DefaultConfig()
	ecoCfg.CoinsEnabled = true
	eco := economy.NewStore(nil, ecoCfg)
	bs := NewBuffStore(nil)

	const uid int64 = 1001

	// Insufficient balance should fail cleanly without mutating inventory.
	if _, err := PurchaseBuff(ctx, eco, bs, uid, BuffProtection, "buy-insuff-1"); !errors.Is(err, economy.ErrInsufficientBalance) {
		t.Fatalf("expected ErrInsufficientBalance, got %v", err)
	}
	inv, err := bs.GetInventory(ctx, uid)
	if err != nil {
		t.Fatalf("GetInventory: %v", err)
	}
	if inv.Protection != 0 {
		t.Fatalf("expected 0 protection after failed buy, got %d", inv.Protection)
	}

	// Seed 100 coins.
	_, err = eco.CreditRoundReward(ctx, economy.CreditRequest{
		RewardID:       "seed-100",
		UserID:         uid,
		RequestedCoins: 100,
		BypassCaps:     true,
		Reason:         "test",
	})
	if err != nil {
		t.Fatalf("seed coins: %v", err)
	}

	// Purchase Protection (40 coins).
	res, err := PurchaseBuff(ctx, eco, bs, uid, BuffProtection, "buy-prot-1")
	if err != nil {
		t.Fatalf("PurchaseBuff: %v", err)
	}
	if res.AlreadyApplied || res.Inventory.Protection != 1 || res.Balance != 60 {
		t.Fatalf("unexpected purchase result: %+v", res)
	}

	// Idempotent retry with same purchaseID must not double-charge or double-grant.
	resDup, err := PurchaseBuff(ctx, eco, bs, uid, BuffProtection, "buy-prot-1")
	if err != nil {
		t.Fatalf("PurchaseBuff duplicate: %v", err)
	}
	if !resDup.AlreadyApplied || resDup.Inventory.Protection != 1 || resDup.Balance != 60 {
		t.Fatalf("unexpected duplicate purchase result: %+v", resDup)
	}

	// If GrantBuff fails after debit, coins must be rolled back to 60.
	failStore := &failingGrantStore{BuffStore: bs}
	if _, err := PurchaseBuff(ctx, eco, failStore, uid, BuffFakeID, "buy-fail-1"); err == nil {
		t.Fatalf("expected error when GrantBuff fails")
	}
	bal, err := eco.GetWallet(ctx, uid)
	if err != nil {
		t.Fatalf("GetWallet: %v", err)
	}
	if bal.Balance != 60 {
		t.Fatalf("expected balance rolled back to 60, got %d", bal.Balance)
	}
}

func TestActiveRoleBuffBoostAndConsumeOnlyOnNonTown(t *testing.T) {
	ctx := context.Background()
	bs := NewBuffStore(nil)
	disp := newMockDispatcher()

	// Give ActiveRole buff to all 4 players; GetRolesPool(4) has fewer than 4 non-Town roles.
	for uid := int64(1); uid <= 4; uid++ {
		if _, err := bs.GrantBuff(ctx, uid, BuffActiveRole, 1); err != nil {
			t.Fatalf("GrantBuff(%d): %v", uid, err)
		}
	}

	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	cfg.StartDelay = 10 * time.Second
	room := NewGameRoom(-1001, 1, "testbot", cfg, disp)
	room.SetBuffStore(bs)
	for uid := int64(1); uid <= 4; uid++ {
		if _, err := room.Join(uid, "P", ""); err != nil {
			t.Fatalf("Join(%d): %v", uid, err)
		}
	}
	if err := room.Start(1, true); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer room.cancel()

	// Verify: every player who got a non-Town role consumed ActiveRole,
	// and every player who got RoleTown kept their ActiveRole buff.
	for uid := int64(1); uid <= 4; uid++ {
		p := room.players[uid]
		inv, err := bs.GetInventory(ctx, uid)
		if err != nil {
			t.Fatalf("GetInventory(%d): %v", uid, err)
		}
		if p.Role == RoleTown && inv.ActiveRole != 1 {
			t.Fatalf("player %d got RoleTown but ActiveRole was consumed (remaining=%d)", uid, inv.ActiveRole)
		}
		if p.Role != RoleTown && inv.ActiveRole != 0 {
			t.Fatalf("player %d got active role %s but ActiveRole was not consumed (remaining=%d)", uid, p.Role, inv.ActiveRole)
		}
	}
}

func TestProtectionBuffAbsorbsLethalAttackAndConsumes(t *testing.T) {
	ctx := context.Background()
	bs := NewBuffStore(nil)
	disp := newMockDispatcher()

	if _, err := bs.GrantBuff(ctx, 2, BuffProtection, 1); err != nil {
		t.Fatalf("GrantBuff: %v", err)
	}

	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	room := NewGameRoom(-1002, 1, "testbot", cfg, disp)
	room.SetBuffStore(bs)
	for uid := int64(1); uid <= 4; uid++ {
		_, _ = room.Join(uid, "P", "")
	}
	if err := room.Start(1, true); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer room.cancel()

	// Deterministic roles for night resolution test.
	room.mu.Lock()
	room.players[1].Role, room.players[1].Team = RoleMafia, TeamMafia
	room.players[2].Role, room.players[2].Team = RoleTown, TeamCivilian
	room.players[3].Role, room.players[3].Team = RoleTown, TeamCivilian
	room.players[4].Role, room.players[4].Team = RoleTown, TeamCivilian
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{
		1: {Action: ActionMafiaKill, TargetID: 2},
	}
	room.mu.Unlock()

	room.EndNight()

	if !room.players[2].Alive {
		t.Fatalf("expected protected player 2 to survive first lethal attack")
	}
	inv, _ := bs.GetInventory(ctx, 2)
	if inv.Protection != 0 {
		t.Fatalf("expected Protection buff consumed after absorbing attack, got %d", inv.Protection)
	}

	// Verify shield shatter DM and vague morning line.
	foundDM := false
	for _, dm := range disp.dms {
		if dm.userID == 2 && strings.Contains(dm.text, "Protection Shield shattered") {
			foundDM = true
		}
	}
	if !foundDM {
		t.Fatalf("expected Protection Shield shatter DM to player 2")
	}

	// Second lethal attack must kill player 2 since shield was consumed.
	room.mu.Lock()
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{
		1: {Action: ActionMafiaKill, TargetID: 2},
	}
	room.mu.Unlock()

	room.EndNight()
	if room.players[2].Alive {
		t.Fatalf("expected player 2 to die on second lethal attack after shield was consumed")
	}
}

func TestFakeIDBuffMasksDetectiveCheckAndConsumes(t *testing.T) {
	ctx := context.Background()
	bs := NewBuffStore(nil)
	disp := newMockDispatcher()

	if _, err := bs.GrantBuff(ctx, 1, BuffFakeID, 1); err != nil {
		t.Fatalf("GrantBuff: %v", err)
	}

	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	room := NewGameRoom(-1003, 1, "testbot", cfg, disp)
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
	room.players[2].Role, room.players[2].Team = RoleDetective, TeamCivilian
	room.players[3].Role, room.players[3].Team = RoleTown, TeamCivilian
	room.players[4].Role, room.players[4].Team = RoleTown, TeamCivilian
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{
		2: {Action: ActionDetectiveCheck, TargetID: 1},
	}
	room.mu.Unlock()

	room.EndNight()

	inv, _ := bs.GetInventory(ctx, 1)
	if inv.FakeID != 0 {
		t.Fatalf("expected FakeID buff consumed on Detective check, got %d", inv.FakeID)
	}
	foundInnocent := false
	for _, dm := range disp.dms {
		if dm.userID == 2 && strings.Contains(dm.text, "Investigation result") && strings.Contains(dm.text, "Innocent") {
			foundInnocent = true
		}
	}
	if !foundInnocent {
		t.Fatalf("expected Detective to receive Innocent result when FakeID is active, got %+v", disp.dms)
	}

	// Second Detective check must reveal MAFIA!
	disp.mu.Lock()
	disp.dms = nil
	disp.mu.Unlock()

	room.mu.Lock()
	room.phase = PhaseNight
	room.nightActions = map[int64]NightAction{
		2: {Action: ActionDetectiveCheck, TargetID: 1},
	}
	room.mu.Unlock()

	room.EndNight()
	if len(disp.dms) == 0 || !strings.Contains(disp.dms[len(disp.dms)-1].text, "MAFIA!") {
		t.Fatalf("expected Detective to receive MAFIA! result after FakeID was consumed, got %+v", disp.dms)
	}
}

func TestBuffsDisabledIgnoresInventory(t *testing.T) {
	ctx := context.Background()
	bs := NewBuffStore(nil)
	disp := newMockDispatcher()

	_, _ = bs.GrantBuff(ctx, 1, BuffProtection, 1)
	_, _ = bs.GrantBuff(ctx, 1, BuffFakeID, 1)

	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	cfg.BuffsEnabled = false
	room := NewGameRoom(-1004, 1, "testbot", cfg, disp)
	room.SetBuffStore(bs)
	for uid := int64(1); uid <= 4; uid++ {
		_, _ = room.Join(uid, "P", "")
	}
	if err := room.Start(1, true); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer room.cancel()

	if room.players[1].HasShield || room.players[1].HasFakeID {
		t.Fatalf("expected buffs not equipped when BuffsEnabled=false")
	}
	inv, _ := bs.GetInventory(ctx, 1)
	if inv.Protection != 1 || inv.FakeID != 1 {
		t.Fatalf("expected inventory untouched when BuffsEnabled=false, got %+v", inv)
	}
}

func TestMafiaStatsSingleCountAndNoUpdateOnCancel(t *testing.T) {
	ctx := context.Background()
	bs := NewBuffStore(nil)
	disp := newMockDispatcher()

	cfg := DefaultConfig()
	cfg.MinPlayers = 4
	room := NewGameRoom(-1005, 1, "testbot", cfg, disp)
	room.SetBuffStore(bs)
	for uid := int64(1); uid <= 4; uid++ {
		_, _ = room.Join(uid, "P", "")
	}
	if err := room.Start(1, true); err != nil {
		t.Fatalf("Start: %v", err)
	}

	room.mu.Lock()
	room.players[1].Role, room.players[1].Team = RoleMafia, TeamMafia
	room.players[2].Role, room.players[2].Team = RoleTown, TeamCivilian
	room.players[3].Role, room.players[3].Team = RoleTown, TeamCivilian
	room.players[4].Role, room.players[4].Team = RoleTown, TeamCivilian
	room.players[1].Alive = false // Mafia eliminated -> Town wins
	ended, _, result, playerIDs := room.checkWinLocked()
	room.mu.Unlock()

	if !ended || result.WinnerTeam != TeamCivilian {
		t.Fatalf("expected Town win, got ended=%v result=%+v", ended, result)
	}
	room.finishCleanup(result, playerIDs)
	// Second finishCleanup call must be a no-op (single-count guard).
	room.finishCleanup(result, playerIDs)

	st1, _ := bs.GetStats(ctx, 1)
	st2, _ := bs.GetStats(ctx, 2)
	if st1.GamesPlayed != 1 || st1.Losses != 1 || st1.Wins != 0 || st1.Survived != 0 {
		t.Fatalf("unexpected stats for losing dead player 1: %+v", st1)
	}
	if st2.GamesPlayed != 1 || st2.Wins != 1 || st2.Survived != 1 || st2.BestStreak != 1 {
		t.Fatalf("unexpected stats for winning surviving player 2: %+v", st2)
	}

	// Cancelled game must NOT update stats.
	room2 := NewGameRoom(-1006, 1, "testbot", cfg, disp)
	room2.SetBuffStore(bs)
	for uid := int64(1); uid <= 4; uid++ {
		_, _ = room2.Join(uid, "P", "")
	}
	if err := room2.Cancel(1, true); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	st2AfterCancel, _ := bs.GetStats(ctx, 2)
	if st2AfterCancel.GamesPlayed != 1 {
		t.Fatalf("expected cancelled game not to increment GamesPlayed, got %d", st2AfterCancel.GamesPlayed)
	}
}
