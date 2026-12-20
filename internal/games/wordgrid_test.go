/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewWordGridGamePlacementAndBounds(t *testing.T) {
	rng := rand.New(rand.NewPCG(42, 99))
	game, err := NewWordGridGame(-100123456, rng)
	if err != nil {
		t.Fatalf("NewWordGridGame failed: %v", err)
	}

	if len(game.TargetWords) != TargetWordCount {
		t.Fatalf("expected %d target words, got %d", TargetWordCount, len(game.TargetWords))
	}
	if len(game.BonusWords) < MinBonusWordCount || len(game.BonusWords) > MaxBonusWordCount {
		t.Fatalf("expected %d..%d bonus words, got %d", MinBonusWordCount, MaxBonusWordCount, len(game.BonusWords))
	}

	for r := 0; r < GridSize; r++ {
		for c := 0; c < GridSize; c++ {
			ch := game.Grid[r][c]
			if ch < 'A' || ch > 'Z' {
				t.Fatalf("cell (%d,%d) has invalid char %q", r, c, ch)
			}
		}
	}

	verifyPlaced := func(m map[string]*PlacedWord) {
		for word, pw := range m {
			runes := []rune(word)
			if pw.StartRow != pw.Row || pw.StartCol != pw.Col {
				t.Fatalf("word %q start (%d,%d) != (%d,%d)", word, pw.StartRow, pw.StartCol, pw.Row, pw.Col)
			}
			wantEndR := pw.StartRow + (len(runes)-1)*pw.DirRow
			wantEndC := pw.StartCol + (len(runes)-1)*pw.DirCol
			if pw.EndRow != wantEndR || pw.EndCol != wantEndC {
				t.Fatalf("word %q end (%d,%d) != want (%d,%d)", word, pw.EndRow, pw.EndCol, wantEndR, wantEndC)
			}
			for k, ch := range runes {
				rr := pw.StartRow + k*pw.DirRow
				cc := pw.StartCol + k*pw.DirCol
				if rr < 0 || rr >= GridSize || cc < 0 || cc >= GridSize {
					t.Fatalf("word %q out of bounds at step %d: (%d,%d)", word, k, rr, cc)
				}
				if game.Grid[rr][cc] != ch {
					t.Fatalf("word %q mismatch at (%d,%d): grid=%q want=%q", word, rr, cc, game.Grid[rr][cc], ch)
				}
			}
		}
	}
	verifyPlaced(game.TargetWords)
	verifyPlaced(game.BonusWords)
}

func TestValidatePlacedWordScoringDuplicatesAndFiller(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 2026))
	game, err := NewWordGridGame(-100777, rng)
	if err != nil {
		t.Fatalf("NewWordGridGame failed: %v", err)
	}

	// Accidental / unplaced word or invalid length must be rejected cleanly.
	if out := ValidatePlacedWord(game, "ZZZZZZ", "Alice", 1); out.Result != GuessInvalid || out.Points != 0 {
		t.Fatalf("expected GuessInvalid for unplaced word, got %+v", out)
	}
	if out := ValidatePlacedWord(game, "AB", "Alice", 1); out.Result != GuessInvalid {
		t.Fatalf("expected GuessInvalid for 2-letter word, got %+v", out)
	}

	// First unlocked word (bonus) awards +15 base + 5 First Blood = +20 pts without advancing target counter.
	bonusWord := game.BonusOrder[0]
	bOut := ValidatePlacedWord(game, "  "+bonusWord+" ", "Bob", 2)
	wantBonusTotal := BonusWordPoints + FirstBloodBonus
	if bOut.Result != GuessBonusHit || !bOut.FirstBlood || bOut.FirstBloodBonus != FirstBloodBonus || bOut.Points != wantBonusTotal || bOut.TargetsFound != 0 || bOut.Completed {
		t.Fatalf("unexpected bonus hit outcome: %+v", bOut)
	}
	// Duplicate bonus word -> GuessAlreadyFound with FoundBy populated.
	if dup := ValidatePlacedWord(game, bonusWord, "Alice", 1); dup.Result != GuessAlreadyFound || dup.Points != 0 || dup.FoundBy != "Bob" {
		t.Fatalf("expected GuessAlreadyFound by Bob for duplicate bonus word, got %+v", dup)
	}

	// Target words: 1st = +3 (streak=1), 2nd..9th = +2 + 5 streak = +7, 10th = +5 + 5 streak = +10 + Completed.
	for i, w := range game.TargetOrder {
		out := ValidatePlacedWord(game, w, "Alice", 1)
		wantBase := 2
		if i == 0 {
			wantBase = 3
		} else if i == len(game.TargetOrder)-1 {
			wantBase = 5
		}
		wantStreak := 0
		if i >= 1 {
			wantStreak = StreakBonus
		}
		wantPts := wantBase + wantStreak
		if out.Result != GuessTargetHit || out.Points != wantPts || out.TargetsFound != i+1 || out.StreakCount != i+1 {
			t.Fatalf("target #%d (%s) got %+v, want pts=%d streak=%d", i+1, w, out, wantPts, i+1)
		}
		if i == len(game.TargetOrder)-1 && !out.Completed {
			t.Fatalf("expected Completed=true on 10th word")
		}
		if dup := ValidatePlacedWord(game, w, "Bob", 2); dup.Result != GuessAlreadyFound {
			t.Fatalf("expected duplicate target %q -> GuessAlreadyFound, got %+v", w, dup)
		}
	}

	// Alice scored 3 + 8*7 + 10 = 69 pts across 10 target words.
	if game.Scores[1] == nil || game.Scores[1].Points != 69 || game.Scores[1].WordsFound != 10 {
		t.Fatalf("unexpected Alice score: %+v", game.Scores[1])
	}
	// Bob scored 20 pts from 1 bonus word.
	if game.Scores[2] == nil || game.Scores[2].Points != wantBonusTotal || game.Scores[2].BonusWordsFound != 1 {
		t.Fatalf("unexpected Bob score: %+v", game.Scores[2])
	}
}

