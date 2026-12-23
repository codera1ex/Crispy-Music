/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package config

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	cookiesDr = "src/cookies"

	maxCookieSize = 10 << 20 // 10 MiB

	requestTimeout = 30 * time.Second
)

var (
	cookieHTTPClient = &http.Client{
		Timeout: requestTimeout,
	}
	cookiesMu sync.RWMutex
)

// GetCookiesPaths returns a thread-safe snapshot copy of configured cookie file paths.
func GetCookiesPaths() []string {
	cookiesMu.RLock()
	defer cookiesMu.RUnlock()
	if len(CookiesPath) == 0 {
		return nil
	}
	out := make([]string, len(CookiesPath))
	copy(out, CookiesPath)
	return out
}

// fetchContent downloads content from Pastebin, Batbin, or a direct URL.
func fetchContent(rawURL string) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", fmt.Errorf("empty URL")
	}

	downloadURL, err := resolveRawURL(rawURL)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequest(http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", fmt.Errorf("create request for %q: %w", downloadURL, err)
	}

	req.Header.Set("User-Agent", "CrispyMusic/1.0")

	resp, err := cookieHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("request %q: %w", downloadURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf(
			"unexpected HTTP status %s for %q",
			resp.Status,
			downloadURL,
		)
	}

	// Prevent unexpectedly large responses from consuming memory.
	reader := io.LimitReader(resp.Body, maxCookieSize+1)

	body, err := io.ReadAll(reader)
	if err != nil {
		return "", fmt.Errorf("read response from %q: %w", downloadURL, err)
	}

	if len(body) > maxCookieSize {
		return "", fmt.Errorf(
			"response from %q exceeds maximum size of %d bytes",
			downloadURL,
			maxCookieSize,
		)
	}

	return string(body), nil
}

// resolveRawURL converts supported paste services into their raw URLs.
func resolveRawURL(rawURL string) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("invalid URL %q: %w", rawURL, err)
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("unsupported URL scheme %q", parsed.Scheme)
	}

	host := strings.ToLower(parsed.Hostname())
	path := strings.Trim(parsed.Path, "/")

	switch host {
	case "pastebin.com", "www.pastebin.com":
		if path == "" {
			return "", fmt.Errorf("invalid Pastebin URL %q", rawURL)
		}

		id, _, _ := strings.Cut(path, "/")
		return "https://pastebin.com/raw/" + id, nil

	case "batbin.me", "www.batbin.me":
		if path == "" {
			return "", fmt.Errorf("invalid Batbin URL %q", rawURL)
		}

		id, _, _ := strings.Cut(path, "/")
		return "https://batbin.me/raw/" + id, nil

	default:
		return rawURL, nil
	}
}

// saveContent saves content to the cookies directory and returns the file path.
func saveContent(sourceURL, content string) (string, error) {
	filename := cookieFilename(sourceURL)

	if err := os.MkdirAll(cookiesDr, 0o750); err != nil {
		return "", fmt.Errorf("create cookies directory: %w", err)
	}

	filePath := filepath.Join(cookiesDr, filename)

	if err := os.WriteFile(filePath, []byte(content), 0o600); err != nil {
		return "", fmt.Errorf("write cookie file %q: %w", filePath, err)
	}

	return filePath, nil
}

// cookieFilename creates a safe filename from the source URL.
func cookieFilename(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err == nil {
		if path := strings.Trim(parsed.Path, "/"); path != "" {
			name := filepath.Base(path)
			name = sanitizeFilename(name)

			if name != "" && name != "." && name != ".." {
				return name + ".txt"
			}
		}

		if parsed.Hostname() != "" {
			return sanitizeFilename(parsed.Hostname()) + ".txt"
		}
	}

	return "cookie.txt"
}

// sanitizeFilename removes characters that could make the filename unsafe.
func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)

	var builder strings.Builder
	builder.Grow(len(name))

	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
			builder.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			builder.WriteRune(r)
		case r >= '0' && r <= '9':
			builder.WriteRune(r)
		case r == '-', r == '_', r == '.':
			builder.WriteRune(r)
		default:
			builder.WriteByte('_')
		}
	}

	name = strings.Trim(builder.String(), "._")

	if name == "" {
		return "cookie"
	}

	return name
}

