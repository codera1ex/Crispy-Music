package web

import (
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/utils"
)

func TestSessionMoodOverlapAndAntiRepeat(t *testing.T) {
	r := &RoomState{}
	r.recordPlayedLocked(&utils.PlayerCache{TrackID: "seed1", Name: "Kesariya Lofi", User: "UserA", URL: "https://www.youtube.com/watch?v=seed1"})
	r.recordPlayedLocked(&utils.PlayerCache{TrackID: "seed2", Name: "Raataan Lambiyan Lofi", User: "UserA", URL: "https://www.youtube.com/watch?v=seed2"})

	sec, recentIDs, recentTitles, moodTokens := r.snapshotSessionContextLocked("seed2")
	if sec != "https://www.youtube.com/watch?v=seed1" {
		t.Fatalf("expected secondary seed1 URL, got %q", sec)
	}
	if !moodTokens["lofi"] {
		t.Fatalf("expected lofi mood token to be detected")
	}

	primary := []utils.GetUrlTrack{
		{Id: "seed1", Title: "Kesariya Lofi"},           // already played -> must be filtered
		{Id: "t_only1", Title: "Normal Pop Song"},       // primary only
		{Id: "t_shared", Title: "Shayad Lofi Chill"},    // in both + lofi -> must rank #1
	}
	secondary := []utils.GetUrlTrack{
		{Id: "t_shared", Title: "Shayad Lofi Chill"},
		{Id: "t_sec", Title: "Tum Se Hi"},
	}

	merged := mergeSessionRecommendations(primary, secondary, recentIDs, recentTitles, moodTokens, 10)
	if len(merged) != 3 {
		t.Fatalf("expected 3 non-repeated tracks, got %d", len(merged))
	}
	if merged[0].Id != "t_shared" {
		t.Fatalf("expected shared mood track t_shared to rank #1, got %s", merged[0].Id)
	}
}

func TestSessionMoodWindowExpiry(t *testing.T) {
	r := &RoomState{
		recentManualSeeds: []sessionSeed{
			{TrackID: "old1", URL: "https://www.youtube.com/watch?v=old1", Title: "Old Song", PlayedAt: time.Now().Add(-20 * time.Minute)},
		},
	}
	sec, _, _, _ := r.snapshotSessionContextLocked("curr")
	if sec != "" {
		t.Fatalf("expected expired seed (>15m) to be pruned, got %q", sec)
	}
}
