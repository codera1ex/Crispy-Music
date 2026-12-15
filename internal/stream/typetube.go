/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/utils"
)

const (
	typeTubeMetaTimeout     = 10 * time.Second
	typeTubeDownloadTimeout = 45 * time.Second
	typeTubeMaxBodyBytes    = 2 << 20
)

var (
	ErrTypeTubeDisabled        = errors.New("typetube: disabled (TYPETUBE_API_KEY not set)")
	ErrTypeTubeRegionalBlocked = errors.New("typetube: track restricted to cluster region (HTTP 403)")
	ErrTypeTubeUnavailable     = errors.New("typetube: service unavailable")
)

// TypeTubeTrack represents resolved track metadata & stream URL from TypeTube.
type TypeTubeTrack struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Artist    string `json:"artist"`
	Channel   string `json:"channel"`
	Duration  int    `json:"duration"`
	Thumbnail string `json:"thumbnail"`
	URL       string `json:"url"`
	StreamURL string `json:"streamUrl"`
	CdnURL    string `json:"cdnUrl"`
	Ext       string `json:"ext"`
}

type typeTubeProvider interface {
	Search(ctx context.Context, query string, limit int) ([]utils.GetUrlTrack, error)
	ResolveTrack(ctx context.Context, videoIDOrURL string) (*TypeTubeTrack, error)
	DownloadAudio(ctx context.Context, videoIDOrURL, destDir string) (string, error)
	FetchLyrics(ctx context.Context, trackURL string) (*Lyrics, error)
}

var (
	typeTubeMu       sync.RWMutex
	typeTubeClient   typeTubeProvider = newHTTPTypeTubeClient()
)

func typeTubeEnabled() bool {
	return strings.TrimSpace(config.TypeTubeAPIKey) != ""
}

func currentTypeTube() typeTubeProvider {
	typeTubeMu.RLock()
	p := typeTubeClient
	typeTubeMu.RUnlock()
	return p
}

// SetTypeTubeProviderForTest swaps the TypeTube provider implementation for unit tests.
func SetTypeTubeProviderForTest(p typeTubeProvider) func() {
	typeTubeMu.Lock()
	prev := typeTubeClient
	if p == nil {
		typeTubeClient = newHTTPTypeTubeClient()
	} else {
		typeTubeClient = p
	}
	typeTubeMu.Unlock()
	return func() {
		typeTubeMu.Lock()
		typeTubeClient = prev
		typeTubeMu.Unlock()
	}
}

type httpTypeTubeClient struct {
	metaClient *http.Client
	dlClient   *http.Client
}

func newHTTPTypeTubeClient() *httpTypeTubeClient {
	return &httpTypeTubeClient{
		metaClient: &http.Client{Timeout: typeTubeMetaTimeout},
		dlClient:   &http.Client{Timeout: typeTubeDownloadTimeout},
	}
}

func (c *httpTypeTubeClient) baseURL() string {
	base := strings.TrimRight(strings.TrimSpace(config.TypeTubeBaseURL), "/")
	if base == "" {
		return "https://api.typetube.xyz"
	}
	return base
}

func (c *httpTypeTubeClient) doJSON(ctx context.Context, path string, query url.Values, out any) error {
	if !typeTubeEnabled() {
		return ErrTypeTubeDisabled
	}
	endpoint := c.baseURL() + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-API-Key", config.TypeTubeAPIKey)
	req.Header.Set("Authorization", "Bearer "+config.TypeTubeAPIKey)
	req.Header.Set("Accept", "application/json")
	if cluster := strings.TrimSpace(config.TypeTubeCluster); cluster != "" {
		req.Header.Set("X-TypeTube-Cluster", cluster)
	}

	resp, err := c.metaClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrTypeTubeUnavailable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return ErrTypeTubeRegionalBlocked
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: status %d", ErrTypeTubeUnavailable, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, typeTubeMaxBodyBytes+1))
	if err != nil || len(body) > typeTubeMaxBodyBytes {
		return fmt.Errorf("%w: invalid response body", ErrTypeTubeUnavailable)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%w: decode json: %v", ErrTypeTubeUnavailable, err)
	}
	return nil
}

func clampDurationInt32(d int) int32 {
	if d <= 0 {
		return 0
	}
	if d > math.MaxInt32 {
		return math.MaxInt32
	}
	return int32(d)
}

func toGetUrlTrack(t TypeTubeTrack) utils.GetUrlTrack {
	watchURL := t.URL
	if watchURL == "" && t.ID != "" {
		watchURL = "https://www.youtube.com/watch?v=" + t.ID
	}
	artist := t.Channel
	if artist == "" {
		artist = t.Artist
	}
	return utils.GetUrlTrack{
		Id:        t.ID,
		Title:     t.Title,
		Channel:   artist,
		Duration:  clampDurationInt32(t.Duration),
		Thumbnail: t.Thumbnail,
		Url:       watchURL,
		Platform:  utils.YouTube,
	}
}

func (c *httpTypeTubeClient) Search(ctx context.Context, query string, limit int) ([]utils.GetUrlTrack, error) {
	if !typeTubeEnabled() {
		return nil, ErrTypeTubeDisabled
	}
	if limit <= 0 {
		limit = 10
	}
	var resp struct {
		Results []TypeTubeTrack `json:"results"`
	}
	q := url.Values{
		"query": {strings.TrimSpace(query)},
		"limit": {fmt.Sprintf("%d", limit)},
	}
	if err := c.doJSON(ctx, "/api/search", q, &resp); err != nil {
		return nil, err
	}
	tracks := make([]utils.GetUrlTrack, 0, len(resp.Results))
	for _, r := range resp.Results {
		if r.ID == "" && r.URL == "" {
			continue
		}
		tracks = append(tracks, toGetUrlTrack(r))
	}
	return tracks, nil
}

