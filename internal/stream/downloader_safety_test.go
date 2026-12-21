package stream

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/utils"
)

func restoreTDDownloadHooks(t *testing.T) {
	t.Helper()
	oldTimeout, oldGet, oldStart, oldFile, oldCancel := telegramDownloadTimeout, tgGetRemoteFile, tgStartDownload, tgGetFile, tgCancelDownload
	t.Cleanup(func() {
		telegramDownloadTimeout, tgGetRemoteFile, tgStartDownload, tgGetFile, tgCancelDownload = oldTimeout, oldGet, oldStart, oldFile, oldCancel
	})
}

func waitForDownloadSlots(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for len(tgDownloadSem) != n && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := len(tgDownloadSem); got != n {
		t.Fatalf("download semaphore length = %d, want %d", got, n)
	}
}

func TestDownloadTelegramFileCancelsAsyncDownloadOnTimeout(t *testing.T) {
	restoreTDDownloadHooks(t)
	waitForDownloadSlots(t, 0)
	telegramDownloadTimeout = 50 * time.Millisecond
	var cancels atomic.Int32
	tgGetRemoteFile = func(*td.Client, string) (*td.File, error) { return &td.File{Id: 17}, nil }
	tgStartDownload = func(*td.Client, int32) (*td.File, error) {
		return &td.File{Id: 17, Local: &td.LocalFile{IsDownloadingActive: true}}, nil
	}
	tgGetFile = func(*td.Client, int32) (*td.File, error) {
		return &td.File{Id: 17, Local: &td.LocalFile{IsDownloadingActive: true}}, nil
	}
	tgCancelDownload = func(*td.Client, int32) error { cancels.Add(1); return nil }

	started := time.Now()
	_, err := downloadTelegramFile(&utils.PlayerCache{TrackID: "remote-id"}, &td.Client{})
	if err == nil || time.Since(started) > 300*time.Millisecond {
		t.Fatalf("expected bounded timeout, err=%v elapsed=%s", err, time.Since(started))
	}
	if strings.Contains(err.Error(), "45s") {
		t.Fatalf("timeout error reported configured maximum instead of actual elapsed time: %v", err)
	}
	if cancels.Load() == 0 {
		t.Fatal("expected CancelDownloadFile to run on timeout")
	}
	waitForDownloadSlots(t, 0)

	localPath := filepath.Join(t.TempDir(), "done.m4a")
	if err := os.WriteFile(localPath, []byte("valid test media"), 0o600); err != nil {
		t.Fatal(err)
	}
	tgGetRemoteFile = func(*td.Client, string) (*td.File, error) { return &td.File{Id: 18}, nil }
	tgStartDownload = func(*td.Client, int32) (*td.File, error) {
		return &td.File{Id: 18, Local: &td.LocalFile{IsDownloadingCompleted: true, Path: localPath}}, nil
	}
	path, err := downloadTelegramFile(&utils.PlayerCache{TrackID: "next-id"}, &td.Client{})
	if err != nil || path != localPath {
		t.Fatalf("subsequent download failed: path=%q err=%v", path, err)
	}
	waitForDownloadSlots(t, 0)
}

func TestDownloadTelegramFileBoundsGetRemoteFileWait(t *testing.T) {
	restoreTDDownloadHooks(t)
	waitForDownloadSlots(t, 0)
	telegramDownloadTimeout = 40 * time.Millisecond
	release := make(chan struct{})
	tgGetRemoteFile = func(*td.Client, string) (*td.File, error) { <-release; return &td.File{Id: 22}, nil }
	started := time.Now()
	_, err := downloadTelegramFile(&utils.PlayerCache{TrackID: "blocked"}, &td.Client{})
	if err == nil || time.Since(started) > 250*time.Millisecond {
		t.Fatalf("lookup did not time out promptly: err=%v elapsed=%s", err, time.Since(started))
	}
	if len(tgDownloadSem) != 1 {
		t.Fatalf("stalled lookup must retain its slot until the operation returns; slots=%d", len(tgDownloadSem))
	}
	close(release)
	waitForDownloadSlots(t, 0)
}

