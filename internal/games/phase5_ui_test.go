/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"bytes"
	"context"
	"image/png"
	"math/rand/v2"
	"sync"
	"testing"
)

func TestRenderWordGridPNGZeroPartialAndRevealAll(t *testing.T) {
	rng := rand.New(rand.NewPCG(101, 202))
	game, err := NewWordGridGame(-100555111, rng)
	if err != nil {
		t.Fatalf("NewWordGridGame failed: %v", err)
	}

	// 1. 0 found words
	s0 := game.SummaryLocked(false)
	s0.ModeLabel = "STANDARD"
	b0, err := RenderWordGridPNG(s0)
	if err != nil || len(b0) == 0 {
		t.Fatalf("RenderWordGridPNG(0 found) failed: len=%d err=%v", len(b0), err)
	}
	img0, err := png.Decode(bytes.NewReader(b0))
	if err != nil || img0.Bounds().Dx() != gridImageSize || img0.Bounds().Dy() != gridImageSize {
		t.Fatalf("unexpected PNG dimensions for 0 found: %v err=%v", img0, err)
	}

	// 2. Partial found words (mark first 3 targets found)
	game.mu.Lock()
	for i := 0; i < 3 && i < len(game.TargetOrder); i++ {
		if pw := game.TargetWords[game.TargetOrder[i]]; pw != nil {
			pw.Found = true
			pw.FoundOrder = i + 1
		}
	}
	sPartial := game.SummaryLocked(false)
	sPartial.ModeLabel = "DAILY"
	game.mu.Unlock()

	bPartial, err := RenderWordGridPNG(sPartial)
	if err != nil || len(bPartial) == 0 {
		t.Fatalf("RenderWordGridPNG(partial) failed: len=%d err=%v", len(bPartial), err)
	}
	if _, err := png.Decode(bytes.NewReader(bPartial)); err != nil {
		t.Fatalf("failed to decode partial PNG: %v", err)
	}

	// 3. RevealAll = true highlights missed target words cleanly
	sReveal := game.SummaryLocked(true)
	sReveal.RevealAll = true
	sReveal.ModeLabel = "1v1 DUEL"
	bReveal, err := RenderWordGridPNG(sReveal)
	if err != nil || len(bReveal) == 0 {
		t.Fatalf("RenderWordGridPNG(RevealAll) failed: len=%d err=%v", len(bReveal), err)
	}
	if _, err := png.Decode(bytes.NewReader(bReveal)); err != nil {
		t.Fatalf("failed to decode RevealAll PNG: %v", err)
	}

	// 4. Nil summary returns error without panic
	if _, err := RenderWordGridPNG(nil); err == nil {
		t.Fatal("expected error for nil RoundSummary")
	}

	// 5. Concurrent renders under -race
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if data, rErr := RenderWordGridPNG(sReveal); rErr != nil || len(data) == 0 {
				t.Errorf("concurrent RenderWordGridPNG failed: len=%d err=%v", len(data), rErr)
			}
		}()
	}
	wg.Wait()
}

func TestLeaderboardAndBadgeProgressZeroState(t *testing.T) {
	ctx := context.Background()
	ss := NewStatsStore(nil)

	groupEntries, err := ss.GetGroupLeaderboard(ctx, -100999999, "weekly", 10)
	if err != nil || len(groupEntries) != 0 {
		t.Fatalf("expected empty group leaderboard for zero state, got %+v err=%v", groupEntries, err)
	}
	globalEntries, err := ss.GetGlobalLeaderboard(ctx, "alltime", 10)
	if err != nil || len(globalEntries) != 0 {
		t.Fatalf("expected empty global leaderboard for zero state, got %+v err=%v", globalEntries, err)
	}

	st, err := ss.GetPlayerStats(ctx, 999001)
	if err != nil || st == nil {
		t.Fatalf("GetPlayerStats zero-state failed: %+v err=%v", st, err)
	}
	for _, badge := range AllBadges {
		cur, target := BadgeProgress(st, badge.ID)
		if cur != 0 || target <= 0 {
			t.Fatalf("unexpected zero-state badge progress for %s: %d/%d", badge.ID, cur, target)
		}
	}
	if cur, target := BadgeProgress(nil, BadgeWordsmith250); cur != 0 || target != 250 {
		t.Fatalf("expected 0/250 for nil stats, got %d/%d", cur, target)
	}
}
