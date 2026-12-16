/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/economy"
)

func TestDailyDeterministicSeedAndSingleAttempt(t *testing.T) {
	ctx := context.Background()
	ss := NewStatsStore(nil)
	tel := NewTelemetryTracker(nil)
	dm := NewDailyManager(nil, ss, tel)

	day1 := time.Date(2026, 12, 16, 14, 0, 0, 0, istZone)
	dm.SetNowFuncForTest(func() time.Time { return day1 })

	resA, err := dm.StartOrResumeDaily(ctx, 1001, "Alice", -1001)
	if err != nil {
		t.Fatalf("StartOrResumeDaily(Alice) failed: %v", err)
	}
	resB, err := dm.StartOrResumeDaily(ctx, 1002, "Bob", -1002)
	if err != nil {
		t.Fatalf("StartOrResumeDaily(Bob) failed: %v", err)
	}

	if resA.Game.Grid != resB.Game.Grid {
		t.Fatal("expected identical 8x8 grid for two users on the same IST date")
	}
	if len(resA.Game.TargetOrder) != TargetWordCount {
		t.Fatalf("expected %d targets, got %d", TargetWordCount, len(resA.Game.TargetOrder))
	}

	// Solve all 10 target words for Alice.
	for i, w := range resA.Game.TargetOrder {
		gr, handled := dm.ProcessDailyGuess(ctx, 1001, "Alice", w)
		if !handled || !gr.Matched {
			t.Fatalf("expected target word %q to match, got handled=%v matched=%v", w, handled, gr.Matched)
		}
		if i == len(resA.Game.TargetOrder)-1 && (!gr.Completed || gr.DailyStreak != 1) {
			t.Fatalf("expected completion with DailyStreak=1, got completed=%v streak=%d", gr.Completed, gr.DailyStreak)
		}
	}

	// Second attempt on the same IST date must be blocked with AlreadyCompleted=true.
	again, err := dm.StartOrResumeDaily(ctx, 1001, "Alice", -1001)
	if err != nil {
		t.Fatalf("StartOrResumeDaily(again) failed: %v", err)
	}
	if !again.AlreadyCompleted || again.Attempt == nil || again.Attempt.DateIST != "2026-12-16" {
		t.Fatalf("expected AlreadyCompleted=true for 2026-12-16, got %+v", again)
	}

	// Advance to next IST day: new puzzle opens and solving increments daily streak to 2.
	day2 := time.Date(2026, 12, 17, 9, 0, 0, 0, istZone)
	dm.SetNowFuncForTest(func() time.Time { return day2 })

	nextDay, err := dm.StartOrResumeDaily(ctx, 1001, "Alice", -1001)
	if err != nil {
		t.Fatalf("StartOrResumeDaily(day2) failed: %v", err)
	}
	if nextDay.AlreadyCompleted || nextDay.Game == nil {
		t.Fatalf("expected fresh daily attempt on next IST day, got %+v", nextDay)
	}
	if nextDay.Game.Grid == resA.Game.Grid {
		t.Fatal("expected different grid on next IST date")
	}
	for i, w := range nextDay.Game.TargetOrder {
		gr, _ := dm.ProcessDailyGuess(ctx, 1001, "Alice", w)
		if i == len(nextDay.Game.TargetOrder)-1 && gr.DailyStreak != 2 {
			t.Fatalf("expected DailyStreak=2 on consecutive IST day, got %d", gr.DailyStreak)
		}
	}
}