func TestDownloadTelegramFileInactiveStateFailsFast(t *testing.T) {
	restoreTDDownloadHooks(t)
	waitForDownloadSlots(t, 0)
	telegramDownloadTimeout = time.Second
	var cancels atomic.Int32
	tgGetRemoteFile = func(*td.Client, string) (*td.File, error) { return &td.File{Id: 31}, nil }
	tgStartDownload = func(*td.Client, int32) (*td.File, error) { return &td.File{Id: 31, Local: &td.LocalFile{}}, nil }
	tgGetFile = func(*td.Client, int32) (*td.File, error) { return &td.File{Id: 31, Local: &td.LocalFile{}}, nil }
	tgCancelDownload = func(*td.Client, int32) error { cancels.Add(1); return nil }
	started := time.Now()
	_, err := downloadTelegramFile(&utils.PlayerCache{TrackID: "dead-file"}, &td.Client{})
	if !errors.Is(err, ErrTelegramDownloadInactive) {
		t.Fatalf("expected inactive sentinel, got %v", err)
	}
	if elapsed := time.Since(started); elapsed > 800*time.Millisecond {
		t.Fatalf("inactive download did not fail fast: %s", elapsed)
	}
	if cancels.Load() == 0 {
		t.Fatal("expected inactive download cancellation")
	}
}

func TestDownloadFileRejectsInvalidMediaAndRemovesPart(t *testing.T) {
	for name, body := range map[string]string{
		"empty": "",
		"html":  "<html>" + strings.Repeat("x", 12*1024),
		"json":  "{" + strings.Repeat("x", 12*1024),
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "audio.mp3")
			if _, err := downloadFile(server.URL, path, true); err == nil {
				t.Fatal("expected invalid media error")
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("final cache file exists after rejection: %v", err)
			}
			if _, err := os.Stat(path + ".part"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("partial file remains after rejection: %v", err)
			}
		})
	}
}

func TestDownloadFileRejectsTruncationAndAcceptsAudioMagic(t *testing.T) {
	truncated := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "20000")
		_, _ = io.WriteString(w, "short body")
	}))
	path := filepath.Join(t.TempDir(), "truncated.m4a")
	if _, err := downloadFile(truncated.URL, path, true); err == nil {
		t.Fatal("expected truncated response error")
	}
	truncated.Close()
	if _, err := os.Stat(path + ".part"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial file remains: %v", err)
	}

	validBody := make([]byte, 12*1024)
	copy(validBody[4:8], "ftyp")
	valid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(validBody)
	}))
	defer valid.Close()
	validPath := filepath.Join(t.TempDir(), "valid.m4a")
	if got, err := downloadFile(valid.URL, validPath, true); err != nil || got != validPath {
		t.Fatalf("valid audio magic was rejected: path=%q err=%v", got, err)
	}
}

func TestDownloadFileAcceptsValidAudioFormats(t *testing.T) {
	pad := strings.Repeat("A", 12*1024)
	cases := map[string][]byte{
		"m4a_ftyp":  append([]byte{0x00, 0x00, 0x00, 0x20, 'f', 't', 'y', 'p', 'M', '4', 'A', ' '}, pad...),
		"mp4_styp":  append([]byte{0x00, 0x00, 0x00, 0x18, 's', 't', 'y', 'p', 'm', 's', 'd', 'h'}, pad...),
		"mp4_moov":  append([]byte{0x00, 0x00, 0x00, 0x18, 'm', 'o', 'o', 'v', 0x00, 0x00, 0x00, 0x00}, pad...),
		"webm":      append([]byte{0x1a, 0x45, 0xdf, 0xa3, 0x9f, 0x42, 0x86, 0x81}, pad...),
		"mp3_id3":   append([]byte{'I', 'D', '3', 0x03, 0x00, 0x00, 0x00, 0x00}, pad...),
		"mp3_frame": append([]byte{0xff, 0xfb, 0x90, 0x64, 0x00, 0x00, 0x00, 0x00}, pad...),
		"aac_adts":  append([]byte{0xff, 0xf1, 0x50, 0x80, 0x00, 0x1f, 0xfc, 0x00}, pad...),
		"ogg":       append([]byte{'O', 'g', 'g', 'S', 0x00, 0x02, 0x00, 0x00}, pad...),
		"flac":      append([]byte{'f', 'L', 'a', 'C', 0x00, 0x00, 0x00, 0x22}, pad...),
		"wav":       append([]byte{'R', 'I', 'F', 'F', 0x24, 0x30, 0x00, 0x00, 'W', 'A', 'V', 'E'}, pad...),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write(payload)
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), name+".bin")
			got, err := downloadFile(server.URL, path, true)
			if err != nil {
				t.Fatalf("valid format %s rejected: %v", name, err)
			}
			if got != path {
				t.Fatalf("unexpected path: got=%q want=%q", got, path)
			}
		})
	}
}