func (c *httpTypeTubeClient) ResolveTrack(ctx context.Context, videoIDOrURL string) (*TypeTubeTrack, error) {
	if !typeTubeEnabled() {
		return nil, ErrTypeTubeDisabled
	}
	q := url.Values{"url": {strings.TrimSpace(videoIDOrURL)}}
	var track TypeTubeTrack
	if err := c.doJSON(ctx, "/api/track", q, &track); err != nil {
		return nil, err
	}
	if track.ID == "" && track.StreamURL == "" && track.CdnURL == "" {
		return nil, fmt.Errorf("%w: empty track payload", ErrTypeTubeUnavailable)
	}
	return &track, nil
}

func (c *httpTypeTubeClient) DownloadAudio(ctx context.Context, videoIDOrURL, destDir string) (string, error) {
	if !typeTubeEnabled() {
		return "", ErrTypeTubeDisabled
	}
	track, err := c.ResolveTrack(ctx, videoIDOrURL)
	if err != nil {
		return "", err
	}
	streamURL := strings.TrimSpace(track.StreamURL)
	if streamURL == "" {
		streamURL = strings.TrimSpace(track.CdnURL)
	}
	if streamURL == "" {
		return "", fmt.Errorf("%w: no stream URL returned", ErrTypeTubeUnavailable)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-API-Key", config.TypeTubeAPIKey)
	req.Header.Set("Authorization", "Bearer "+config.TypeTubeAPIKey)
	if cluster := strings.TrimSpace(config.TypeTubeCluster); cluster != "" {
		req.Header.Set("X-TypeTube-Cluster", cluster)
	}

	resp, err := c.dlClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrTypeTubeUnavailable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return "", ErrTypeTubeRegionalBlocked
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: stream status %d", ErrTypeTubeUnavailable, resp.StatusCode)
	}

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", err
	}
	ext := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(track.Ext)), ".")
	if ext == "" {
		ext = "m4a"
	}
	id := strings.TrimSpace(track.ID)
	if id == "" {
		id = sanitizeFileID(videoIDOrURL)
	}
	finalPath := filepath.Join(destDir, id+"."+ext)
	tmp, err := os.CreateTemp(destDir, ".typetube-*."+ext)
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	written, err := io.Copy(tmp, resp.Body)
	if closeErr := tmp.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil || written == 0 {
		if err == nil {
			err = fmt.Errorf("empty audio stream")
		}
		return "", err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", err
	}
	cleanupTmp = false
	return finalPath, nil
}

func (c *httpTypeTubeClient) FetchLyrics(ctx context.Context, trackURL string) (*Lyrics, error) {
	if !typeTubeEnabled() {
		return nil, ErrTypeTubeDisabled
	}
	q := url.Values{"url": {strings.TrimSpace(trackURL)}}
	var lyrics Lyrics
	if err := c.doJSON(ctx, "/api/lyrics", q, &lyrics); err != nil {
		return nil, err
	}
	return &lyrics, nil
}

func sanitizeFileID(raw string) string {
	if vid := extractVideoID(raw); vid != "" {
		return vid
	}
	clean := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, raw)
	if len(clean) > 32 {
		clean = clean[:32]
	}
	if clean == "" {
		return "track"
	}
	return clean
}

func tryTypeTubeSearch(query string, limit int) ([]utils.GetUrlTrack, bool) {
	if !typeTubeEnabled() {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), typeTubeMetaTimeout)
	defer cancel()
	tracks, err := currentTypeTube().Search(ctx, query, limit)
	if err != nil {
		slog.Warn("[TypeTube] Search failed; falling back to native YouTube search", "query", query, "regional_403", errors.Is(err, ErrTypeTubeRegionalBlocked), "error", err)
		return nil, false
	}
	if len(tracks) == 0 {
		return nil, false
	}
	return tracks, true
}

func tryTypeTubeResolve(videoIDOrURL string) (*utils.GetUrlTrack, bool) {
	if !typeTubeEnabled() {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), typeTubeMetaTimeout)
	defer cancel()
	tr, err := currentTypeTube().ResolveTrack(ctx, videoIDOrURL)
	if err != nil {
		slog.Warn("[TypeTube] Track resolve failed; falling back to native resolver", "target", videoIDOrURL, "regional_403", errors.Is(err, ErrTypeTubeRegionalBlocked), "error", err)
		return nil, false
	}
	resolved := toGetUrlTrack(*tr)
	return &resolved, true
}

func tryTypeTubeDownload(videoID string) (string, bool) {
	if !typeTubeEnabled() || strings.TrimSpace(videoID) == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), typeTubeDownloadTimeout)
	defer cancel()
	path, err := currentTypeTube().DownloadAudio(ctx, videoID, config.DownloadsDir)
	if err != nil || path == "" {
		slog.Warn("[TypeTube] Audio download failed; falling back to existing downloader", "video_id", videoID, "regional_403", errors.Is(err, ErrTypeTubeRegionalBlocked), "error", err)
		return "", false
	}
	slog.Info("[TypeTube] Audio downloaded via TypeTube", "video_id", videoID, "path", path)
	return path, true
}