func saveAllCookies(urls []string) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("recovered panic in cookie downloader", "panic", r)
		}
	}()
	if len(urls) == 0 {
		return
	}

	var wg sync.WaitGroup

	for _, rawURL := range urls {
		rawURL = strings.TrimSpace(rawURL)
		if rawURL == "" {
			continue
		}

		wg.Add(1)

		go func(rawURL string) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					slog.Error("recovered panic downloading cookie", "url", rawURL, "panic", r)
				}
			}()

			content, err := fetchContent(rawURL)
			if err != nil {
				slog.Warn("failed to fetch cookies", "url", rawURL, "error", err)
				return
			}

			path, err := saveContent(rawURL, content)
			if err != nil {
				slog.Warn("failed to save cookies", "url", rawURL, "error", err)
				return
			}

			cookiesMu.Lock()
			CookiesPath = append(CookiesPath, path)
			cookiesMu.Unlock()

			slog.Debug("cookies downloaded", "url", rawURL, "path", path)
		}(rawURL)
	}

	wg.Wait()

	cookiesMu.RLock()
	savedCount := len(CookiesPath)
	cookiesMu.RUnlock()
	slog.Info("cookie downloads completed", "requested", len(urls), "saved", savedCount)
}

var (
	cookieRefreshMu      sync.Mutex
	cookieRefreshRunning bool
	lastCookieRefreshAt  time.Time
	cookieRefreshMinGap  = 10 * time.Minute
)

// RemoveCookiePath removes a stale or expired cookie file path from CookiesPath.
func RemoveCookiePath(target string) {
	target = strings.TrimSpace(target)
	if target == "" {
		return
	}
	cookiesMu.Lock()
	defer cookiesMu.Unlock()
	if len(CookiesPath) == 0 {
		return
	}
	filtered := CookiesPath[:0]
	for _, existing := range CookiesPath {
		if existing != target {
			filtered = append(filtered, existing)
		}
	}
	CookiesPath = append([]string(nil), filtered...)
}

// ReplaceCookiesPaths atomically replaces CookiesPath with deduplicated existing paths.
func ReplaceCookiesPaths(paths []string) {
	seen := make(map[string]struct{}, len(paths))
	next := make([]string, 0, len(paths))
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		if info, err := os.Stat(p); err != nil || info.Size() == 0 {
			continue
		}
		seen[p] = struct{}{}
		next = append(next, p)
	}
	cookiesMu.Lock()
	CookiesPath = next
	cookiesMu.Unlock()
}

// RefreshCookiesFromURL rate-limits and coalesces re-downloading COOKIES_URL on bot-check errors.
func RefreshCookiesFromURL(reason string) {
	rawURLs := processCookieURLs(os.Getenv("COOKIES_URL"))
	if len(rawURLs) == 0 {
		return
	}
	cookieRefreshMu.Lock()
	if cookieRefreshRunning || (!lastCookieRefreshAt.IsZero() && time.Since(lastCookieRefreshAt) < cookieRefreshMinGap) {
		cookieRefreshMu.Unlock()
		return
	}
	cookieRefreshRunning = true
	lastCookieRefreshAt = time.Now()
	cookieRefreshMu.Unlock()

	go func() {
		defer func() {
			cookieRefreshMu.Lock()
			cookieRefreshRunning = false
			cookieRefreshMu.Unlock()
		}()

		if err := os.MkdirAll(cookiesDr, 0o750); err != nil {
			slog.Warn("failed to create cookies directory on refresh", "reason", reason, "error", err)
			return
		}
		before := GetCookiesPaths()
		saveAllCookies(rawURLs)
		after := GetCookiesPaths()
		// Keep only newly downloaded/valid paths if any succeeded; otherwise retain surviving ones.
		if len(after) > len(before) {
			beforeSet := make(map[string]struct{}, len(before))
			for _, b := range before {
				beforeSet[b] = struct{}{}
			}
			fresh := make([]string, 0, len(after))
			for _, a := range after {
				if _, existed := beforeSet[a]; !existed {
					fresh = append(fresh, a)
				}
			}
			if len(fresh) > 0 {
				ReplaceCookiesPaths(fresh)
			}
		}
		slog.Info("cookies refresh completed", "reason", reason, "count", len(GetCookiesPaths()))
	}()
}