func TestIsQuickWordCandidateAndManagerDebounceTimeout(t *testing.T) {
	if !IsQuickWordCandidate("  star ") || IsQuickWordCandidate("hi") || IsQuickWordCandidate("toolong99") || IsQuickWordCandidate("hi!") {
		t.Fatal("IsQuickWordCandidate validation mismatch")
	}

	mgr := NewGameManager(80*time.Millisecond, 30*time.Millisecond)
	var timeouts atomic.Int32
	g, err := mgr.StartGame(-100999, func(_ int64, summary *RoundSummary) {
		if summary != nil && summary.TimedOut {
			timeouts.Add(1)
		}
	})
	if err != nil || g == nil {
		t.Fatalf("StartGame failed: %v", err)
	}
	if _, dupErr := mgr.StartGame(-100999, nil); dupErr != ErrGameAlreadyActive {
		t.Fatalf("expected ErrGameAlreadyActive, got %v", dupErr)
	}
	if mgr.HasActiveGame(-100999) {
		t.Fatal("expected HasActiveGame=false before board message is ready")
	}
	mgr.SetBoardMessageID(-100999, g.GameID, 1001)
	if !mgr.HasActiveGame(-100999) {
		t.Fatal("expected HasActiveGame=true after SetBoardMessageID")
	}

	// Three rapid guesses fire 1 immediate edit and coalesce the remaining two into 1 trailing edit.
	var edits atomic.Int32
	onEdit := func(_ *RoundSummary) { edits.Add(1) }
	mgr.ProcessGuess(-100999, g.TargetOrder[0], "Alice", 1, onEdit)
	mgr.ProcessGuess(-100999, g.TargetOrder[1], "Bob", 2, onEdit)
	mgr.ProcessGuess(-100999, g.TargetOrder[2], "Cara", 3, onEdit)

	time.Sleep(50 * time.Millisecond)
	if edits.Load() != 2 {
		t.Fatalf("expected 3 rapid guesses to coalesce into 2 board edits (1 immediate + 1 trailing), got %d", edits.Load())
	}

	// Wait for inactivity timeout to fire and clean up.
	time.Sleep(110 * time.Millisecond)
	if timeouts.Load() != 1 || mgr.HasActiveGame(-100999) {
		t.Fatalf("expected timeout=1 and game cleaned up, got timeouts=%d active=%v", timeouts.Load(), mgr.HasActiveGame(-100999))
	}
}