func TestLeaderboardWeeklyRolloverAndRanking(t *testing.T) {
	ctx := context.Background()
	ss := NewStatsStore(nil)

	week1 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) // 2026-W51
	ss.SetNowFuncForTest(func() time.Time { return week1 })

	ss.RecordRoundSummary(ctx, &RoundSummary{
		ChatID: -10010,
		Leaderboard: []PlayerScore{
			{UserID: 1, Name: "Alpha", Points: 40, WordsFound: 6},
			{UserID: 2, Name: "Beta", Points: 25, WordsFound: 4},
		},
	})
	ss.RecordRoundSummary(ctx, &RoundSummary{
		ChatID: -10020,
		Leaderboard: []PlayerScore{
			{UserID: 3, Name: "Gamma", Points: 55, WordsFound: 8},
		},
	})

	groupWeekly, err := ss.GetGroupLeaderboard(ctx, -10010, "weekly", 10)
	if err != nil || len(groupWeekly) != 2 || groupWeekly[0].UserID != 1 || groupWeekly[0].Points != 40 {
		t.Fatalf("unexpected group weekly leaderboard: %+v err=%v", groupWeekly, err)
	}
	globalWeekly, err := ss.GetGlobalLeaderboard(ctx, "weekly", 10)
	if err != nil || len(globalWeekly) != 3 || globalWeekly[0].UserID != 3 || globalWeekly[0].Points != 55 {
		t.Fatalf("unexpected global weekly leaderboard: %+v err=%v", globalWeekly, err)
	}

	// Roll over to next ISO week (2026-W52): weekly resets for Alpha, all-time preserves totals.
	week2 := week1.AddDate(0, 0, 7)
	ss.SetNowFuncForTest(func() time.Time { return week2 })

	ss.RecordRoundSummary(ctx, &RoundSummary{
		ChatID: -10010,
		Leaderboard: []PlayerScore{
			{UserID: 2, Name: "Beta", Points: 30, WordsFound: 5},
		},
	})

	rolledWeekly, err := ss.GetGroupLeaderboard(ctx, -10010, "weekly", 10)
	if err != nil || len(rolledWeekly) != 1 || rolledWeekly[0].UserID != 2 || rolledWeekly[0].Points != 30 {
		t.Fatalf("expected only Beta in new week weekly leaderboard, got %+v err=%v", rolledWeekly, err)
	}

	allTime, err := ss.GetGroupLeaderboard(ctx, -10010, "alltime", 10)
	if err != nil || len(allTime) != 2 || allTime[0].UserID != 2 || allTime[0].Points != 55 || allTime[1].UserID != 1 || allTime[1].Points != 40 {
		t.Fatalf("expected Beta=55, Alpha=40 in all-time leaderboard, got %+v err=%v", allTime, err)
	}
}

