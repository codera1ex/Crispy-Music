/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/utils"
)

func TestSpotifyDownloadRejectsInvalidURLAndOversizedPayload(t *testing.T) {
	dir := t.TempDir()
	enc := filepath.Join(dir, "a.enc")
	dec := filepath.Join(dir, "a.dec")

	if err := downloadAndDecrypt(&utils.TrackInfo{Id: "sp1", CdnURL: "ftp://example.com/a"}, enc, dec); err == nil {
		t.Fatal("expected invalid scheme URL to be rejected")
	}

	prevMax := config.MaxFileSize
	config.MaxFileSize = 16
	defer func() { config.MaxFileSize = prevMax }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte("A"), 64))
	}))
	defer srv.Close()

	err := downloadAndDecrypt(&utils.TrackInfo{Id: "sp2", CdnURL: srv.URL}, enc, dec)
	if err == nil || !strings.Contains(err.Error(), "exceeds max allowed") {
		t.Fatalf("expected max allowed size error, got %v", err)
	}
}