func TestFormatMaskedHintsAndRenderWordGridPNG(t *testing.T) {
	rng := rand.New(rand.NewPCG(1234, 5678))
	game, err := NewWordGridGame(-100555, rng)
	if err != nil {
		t.Fatalf("NewWordGridGame failed: %v", err)
	}

	// Initial hints: all targets masked, sorted by length ascending, no bonus words leaked.
	initialSummary := game.Summary()
	initialHints := initialSummary.FormatMaskedHints()
	lines := strings.Split(initialHints, "\n")
	if len(lines) != TargetWordCount {
		t.Fatalf("expected %d hint lines, got %d (%q)", TargetWordCount, len(lines), initialHints)
	}
	prevLen := 0
	for i, line := range lines {
		if strings.HasPrefix(line, "✅ ") {
			t.Fatalf("unexpected found marker on initial hint line %d: %q", i, line)
		}
		if !strings.Contains(line, "-") || !strings.Contains(line, "(") {
			t.Fatalf("invalid masked hint format on line %d: %q", i, line)
		}
		pw := initialSummary.TargetWords[i]
		if len(pw.Word) < prevLen {
			t.Fatalf("hints not sorted by length ascending at %d: %d < %d", i, len(pw.Word), prevLen)
		}
		prevLen = len(pw.Word)
	}
	for _, bw := range game.BonusOrder {
		if strings.Contains(initialHints, bw) {
			t.Fatalf("bonus word %q leaked into masked hints", bw)
		}
	}

	// Initial PNG renders cleanly at 960x960 using gobold.
	initialPNG, err := RenderWordGridPNG(initialSummary)
	if err != nil || len(initialPNG) == 0 {
		t.Fatalf("RenderWordGridPNG initial failed: err=%v len=%d", err, len(initialPNG))
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(initialPNG))
	if err != nil {
		t.Fatalf("png.DecodeConfig initial failed: %v", err)
	}
	if cfg.Width != gridImageSize || cfg.Height != gridImageSize || gridImageSize != 960 {
		t.Fatalf("expected 960x960 PNG, got %dx%d", cfg.Width, cfg.Height)
	}

	// Mark one target word and one bonus word as found.
	foundTarget := game.TargetOrder[0]
	ValidatePlacedWord(game, foundTarget, "Alice", 1)
	ValidatePlacedWord(game, game.BonusOrder[0], "Bob", 2)

	updatedSummary := game.Summary()
	updatedHints := updatedSummary.FormatMaskedHints()
	if !strings.Contains(updatedHints, "✅ "+foundTarget) {
		t.Fatalf("expected found target %q in hints, got:\n%s", foundTarget, updatedHints)
	}
	if strings.Contains(updatedHints, game.BonusOrder[0]) {
		t.Fatalf("found bonus word %q should stay hidden from hints", game.BonusOrder[0])
	}

	updatedPNG, err := RenderWordGridPNG(updatedSummary)
	if err != nil || len(updatedPNG) == 0 {
		t.Fatalf("RenderWordGridPNG updated failed: err=%v len=%d", err, len(updatedPNG))
	}
	if bytes.Equal(initialPNG, updatedPNG) {
		t.Fatal("expected updated PNG with pastel capsules to differ from initial PNG")
	}
}

func TestCategoriesStarterFeedbackTrackingAndCooldown(t *testing.T) {
	if len(WordCategories) < 15 {
		t.Fatalf("expected at least 15 word categories, got %d", len(WordCategories))
	}
	for _, cat := range WordCategories {
		if cat.Name == "" || len(cat.Words) < 50 {
			t.Fatalf("category %q invalid (words=%d, want >=50)", cat.Name, len(cat.Words))
		}
		seen := make(map[string]*PlacedWord, len(cat.Words))
		for _, w := range cat.Words {
			if w != strings.ToUpper(w) || !IsQuickWordCandidate(w) {
				t.Fatalf("category %q has invalid word %q", cat.Name, w)
			}
			if hasSubstringConflict(w, seen) {
				t.Fatalf("category %q has duplicate/substring/reverse conflict on %q", cat.Name, w)
			}
			seen[w] = &PlacedWord{Word: w}
		}
	}

	mgr := NewGameManagerWithCooldown(time.Minute, 10*time.Millisecond, 30*time.Second)

	// AbortGame must not trigger the 30s post-round cooldown.
	if _, err := mgr.StartGame(-100321, nil); err != nil {
		t.Fatalf("StartGame for abort failed: %v", err)
	}
	mgr.AbortGame(-100321)

	g, err := mgr.StartGame(-100321, nil)
	if err != nil {
		t.Fatalf("StartGame after AbortGame failed: %v", err)
	}
	if g.Category == "" {
		t.Fatal("expected non-empty Category on WordGridGame")
	}
	mgr.SetBoardMessage(-100321, g.GameID, 1002, true)
	if !g.BoardIsText {
		t.Fatal("expected BoardIsText=true after SetBoardMessage(..., true)")
	}

	// Starter tracking (open /new, starter or admin /endgame).
	mgr.SetStarter(-100321, 4242)
	if !mgr.IsStarter(-100321, 4242) || mgr.IsStarter(-100321, 9999) {
		t.Fatal("starter tracking mismatch")
	}

	// TryAcquireMediaRefresh cooldown + RefundMediaRefresh.
	if sum, rem, ok := mgr.TryAcquireMediaRefresh(-100321, 50*time.Millisecond); !ok || rem != 0 || sum == nil {
		t.Fatalf("expected initial TryAcquireMediaRefresh to succeed, got ok=%v rem=%v", ok, rem)
	}
	if _, rem, ok := mgr.TryAcquireMediaRefresh(-100321, 50*time.Millisecond); ok || rem <= 0 {
		t.Fatalf("expected second TryAcquireMediaRefresh to be throttled, got ok=%v rem=%v", ok, rem)
	}
	mgr.RefundMediaRefresh(-100321)
	if _, _, ok := mgr.TryAcquireMediaRefresh(-100321, 50*time.Millisecond); !ok {
		t.Fatal("expected TryAcquireMediaRefresh to succeed after RefundMediaRefresh")
	}

	// LastFeedbackMsgID swap tracking.
	if prev := mgr.SwapFeedbackMessageID(-100321, 101); prev != 0 {
		t.Fatalf("expected initial prev feedback id 0, got %d", prev)
	}
	if prev := mgr.SwapFeedbackMessageID(-100321, 202); prev != 101 {
		t.Fatalf("expected prev feedback id 101, got %d", prev)
	}

	summary, ok := mgr.EndGame(-100321)
	if !ok || summary == nil {
		t.Fatal("EndGame failed")
	}
	if summary.Category != g.Category || summary.LastFeedbackMsgID != 202 {
		t.Fatalf("unexpected summary metadata: category=%q feedback=%d", summary.Category, summary.LastFeedbackMsgID)
	}
	if prev := mgr.SwapFeedbackMessageID(-100321, 303); prev != 0 {
		t.Fatalf("expected SwapFeedbackMessageID after EndGame to return 0, got %d", prev)
	}
	if _, _, ok := mgr.TryAcquireMediaRefresh(-100321, 50*time.Millisecond); ok {
		t.Fatal("expected TryAcquireMediaRefresh after EndGame to return false")
	}

	// 30s per-chat cooldown blocks immediate restart.
	_, cdErr := mgr.StartGame(-100321, nil)
	var cooldown *CooldownError
	if !errors.As(cdErr, &cooldown) || cooldown.Remaining <= 0 {
		t.Fatalf("expected CooldownError after EndGame, got %v", cdErr)
	}
}