func TestDuelLifecycleWagerEscrowAndRace(t *testing.T) {
	ctx := context.Background()
	ss := NewStatsStore(nil)
	tel := NewTelemetryTracker(nil)
	dm := NewDuelManager(ss, tel)

	cfg := economy.DefaultConfig()
	cfg.CoinsEnabled = true
	eco := economy.NewStore(nil, cfg)

	for _, uid := range []int64{201, 202} {
		if _, err := eco.CreditRoundReward(ctx, economy.CreditRequest{
			RewardID:       "seed-" + time.Now().Format("150405.000000000") + "-" + string(rune('0'+uid%10)),
			UserID:         uid,
			ChatID:         -100777,
			GameID:         "seed",
			RequestedCoins: 20,
		}); err != nil {
			t.Fatalf("seed credit failed: %v", err)
		}
	}

	// 1. Expired challenge cleanup.
	dm.SetDurationsForTest(25*time.Millisecond, 2*time.Second)
	expiredCh := make(chan struct{}, 1)
	if _, err := dm.CreateChallenge(-100777, 201, "P1", 202, "P2", "", 10, func(*DuelSession) {
		expiredCh <- struct{}{}
	}); err != nil {
		t.Fatalf("CreateChallenge(expire) failed: %v", err)
	}
	select {
	case <-expiredCh:
	case <-time.After(1 * time.Second):
		t.Fatal("expected pending duel challenge to expire")
	}

	// 2. Active wagered duel with concurrent guesses from both players under -race.
	dm.SetDurationsForTest(5*time.Second, 5*time.Second)
	sess, err := dm.CreateChallenge(-100777, 201, "P1", 202, "P2", "", 20, nil)
	if err != nil {
		t.Fatalf("CreateChallenge failed: %v", err)
	}

	accepted, err := dm.AcceptChallenge(-100777, sess.ID, 202, "P2", "", func(d *DuelSession) error {
		if _, err := eco.Spend(ctx, economy.SpendRequest{
			RewardID: "duel_wager:" + d.ID + ":201",
			UserID:   201,
			Amount:   d.Wager,
			Reason:   "duel_wager",
		}); err != nil {
			return err
		}
		_, err := eco.Spend(ctx, economy.SpendRequest{
			RewardID: "duel_wager:" + d.ID + ":202",
			UserID:   202,
			Amount:   d.Wager,
			Reason:   "duel_wager",
		})
		return err
	}, nil)
	if err != nil || accepted.Game == nil {
		t.Fatalf("AcceptChallenge failed: %v", err)
	}

	targets := append([]string(nil), accepted.Game.TargetOrder...)
	var wg sync.WaitGroup
	var finalSummary *DuelSummary
	var summaryMu sync.Mutex

	// P1 solves all 10 targets while P2 concurrently guesses the first 3 targets.
	wg.Add(2)
	go func() {
		defer wg.Done()
		for _, w := range targets {
			res, handled := dm.ProcessDuelGuess(-100777, 201, "P1", w)
			if handled && res.Finished && res.Summary != nil {
				summaryMu.Lock()
				finalSummary = res.Summary
				summaryMu.Unlock()
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 3 && i < len(targets); i++ {
			_, _ = dm.ProcessDuelGuess(-100777, 202, "P2", targets[i])
		}
	}()
	wg.Wait()

	if finalSummary == nil || finalSummary.WinnerID != 201 || finalSummary.IsDraw {
		t.Fatalf("expected P1 (201) to win duel, got %+v", finalSummary)
	}

	// Idempotent payout: calling CreditRoundReward twice with same duel_payout key only credits once.
	payoutKey := "duel_payout:" + finalSummary.DuelID + ":201"
	p1, err := eco.CreditRoundReward(ctx, economy.CreditRequest{
		RewardID:       payoutKey,
		UserID:         201,
		ChatID:         -100777,
		GameID:         finalSummary.DuelID,
		RequestedCoins: 40,
	})
	if err != nil || p1.Credited != 40 || p1.AlreadyCredited {
		t.Fatalf("unexpected first duel payout: %+v err=%v", p1, err)
	}
	p2, err := eco.CreditRoundReward(ctx, economy.CreditRequest{
		RewardID:       payoutKey,
		UserID:         201,
		ChatID:         -100777,
		GameID:         finalSummary.DuelID,
		RequestedCoins: 40,
	})
	if err != nil || !p2.AlreadyCredited || p2.Credited != 0 {
		t.Fatalf("expected duplicate duel payout to be idempotent, got %+v err=%v", p2, err)
	}

	// 3. Draw refund check.
	drawSess, err := dm.CreateChallenge(-100777, 201, "P1", 202, "P2", "", 10, nil)
	if err != nil {
		t.Fatalf("CreateChallenge(draw) failed: %v", err)
	}
	if _, err := dm.AcceptChallenge(-100777, drawSess.ID, 202, "P2", "", nil, nil); err != nil {
		t.Fatalf("AcceptChallenge(draw) failed: %v", err)
	}
	drawSum, ok := dm.FinishDuel(-100777, drawSess.ID, true)
	if !ok || !drawSum.IsDraw || drawSum.WinnerID != 0 {
		t.Fatalf("expected exact draw with 0-0 score, got %+v ok=%v", drawSum, ok)
	}
}

func TestBadgeIdempotentUnlocks(t *testing.T) {
	ctx := context.Background()
	ss := NewStatsStore(nil)

	// Crossing first_blood + streak_5 + speed_demon in one solo round.
	unlocked := ss.RecordRoundSummary(ctx, &RoundSummary{
		ChatID:        -100888,
		TotalTargets:  10,
		TargetsFound:  10,
		RoundDuration: 30 * time.Second,
		Leaderboard: []PlayerScore{
			{UserID: 901, Name: "Sprinter", WordsFound: 10, Points: 45, BestStreak: 6},
		},
	})
	firstRun := unlocked[901]
	if len(firstRun) != 3 {
		t.Fatalf("expected 3 badges (first_blood, streak_5, speed_demon), got %+v", firstRun)
	}

	// Repeating a similar round must not re-unlock any already-earned badge.
	secondUnlocked := ss.RecordRoundSummary(ctx, &RoundSummary{
		ChatID:        -100888,
		TotalTargets:  10,
		TargetsFound:  10,
		RoundDuration: 25 * time.Second,
		Leaderboard: []PlayerScore{
			{UserID: 901, Name: "Sprinter", WordsFound: 10, Points: 45, BestStreak: 7},
		},
	})
	if len(secondUnlocked[901]) != 0 {
		t.Fatalf("expected 0 duplicate badge unlocks, got %+v", secondUnlocked[901])
	}

	st, err := ss.GetPlayerStats(ctx, 901)
	if err != nil {
		t.Fatalf("GetPlayerStats failed: %v", err)
	}
	if len(st.UnlockedBadges) != 3 {
		t.Fatalf("expected exactly 3 persisted badges, got %v", st.UnlockedBadges)
	}
	_ = errors.New
}
