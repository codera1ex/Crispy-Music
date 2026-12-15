/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package disk

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSweepProtectsActiveAndQueuedFilesWhileEnforcingBounds(t *testing.T) {
	dir := t.TempDir()

	writeSized := func(name string, size int, age time.Duration) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := time.Now().Add(-age)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
		return p
	}

	expiredM4A := writeSized("expired_temp.m4a", 64, 45*time.Minute)
	heldM4A := writeSized("held_playing.m4a", 64, 2*time.Hour)
	queuedM4A := writeSized("queued_upcoming.m4a", 64, 2*time.Hour)
	playingM4A := writeSized("active_playing.m4a", 64, 2*time.Hour)
	freshOldest := writeSized("fresh_oldest.m4a", 60, 10*time.Minute)
	freshNewest := writeSized("fresh_newest.m4a", 60, 2*time.Minute)

	releaseHold := Hold(heldM4A)
	t.Cleanup(releaseHold)

	SetPlaying(-100123, playingM4A)
	t.Cleanup(func() { SetPlaying(-100123, "") })

	RegisterActiveFilesProvider(func() []string { return []string{queuedM4A} })
	t.Cleanup(func() { RegisterActiveFilesProvider(nil) })

	SweepWithOptions(dir, SweepOptions{
		MaxAge:        2 * time.Hour,
		TempM4AMaxAge: 30 * time.Minute,
		MaxTotalBytes: 80, // forces eviction of fresh_oldest.m4a while keeping fresh_newest.m4a
	})

	if _, err := os.Stat(expiredM4A); !os.IsNotExist(err) {
		t.Fatalf("expected expired .m4a file to be deleted")
	}
	if _, err := os.Stat(freshOldest); !os.IsNotExist(err) {
		t.Fatalf("expected oldest unprotected file to be evicted under byte cap")
	}
	if _, err := os.Stat(freshNewest); err != nil {
		t.Fatalf("expected newest unprotected file within cap to survive, err=%v", err)
	}
	for _, protected := range []string{heldM4A, queuedM4A, playingM4A} {
		if _, err := os.Stat(protected); err != nil {
			t.Fatalf("expected protected file %s to survive cleanup, err=%v", protected, err)
		}
	}
}