func TestWordGridNilGuardsAndPNGError(t *testing.T) {
	if (*RoundSummary)(nil).FormatMaskedHints() != "" {
		t.Fatal("expected empty masked hints for nil RoundSummary")
	}
	if (*WordGridGame)(nil).FormatMaskedHints() != "" || (*WordGridGame)(nil).FormatGrid() != "" {
		t.Fatal("expected empty output for nil WordGridGame")
	}
	if _, err := RenderWordGridPNG(nil); err == nil {
		t.Fatal("expected RenderWordGridPNG(nil) to return an error")
	}
}

func TestHistoryNonRepeatingOptionalBonusAndFinalMinuteClue(t *testing.T) {
	mgr := NewGameManager(120*time.Millisecond, 10*time.Millisecond)
	mgr.SetFinalClueWindowForTest(50 * time.Millisecond)

	var clueFired atomic.Int32
	g1, err := mgr.StartGame(-100888, nil)
	if err != nil {
		t.Fatalf("StartGame #1 failed: %v", err)
	}
	mgr.SetFinalClueHandler(-100888, func(summary *RoundSummary) {
		if summary != nil && summary.FinalMinuteClue {
			clueFired.Add(1)
		}
	})
	mgr.SetBoardMessageID(-100888, g1.GameID, 9001)

	// Wait for final-minute clue timer (~70ms).
	time.Sleep(90 * time.Millisecond)
	if clueFired.Load() != 1 {
		t.Fatalf("expected final-minute clue callback to fire once, got %d", clueFired.Load())
	}
	clueHints := g1.FormatMaskedHints()
	foundLastLetterClue := false
	for _, pw := range g1.Summary().TargetWords {
		if len(pw.Word) >= 4 {
			expectedLast := fmt.Sprintf("%c%s%c (%d)", pw.Word[0], strings.Repeat("-", len(pw.Word)-2), pw.Word[len(pw.Word)-1], len(pw.Word))
			if strings.Contains(clueHints, expectedLast) {
				foundLastLetterClue = true
				break
			}
		}
	}
	if !foundLastLetterClue {
		t.Fatalf("expected final-minute last-letter hint in:\n%s", clueHints)
	}

	// Complete all 10 target words with 0 bonus words found -> round completes cleanly.
	var completed *RoundSummary
	for i, w := range g1.TargetOrder {
		out, sum := mgr.ProcessGuess(-100888, w, "Alice", 1, nil)
		if i == 0 && (!out.FirstBlood || out.FirstBloodBonus != FirstBloodBonus) {
			t.Fatalf("expected FirstBlood on 1st word, got %+v", out)
		}
		if i == len(g1.TargetOrder)-1 {
			completed = sum
		}
	}
	if completed == nil || completed.TargetsFound != TargetWordCount || completed.BonusFound != 0 {
		t.Fatalf("expected 10/10 completion with 0 bonus words, got %+v", completed)
	}

	// Next round in the same chat must avoid repeating g1.Category.
	g2, err := mgr.StartGame(-100888, nil)
	if err != nil {
		t.Fatalf("StartGame #2 failed: %v", err)
	}
	if g2.Category == g1.Category {
		t.Fatalf("expected fresh category on consecutive round, both got %q", g2.Category)
	}
	_, _ = mgr.EndGame(-100888)
}

