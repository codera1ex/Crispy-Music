/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package disk

import (
	"os"
	"path/filepath"
	"sync"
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

func TestSweepConcurrentProtectionRegistrations(t *testing.T) {
	dir := t.TempDir()
	makeOld := func(name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("keep me"), 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		return path
	}
	held := makeOld("held.m4a")
	playingFile := makeOld("playing.m4a")
	downloadingFile := makeOld("downloading.m4a")
	freshFile := makeOld("fresh.m4a")

	releaseHold := Hold(held)
	defer releaseHold()
	SetPlaying(-10001, playingFile)
	defer SetPlaying(-10001, "")
	releaseDownload := Downloading()
	defer releaseDownload()
	Fresh(freshFile)

	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				SweepWithOptions(dir, SweepOptions{MaxAge: time.Hour, TempM4AMaxAge: time.Minute, MaxTotalBytes: 1})
				Fresh(freshFile)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			release := Hold(held)
			SetPlaying(-10001, playingFile)
			done := Downloading()
			Fresh(freshFile)
			done()
			release()
		}
	}()
	wg.Wait()
	for _, path := range []string{held, playingFile, downloadingFile, freshFile} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("protected/refreshed file %q was removed: %v", path, err)
		}
	}
}

func TestSweepConcurrentHoldAndSetPlaying(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "concurrent.m4a")
	if err := os.WriteFile(target, make([]byte, 32), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(target, old, old)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			rel := Hold(target)
			Fresh(target)
			SetPlaying(-100999, target)
			rel()
		}
		SetPlaying(-100999, "")
	}()
	for i := 0; i < 5; i++ {
		SweepWithOptions(dir, SweepOptions{MaxAge: time.Hour, TempM4AMaxAge: 10 * time.Minute, MaxTotalBytes: 1024})
	}
	<-done
}

func TestSweepDoesNotPanicOrCountMissingFiles(t *testing.T) {
	dir := t.TempDir()
	f1 := filepath.Join(dir, "f1.m4a")
	if err := os.WriteFile(f1, make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-5 * time.Minute)
	_ = os.Chtimes(f1, old, old)
	// Remove right before sweep with 1-byte cap; should complete cleanly.
	_ = os.Remove(f1)
	SweepWithOptions(dir, SweepOptions{MaxAge: time.Hour, TempM4AMaxAge: time.Hour, MaxTotalBytes: 1})
}

func TestSweepProtectsTDLibInPlaceDownloads(t *testing.T) {
	dir := t.TempDir()
	musicDir := filepath.Join(dir, "main", "music")
	tempDir := filepath.Join(dir, "main", "temp")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		t.Fatal(err)
	}

	inPlace := filepath.Join(musicDir, "file_15")
	tempFile := filepath.Join(tempDir, "partial.tmp")
	staleWebm := filepath.Join(dir, "old.webm")
	for _, p := range []string{inPlace, tempFile, staleWebm} {
		if err := os.WriteFile(p, []byte("payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-2 * time.Hour)
		_ = os.Chtimes(p, old, old)
	}

	SweepWithOptions(dir, SweepOptions{MaxAge: time.Minute, TempM4AMaxAge: time.Minute, MaxTotalBytes: 1})

	if _, err := os.Stat(inPlace); err != nil {
		t.Fatalf("expected TDLib in-place file_15 to be protected, got %v", err)
	}
	if _, err := os.Stat(tempFile); err != nil {
		t.Fatalf("expected TDLib temp file to be protected, got %v", err)
	}
	if _, err := os.Stat(staleWebm); !os.IsNotExist(err) {
		t.Fatalf("expected stale non-TDLib file to be removed, got %v", err)
	}
}
