/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"math/rand/v2"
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
			for k, ch := range runes {
				rr := pw.Row + k*pw.DirRow
				cc := pw.Col + k*pw.DirCol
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

	// Bonus word awards +2 without advancing target counter.
	bonusWord := game.BonusOrder[0]
	bOut := ValidatePlacedWord(game, "  "+bonusWord+" ", "Bob", 2)
	if bOut.Result != GuessBonusHit || bOut.Points != 2 || bOut.TargetsFound != 0 || bOut.Completed {
		t.Fatalf("unexpected bonus hit outcome: %+v", bOut)
	}
	// Duplicate bonus word -> GuessAlreadyFound.
	if dup := ValidatePlacedWord(game, bonusWord, "Alice", 1); dup.Result != GuessAlreadyFound || dup.Points != 0 {
		t.Fatalf("expected GuessAlreadyFound for duplicate bonus word, got %+v", dup)
	}

	// Target words: 1st = +3, 2nd..9th = +2, 10th = +5 + Completed.
	for i, w := range game.TargetOrder {
		out := ValidatePlacedWord(game, w, "Alice", 1)
		wantPts := 2
		if i == 0 {
			wantPts = 3
		} else if i == len(game.TargetOrder)-1 {
			wantPts = 5
		}
		if out.Result != GuessTargetHit || out.Points != wantPts || out.TargetsFound != i+1 {
			t.Fatalf("target #%d (%s) got %+v, want pts=%d", i+1, w, out, wantPts)
		}
		if i == len(game.TargetOrder)-1 && !out.Completed {
			t.Fatalf("expected Completed=true on 10th word")
		}
		if dup := ValidatePlacedWord(game, w, "Bob", 2); dup.Result != GuessAlreadyFound {
			t.Fatalf("expected duplicate target %q -> GuessAlreadyFound, got %+v", w, dup)
		}
	}

	// Alice scored 3 + 8*2 + 5 = 24 pts across 10 words.
	if game.Scores[1] == nil || game.Scores[1].Points != 24 || game.Scores[1].WordsFound != 10 {
		t.Fatalf("unexpected Alice score: %+v", game.Scores[1])
	}
	// Bob scored 2 pts from 1 bonus word.
	if game.Scores[2] == nil || game.Scores[2].Points != 2 || game.Scores[2].WordsFound != 1 {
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

	// Two rapid guesses coalesce into 1 debounced board edit.
	var edits atomic.Int32
	onEdit := func(_ *RoundSummary) { edits.Add(1) }
	mgr.ProcessGuess(-100999, g.TargetOrder[0], "Alice", 1, onEdit)
	mgr.ProcessGuess(-100999, g.TargetOrder[1], "Bob", 2, onEdit)

	time.Sleep(50 * time.Millisecond)
	if edits.Load() != 1 {
		t.Fatalf("expected 2 rapid guesses to coalesce into 1 board edit, got %d", edits.Load())
	}

	// Wait for inactivity timeout to fire and clean up.
	time.Sleep(110 * time.Millisecond)
	if timeouts.Load() != 1 || mgr.HasActiveGame(-100999) {
		t.Fatalf("expected timeout=1 and game cleaned up, got timeouts=%d active=%v", timeouts.Load(), mgr.HasActiveGame(-100999))
	}
}
