/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/utils"
)

const (
	defaultFilePerm        = 0644
	spotifyDownloadTimeout = 60 * time.Second
	defaultSpotifyMaxBytes = int64(100 << 20) // 100 MiB fallback cap
)

var spotifyHTTPClient = &http.Client{
	Timeout: spotifyDownloadTimeout,
}

var (
	errMissingKey    = errors.New("missing CDN key")
	errFileNotFound  = errors.New("file not found")
	errInvalidHexKey = errors.New("invalid hex key")
	errInvalidAESIV  = errors.New("invalid AES IV")
)

func processSpotify(track *utils.TrackInfo) (string, error) {
	downloadsDir := config.DownloadsDir
	sanitizedTrackID := filepath.Base(track.Id)

	outputFile := filepath.Join(downloadsDir, fmt.Sprintf("%s.ogg", sanitizedTrackID))
	if _, err := os.Stat(outputFile); err == nil {
		slog.Info("The file already exists", "arg1", outputFile)
		return outputFile, nil
	}

	if track.Key == "" {
		return "", errMissingKey
	}

	startTime := time.Now()
	defer func() {
		slog.Info("The process was completed in .", "duration", time.Since(startTime))
	}()

	encryptedFile := filepath.Join(downloadsDir, fmt.Sprintf("%s.encrypted", sanitizedTrackID))
	decryptedFile := filepath.Join(downloadsDir, fmt.Sprintf("%s_decrypted.ogg", sanitizedTrackID))

	defer func() {
		_ = os.Remove(encryptedFile)
		_ = os.Remove(decryptedFile)
	}()

	if err := downloadAndDecrypt(track, encryptedFile, decryptedFile); err != nil {
		slog.Info("Failed to download and decrypt the file", "error", err)
		return "", err
	}

	if err := rebuildOGG(decryptedFile); err != nil {
		return "", err
	}
	if err := utils.RepairOGG(decryptedFile, outputFile); err != nil {
		return "", fmt.Errorf("repair OGG: %w", err)
	}
	return outputFile, nil
}

func spotifyMaxDownloadBytes() int64 {
	if config.MaxFileSize > 0 {
		return config.MaxFileSize
	}
	return defaultSpotifyMaxBytes
}

func downloadAndDecrypt(track *utils.TrackInfo, encryptedPath, decryptedPath string) error {
	if track == nil {
		return errors.New("nil spotify track")
	}
	rawURL := strings.TrimSpace(track.CdnURL)
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return fmt.Errorf("invalid spotify CDN URL")
	}

	ctx, cancel := context.WithTimeout(context.Background(), spotifyDownloadTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("build spotify request: %w", err)
	}
	resp, err := spotifyHTTPClient.Do(req)
	if err != nil {
		slog.Warn("[SpotifyDL] HTTP download failed", "track_id", track.Id, "error", err)
		return fmt.Errorf("failed to download the file: %w", err)
	}

	defer func(Body io.ReadCloser) {
		_ = Body.Close()
	}(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	maxBytes := spotifyMaxDownloadBytes()
	if resp.ContentLength > maxBytes {
		return fmt.Errorf("spotify file size (%d bytes) exceeds max allowed (%d bytes)", resp.ContentLength, maxBytes)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		slog.Warn("[SpotifyDL] Failed reading response body", "track_id", track.Id, "error", err)
		return fmt.Errorf("failed to read the response body: %w", err)
	}
	if int64(len(data)) > maxBytes {
		slog.Warn("[SpotifyDL] Response exceeded max download size", "track_id", track.Id, "max_bytes", maxBytes)
		return fmt.Errorf("spotify download exceeds max allowed size (%d bytes)", maxBytes)
	}

	if err := os.WriteFile(encryptedPath, data, defaultFilePerm); err != nil {
		return fmt.Errorf("failed to write the encrypted file: %w", err)
	}

	decryptedData, decryptTime, err := decryptAudioFile(encryptedPath, track.Key)
	if err != nil {
		return fmt.Errorf("failed to decrypt the audio file: %w", err)
	}

	slog.Info("Decryption was completed in .", "duration", decryptTime)
	return os.WriteFile(decryptedPath, decryptedData, defaultFilePerm)
}

// decryptAudioFile decrypts an audio file using AES-CTR encryption.
func decryptAudioFile(filePath, hexKey string) ([]byte, string, error) {
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		return nil, "", fmt.Errorf("%w: %s", errFileNotFound, filePath)
	}

	key, err := hex.DecodeString(hexKey)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", errInvalidHexKey, err)
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read the file: %w", err)
	}

	audioAesIv, err := hex.DecodeString("72e067fbddcbcf77ebe8bc643f630d93")
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", errInvalidAESIV, err)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, "", fmt.Errorf("failed to create the AES cipher: %w", err)
	}

	startTime := time.Now()
	ctr := cipher.NewCTR(block, audioAesIv)
	decrypted := make([]byte, len(data))
	ctr.XORKeyStream(decrypted, data)

	return decrypted, fmt.Sprintf("%dms", time.Since(startTime).Milliseconds()), nil
}

// rebuildOGG reconstructs the OGG header of a given file by patching specific offsets.
func rebuildOGG(filename string) error {
	file, err := os.OpenFile(filename, os.O_RDWR, defaultFilePerm)
	if err != nil {
		return fmt.Errorf("error opening the file: %w", err)
	}
	defer func(file *os.File) {
		_ = file.Close()
	}(file)

	writeAt := func(offset int64, data string) error {
		_, err := file.WriteAt([]byte(data), offset)
		return err
	}

	patches := map[int64]string{
		0:  "OggS",
		6:  "\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00",
		26: "\x01\x1E\x01vorbis",
		39: "\x02",
		40: "\x44\xAC\x00\x00",
		48: "\x00\xE2\x04\x00",
		56: "\xB8\x01",
		58: "OggS",
		62: "\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00",
	}

	for offset, data := range patches {
		if err := writeAt(offset, data); err != nil {
			return fmt.Errorf("failed to write at offset %d: %w", offset, err)
		}
	}

	return nil
}