func TestConcurrentRenderWordGridPNGBoundedSemaphoreAndCancel(t *testing.T) {
	rng := rand.New(rand.NewPCG(77, 88))
	game, err := NewWordGridGame(-1007788, rng)
	if err != nil {
		t.Fatalf("NewWordGridGame failed: %v", err)
	}
	ValidatePlacedWord(game, game.TargetOrder[0], "Alice", 1)
	ValidatePlacedWord(game, game.TargetOrder[1], "Bob", 2)
	summary := game.Summary()

	const workers = 6
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, rErr := RenderWordGridPNG(summary)
			if rErr != nil {
				errCh <- rErr
				return
			}
			cfg, dErr := png.DecodeConfig(bytes.NewReader(b))
			if dErr != nil {
				errCh <- dErr
				return
			}
			if cfg.Width != gridImageSize || cfg.Height != gridImageSize {
				errCh <- fmt.Errorf("unexpected dimensions %dx%d", cfg.Width, cfg.Height)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for rErr := range errCh {
		t.Fatalf("concurrent RenderWordGridPNG failed: %v", rErr)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RenderWordGridPNGContext(canceledCtx, summary); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestQuietModeAndActiveChatPersistenceLifecycle(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "wordgrid_state.json")
	mgr := NewGameManager(time.Minute, 10*time.Millisecond)
	mgr.AttachStateStore(NewFileStateStore(statePath))

	const chatID int64 = -100654321
	if mgr.IsQuietInvalid(chatID) {
		t.Fatal("expected IsQuietInvalid=false by default")
	}
	mgr.SetQuietInvalid(chatID, true)
	if !mgr.IsQuietInvalid(chatID) {
		t.Fatal("expected IsQuietInvalid=true after SetQuietInvalid")
	}

	// AbortGame and EndGame must clear active chat tracking.
	if _, err := mgr.StartGame(chatID, nil); err != nil {
		t.Fatalf("StartGame #1 failed: %v", err)
	}
	mgr.AbortGame(chatID)
	if interrupted := mgr.PopInterruptedChats(); len(interrupted) != 0 {
		t.Fatalf("expected no interrupted chats after AbortGame, got %v", interrupted)
	}

	if _, err := mgr.StartGame(chatID, nil); err != nil {
		t.Fatalf("StartGame #2 failed: %v", err)
	}
	if _, ok := mgr.EndGame(chatID); !ok {
		t.Fatal("EndGame failed")
	}
	if interrupted := mgr.PopInterruptedChats(); len(interrupted) != 0 {
		t.Fatalf("expected no interrupted chats after EndGame, got %v", interrupted)
	}

	// Start a game and simulate restart without calling EndGame.
	if _, err := mgr.StartGame(chatID, nil); err != nil {
		t.Fatalf("StartGame #3 failed: %v", err)
	}

	restartedMgr := NewGameManager(time.Minute, 10*time.Millisecond)
	restartedMgr.AttachStateStore(NewFileStateStore(statePath))
	if !restartedMgr.IsQuietInvalid(chatID) {
		t.Fatal("expected quietInvalid=true to persist across restart")
	}
	interrupted := restartedMgr.PopInterruptedChats()
	if len(interrupted) != 1 || interrupted[0] != chatID {
		t.Fatalf("expected interrupted [%d], got %v", chatID, interrupted)
	}
	if again := restartedMgr.PopInterruptedChats(); len(again) != 0 {
		t.Fatalf("expected cleared interrupted list after pop, got %v", again)
	}

	restartedMgr.SetQuietInvalid(chatID, false)
	if restartedMgr.IsQuietInvalid(chatID) {
		t.Fatal("expected quietInvalid=false after toggle off")
	}
}

func TestCoinEligibilityAntiFarmingAndBasePointsSeparation(t *testing.T) {
	rules := CoinRules{
		PointsPerCoin:       5,
		RoundCoinCap:        10,
		MinRewardPlayers:    2,
		MinPlayerBasePoints: 5,
		MinGroupMembers:     5,
	}

	// 1. Group < 5 members blocks coin minting.
	smallGroup := &RoundSummary{
		ChatID:      -100111,
		MemberCount: 3,
		Leaderboard: []PlayerScore{
			{UserID: 1, Name: "A", BasePoints: 20, Points: 30},
			{UserID: 2, Name: "B", BasePoints: 10, Points: 10},
		},
	}
	if elig := CalculateRoundCoinPayouts(smallGroup, rules); elig.Eligible {
		t.Fatalf("expected small group (<5 members) to be ineligible, got %+v", elig)
	}

	// 2. 2-account alt-farming block: Player B has only 2 base pts (< 5).
	altFarm := &RoundSummary{
		ChatID:      -100111,
		MemberCount: 25,
		Leaderboard: []PlayerScore{
			{UserID: 1, Name: "A", BasePoints: 30, Points: 40},
			{UserID: 2, Name: "B", BasePoints: 2, Points: 2},
		},
	}
	if elig := CalculateRoundCoinPayouts(altFarm, rules); elig.Eligible || len(elig.Payouts) != 0 {
		t.Fatalf("expected alt-farm (<2 qualified players) to be ineligible, got %+v", elig)
	}

	// 3. FirstBlood (+5) and Streak (+5) excluded from coin calculation:
	// Player A has BasePoints=10 (Points=20 with FirstBlood+Streak) -> 10/5 = 2 coins (NOT 4).
	validRound := &RoundSummary{
		ChatID:      -100111,
		MemberCount: 25,
		Leaderboard: []PlayerScore{
			{UserID: 1, Name: "A", BasePoints: 10, Points: 20},
			{UserID: 2, Name: "B", BasePoints: 5, Points: 5},
		},
	}
	elig := CalculateRoundCoinPayouts(validRound, rules)
	if !elig.Eligible || len(elig.Payouts) != 2 || elig.Payouts[0].Coins != 2 || elig.Payouts[1].Coins != 1 {
		t.Fatalf("unexpected payout calculation: %+v", elig)
	}

	// 4. 5-minute group coin cooldown blocks immediate consecutive minting.
	mgr := NewGameManager(time.Minute, 10*time.Millisecond)
	if rem, ok := mgr.TryClaimGroupCoinCooldown(-100111, 5*time.Minute); !ok || rem != 0 {
		t.Fatalf("expected initial group coin cooldown claim to succeed, got ok=%v rem=%v", ok, rem)
	}
	if rem, ok := mgr.TryClaimGroupCoinCooldown(-100111, 5*time.Minute); ok || rem <= 0 {
		t.Fatalf("expected second group coin cooldown claim to be blocked, got ok=%v rem=%v", ok, rem)
	}
}

func TestActiveSnapshotRoundTripCoalescingAndRecovery(t *testing.T) {
	ctx := context.Background()
	activeStore := NewActiveGameStore(nil)
	mgr := NewGameManager(200*time.Millisecond, 10*time.Millisecond)
	mgr.AttachActiveStore(activeStore)

	const chatID int64 = -100444555
	g, err := mgr.StartGame(chatID, nil)
	if err != nil {
		t.Fatalf("StartGame failed: %v", err)
	}
	mgr.SetBoardMessage(chatID, g.GameID, 7001<<20, false)
	time.Sleep(30 * time.Millisecond)

	// Score two words rapidly; coalesced persistence must save snapshot without blocking guesses.
	mgr.ProcessGuess(chatID, g.TargetOrder[0], "Alice", 11, nil)
	mgr.ProcessGuess(chatID, g.TargetOrder[1], "Bob", 22, nil)
	mgr.FlushSnapshots(ctx)

	snaps, err := activeStore.LoadAllSnapshots(ctx)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("expected 1 persisted snapshot, got %d err=%v", len(snaps), err)
	}
	snap := snaps[0]
	if snap.GameID != g.GameID || snap.TargetsFoundCount != 2 || len(snap.Scores) != 2 {
		t.Fatalf("unexpected snapshot content: %+v", snap)
	}

	// Simulate restart into a fresh manager and restore the live snapshot.
	resumedMgr := NewGameManager(200*time.Millisecond, 10*time.Millisecond)
	resumedMgr.AttachActiveStore(activeStore)
	resumed := resumedMgr.RestoreGame(snap, 150*time.Millisecond, nil)
	if resumed == nil || !resumedMgr.HasActiveGame(chatID) {
		t.Fatal("expected RestoreGame to restore active game")
	}
	if resumed.GameID != g.GameID || resumed.TargetsFoundCount != 2 {
		t.Fatalf("resumed game mismatch: %+v", resumed)
	}

	// EndGame must delete the persisted snapshot.
	if _, ok := resumedMgr.EndGame(chatID); !ok {
		t.Fatal("EndGame on resumed game failed")
	}
	time.Sleep(30 * time.Millisecond)
	snapsAfter, _ := activeStore.LoadAllSnapshots(ctx)
	if len(snapsAfter) != 0 {
		t.Fatalf("expected snapshot deleted after EndGame, got %d", len(snapsAfter))
	}
}

func TestSettingsStoreDifficultyAndEasyCoinBlock(t *testing.T) {
	ctx := context.Background()
	ss := NewChatSettingsStore(nil)
	const chatID int64 = -100777888

	// Defaults when DB is nil.
	def := ss.GetSettings(ctx, chatID)
	if def.RoundDurationMinutes != 15 || def.Difficulty != DifficultyNormal || def.QuietInvalid {
		t.Fatalf("unexpected default settings: %+v", def)
	}

	// Attempting to disable all categories must keep at least MinEnabledCategories (3).
	var allNames []string
	for _, cat := range WordCategories {
		allNames = append(allNames, cat.Name)
	}
	def.DisabledCategories = allNames
	def.Difficulty = DifficultyEasy
	def.RoundDurationMinutes = 5
	saved := ss.SaveSettings(ctx, def)
	if len(saved.EnabledCategoryNames()) < MinEnabledCategories {
		t.Fatalf("expected at least %d enabled categories, got %d", MinEnabledCategories, len(saved.EnabledCategoryNames()))
	}

	// Next round picks up Easy difficulty; changing settings afterward does not alter the active round.
	mgr := NewGameManager(15*time.Minute, 10*time.Millisecond)
	mgr.AttachSettingsStore(ss)
	g, err := mgr.StartGame(chatID, nil)
	if err != nil {
		t.Fatalf("StartGame Easy failed: %v", err)
	}
	if g.Difficulty != DifficultyEasy || g.RoundTimeout != 5*time.Minute {
		t.Fatalf("expected Easy difficulty and 5m timeout, got diff=%q timeout=%v", g.Difficulty, g.RoundTimeout)
	}
	for _, pw := range g.TargetWords {
		if pw.DirRow < 0 || pw.DirCol < 0 || (pw.DirRow != 0 && pw.DirCol != 0) {
			t.Fatalf("Easy mode placed word %q in non-forward-HV direction (%d,%d)", pw.Word, pw.DirRow, pw.DirCol)
		}
	}

	// Mutating settings mid-round must not affect g.
	saved.Difficulty = DifficultyHard
	saved.RoundDurationMinutes = 10
	ss.SaveSettings(ctx, saved)
	if g.Difficulty != DifficultyEasy || g.RoundTimeout != 5*time.Minute {
		t.Fatal("settings change mutated currently running round")
	}

	// Easy difficulty rounds must not be coin-eligible.
	summary := g.Summary()
	summary.MemberCount = 50
	summary.Leaderboard = []PlayerScore{
		{UserID: 1, Name: "A", BasePoints: 25, Points: 30},
		{UserID: 2, Name: "B", BasePoints: 15, Points: 15},
	}
	if elig := CalculateRoundCoinPayouts(summary, CoinRules{PointsPerCoin: 5, RoundCoinCap: 10, MinRewardPlayers: 2, MinPlayerBasePoints: 5, MinGroupMembers: 5}); elig.Eligible {
		t.Fatalf("expected Easy difficulty round to be ineligible for coins, got %+v", elig)
	}
	_, _ = mgr.EndGame(chatID)
}

func TestGenerator5000SeedsAllDifficulties(t *testing.T) {
	difficulties := []string{DifficultyEasy, DifficultyNormal, DifficultyHard}
	const seedsPerDifficulty = 5000

	for _, diff := range difficulties {
		diff := diff
		t.Run(diff, func(t *testing.T) {
			t.Parallel()
			workers := 4
			chunk := seedsPerDifficulty / workers
			errCh := make(chan error, workers)
			for w := 0; w < workers; w++ {
				startSeed := int64(w * chunk)
				endSeed := startSeed + int64(chunk)
				if w == workers-1 {
					endSeed = seedsPerDifficulty
				}
				go func(from, to int64) {
					for seed := from; seed < to; seed++ {
						rng := rand.New(rand.NewPCG(uint64(seed+1), uint64(seed+101)))
						game, err := NewWordGridGameWithOptions(-1000000-seed, rng, nil, nil, RoundOptions{
							Difficulty: diff,
						})
						if err != nil {
							errCh <- fmt.Errorf("seed=%d diff=%s failed: %w", seed, diff, err)
							return
						}
						if len(game.TargetWords) != 10 {
							errCh <- fmt.Errorf("seed=%d diff=%s target count=%d", seed, diff, len(game.TargetWords))
							return
						}
					}
					errCh <- nil
				}(startSeed, endSeed)
			}
			for w := 0; w < workers; w++ {
				if err := <-errCh; err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestAcquireHintCapRollbackAndCompletion(t *testing.T) {
	mgr := NewGameManager(5*time.Minute, 0*time.Second)
	chatID := int64(-100777888)
	game, err := mgr.StartGame(chatID, nil)
	if err != nil {
		t.Fatalf("StartGame failed: %v", err)
	}
	mgr.SetBoardMessageID(chatID, game.GameID, 123456)

	// 1. Failed debit rolls back hint slot (player still has 0 used).
	debitErr := errors.New("insufficient balance")
	if _, _, err := mgr.AcquireHint(chatID, 42, func(gameID string, hintNum int) error {
		if gameID != game.GameID || hintNum != 1 {
			t.Fatalf("unexpected debit args: gameID=%q hintNum=%d", gameID, hintNum)
		}
		return debitErr
	}); !errors.Is(err, debitErr) {
		t.Fatalf("expected debit error, got %v", err)
	}

	// 2. Successful 1st and 2nd hints.
	pw1, n1, err := mgr.AcquireHint(chatID, 42, func(gameID string, hintNum int) error {
		if hintNum != 1 {
			t.Fatalf("expected hintNum=1 after rollback, got %d", hintNum)
		}
		return nil
	})
	if err != nil || n1 != 1 || pw1.Word == "" {
		t.Fatalf("first AcquireHint failed: pw=%+v n=%d err=%v", pw1, n1, err)
	}

	pw2, n2, err := mgr.AcquireHint(chatID, 42, func(gameID string, hintNum int) error {
		if hintNum != 2 {
			t.Fatalf("expected hintNum=2, got %d", hintNum)
		}
		return nil
	})
	if err != nil || n2 != 2 || pw2.Word == "" {
		t.Fatalf("second AcquireHint failed: pw=%+v n=%d err=%v", pw2, n2, err)
	}

	// 3. Third hint for same player is blocked by ErrMaxHintsReached without calling debitFn.
	called := false
	if _, _, err := mgr.AcquireHint(chatID, 42, func(string, int) error {
		called = true
		return nil
	}); !errors.Is(err, ErrMaxHintsReached) {
		t.Fatalf("expected ErrMaxHintsReached, got %v", err)
	}
	if called {
		t.Fatal("debitFn must not be called when ErrMaxHintsReached")
	}

	// 4. Complete all target words; another player requesting a hint gets ErrNoUnfoundWords.
	for _, w := range game.TargetOrder {
		_, _ = mgr.ProcessGuess(chatID, w, "Solver", 99, nil)
	}
	if _, _, err := mgr.AcquireHint(chatID, 77, nil); !errors.Is(err, ErrNoUnfoundWords) {
		t.Fatalf("expected ErrNoUnfoundWords after round ends, got %v", err)
	}
}

func TestDictionaryCoversAllWordCategories(t *testing.T) {
	if DictionarySize() == 0 {
		t.Fatal("expected embedded dictionary to be non-empty")
	}
	var missing []string
	for _, cat := range WordCategories {
		for _, w := range cat.Words {
			def, ok := LookupDefinition(w)
			if !ok || strings.TrimSpace(def) == "" {
				missing = append(missing, fmt.Sprintf("%s:%s", cat.Name, w))
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("missing definitions for %d category words (first 10: %v)", len(missing), missing[:min(10, len(missing))])
	}
}

func TestStatsStoreAndTelemetryTracker(t *testing.T) {
	ctx := context.Background()
	ss := NewStatsStore(nil)
	summary := &RoundSummary{
		ChatID:       -100999111,
		GameID:       "g-stats-1",
		TargetsFound: 10,
		TotalTargets: 10,
		BonusFound:   2,
		Leaderboard: []PlayerScore{
			{UserID: 101, Name: "Alice", WordsFound: 7, BonusWordsFound: 2, Points: 28, BestStreak: 4},
			{UserID: 102, Name: "Bob", WordsFound: 3, BonusWordsFound: 0, Points: 9, BestStreak: 2},
		},
	}
	ss.RecordRoundResult(ctx, summary)

	alice, _ := ss.GetPlayerStats(ctx, 101)
	if alice == nil || alice.RoundsPlayed != 1 || alice.RoundsWon != 1 || alice.TargetsFound != 7 || alice.BonusFound != 2 || alice.BestStreak != 4 || alice.WeeklyPoints != 28 {
		t.Fatalf("unexpected Alice stats: %+v", alice)
	}
	bob, _ := ss.GetPlayerStats(ctx, 102)
	if bob == nil || bob.RoundsPlayed != 1 || bob.RoundsWon != 0 || bob.TargetsFound != 3 || bob.WeeklyPoints != 9 {
		t.Fatalf("unexpected Bob stats: %+v", bob)
	}
	sc := ss.GetLastScorecard(-100999111)
	if sc == nil || sc.GameID != "g-stats-1" {
		t.Fatalf("unexpected last scorecard: %+v", sc)
	}

	tel := NewTelemetryTracker(nil)
	tel.Emit(EventRoundStarted, -100999111, 101, 1)
	tel.Emit(EventCoinsSpent, -100999111, 101, 5)
	today := time.Now().UTC().Format("2006-01-02")
	if got := tel.GetDailyCount(ctx, today, EventRoundStarted); got != 1 {
		t.Fatalf("expected EventRoundStarted=1, got %d", got)
	}
	if got := tel.GetDailyCount(ctx, today, EventCoinsSpent); got != 5 {
		t.Fatalf("expected EventCoinsSpent=5, got %d", got)
	}
}
