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
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"
)

const (
	typeTubeMetaTimeout     = 10 * time.Second
	typeTubeDownloadTimeout = 18 * time.Second
	typeTubeMaxBodyBytes    = 4 << 20
)

var (
	ErrTypeTubeDisabled        = errors.New("typetube: disabled (TYPETUBE_API_KEY not set)")
	ErrTypeTubeRegionalBlocked = errors.New("typetube: track restricted to cluster region (HTTP 403)")
	ErrTypeTubeQuotaExhausted  = errors.New("typetube: quota or credit exhausted")
	ErrTypeTubeUnavailable     = errors.New("typetube: service unavailable")
)

const (
	typeTubeMaxConsecutiveFails = 5
	typeTubeFailureCooldown     = 2 * time.Minute
	typeTubeQuotaCooldown       = 5 * time.Minute
)

var (
	typeTubeCircuitMu        sync.Mutex
	typeTubeConsecutiveFails int
	typeTubeCooldownUntil    time.Time
)

// ResetTypeTubeCircuitForTest clears the TypeTube fallback circuit breaker state in unit tests.
func ResetTypeTubeCircuitForTest() {
	typeTubeCircuitMu.Lock()
	typeTubeConsecutiveFails = 0
	typeTubeCooldownUntil = time.Time{}
	typeTubeCircuitMu.Unlock()
}

func typeTubeCircuitOpen() bool {
	typeTubeCircuitMu.Lock()
	defer typeTubeCircuitMu.Unlock()
	return !typeTubeCooldownUntil.IsZero() && time.Now().Before(typeTubeCooldownUntil)
}

func recordTypeTubeSuccess() {
	typeTubeCircuitMu.Lock()
	typeTubeConsecutiveFails = 0
	typeTubeCooldownUntil = time.Time{}
	typeTubeCircuitMu.Unlock()
}

func recordTypeTubeFailure(err error) {
	if err == nil {
		return
	}
	typeTubeCircuitMu.Lock()
	defer typeTubeCircuitMu.Unlock()
	if errors.Is(err, ErrTypeTubeQuotaExhausted) {
		typeTubeCooldownUntil = time.Now().Add(typeTubeQuotaCooldown)
		return
	}
	typeTubeConsecutiveFails++
	if typeTubeConsecutiveFails >= typeTubeMaxConsecutiveFails {
		typeTubeCooldownUntil = time.Now().Add(typeTubeFailureCooldown)
	}
}

func isTypeTubeQuotaResponse(statusCode int, snippet string) bool {
	if statusCode == http.StatusPaymentRequired || statusCode == http.StatusTooManyRequests {
		return true
	}
	lower := strings.ToLower(snippet)
	return strings.Contains(lower, "quota") ||
		strings.Contains(lower, "credit") ||
		strings.Contains(lower, "insufficient") ||
		strings.Contains(lower, "limit exceeded")
}

type typeTubeAudioStream struct {
	Itag     int    `json:"itag"`
	Bitrate  int    `json:"bitrate"`
	MimeType string `json:"mimeType"`
	URL      string `json:"url"`
	Quality  string `json:"quality"`
	IsHiFi   bool   `json:"isHiFi"`
}

// TypeTubeTrack represents resolved track metadata & stream URL from TypeTube.
type TypeTubeTrack struct {
	ID           string                `json:"id"`
	Title        string                `json:"title"`
	Artist       string                `json:"artist"`
	Channel      string                `json:"channel"`
	Duration     int                   `json:"duration"`
	Thumbnail    string                `json:"thumbnail"`
	URL          string                `json:"url"`
	StreamURL    string                `json:"streamUrl"`
	CdnURL       string                `json:"cdnUrl"`
	Ext          string                `json:"ext"`
	BestAudio    *typeTubeAudioStream  `json:"bestAudio"`
	AudioStreams []typeTubeAudioStream `json:"audioStreams"`
}

func (t TypeTubeTrack) audioStreamURLAndExt() (string, string) {
	if u := strings.TrimSpace(t.StreamURL); u != "" {
		return u, normalizeAudioExt(t.Ext, "")
	}
	if u := strings.TrimSpace(t.CdnURL); u != "" {
		return u, normalizeAudioExt(t.Ext, "")
	}
	if t.BestAudio != nil && strings.TrimSpace(t.BestAudio.URL) != "" {
		return strings.TrimSpace(t.BestAudio.URL), normalizeAudioExt(t.Ext, t.BestAudio.MimeType)
	}
	for _, s := range t.AudioStreams {
		if strings.TrimSpace(s.URL) != "" {
			return strings.TrimSpace(s.URL), normalizeAudioExt(t.Ext, s.MimeType)
		}
	}
	return "", normalizeAudioExt(t.Ext, "")
}

func normalizeAudioExt(rawExt, mimeType string) string {
	ext := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(rawExt)), ".")
	if ext != "" {
		return ext
	}
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	switch {
	case strings.Contains(mt, "audio/mp4"), strings.Contains(mt, "mp4a"):
		return "m4a"
	case strings.Contains(mt, "audio/webm"), strings.Contains(mt, "opus"):
		return "webm"
	case strings.Contains(mt, "audio/mpeg"), strings.Contains(mt, "mp3"):
		return "mp3"
	default:
		return "webm"
	}
}

func normalizeResolveTarget(videoIDOrURL string) string {
	trimmed := strings.TrimSpace(videoIDOrURL)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		return trimmed
	}
	if vid := extractVideoID(trimmed); vid != "" {
		return "https://www.youtube.com/watch?v=" + vid
	}
	return trimmed
}

type typeTubeProvider interface {
	Search(ctx context.Context, query string, limit int) ([]utils.GetUrlTrack, error)
	ResolveTrack(ctx context.Context, videoIDOrURL string) (*TypeTubeTrack, error)
	DownloadAudio(ctx context.Context, videoIDOrURL, destDir string) (string, error)
	FetchLyrics(ctx context.Context, trackURL string) (*Lyrics, error)
}

var (
	typeTubeMu     sync.RWMutex
	typeTubeClient typeTubeProvider = newHTTPTypeTubeClient()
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
		errSnippetBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		errSnippet := strings.TrimSpace(string(errSnippetBytes))
		if isTypeTubeQuotaResponse(resp.StatusCode, errSnippet) {
			return fmt.Errorf("%w: status %d", ErrTypeTubeQuotaExhausted, resp.StatusCode)
		}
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

func (c *httpTypeTubeClient) Search(ctx context.Context, query string, _ int) ([]utils.GetUrlTrack, error) {
	if !typeTubeEnabled() {
		return nil, ErrTypeTubeDisabled
	}
	var track TypeTubeTrack
	q := url.Values{
		"q": {strings.TrimSpace(query)},
	}
	if err := c.doJSON(ctx, "/music", q, &track); err != nil {
		return nil, err
	}
	if track.ID == "" && track.URL == "" {
		return nil, nil
	}
	return []utils.GetUrlTrack{toGetUrlTrack(track)}, nil
}

func (c *httpTypeTubeClient) ResolveTrack(ctx context.Context, videoIDOrURL string) (*TypeTubeTrack, error) {
	if !typeTubeEnabled() {
		return nil, ErrTypeTubeDisabled
	}
	target := normalizeResolveTarget(videoIDOrURL)
	if target == "" {
		return nil, fmt.Errorf("%w: empty track target", ErrTypeTubeUnavailable)
	}
	q := url.Values{"url": {target}}
	var track TypeTubeTrack
	if err := c.doJSON(ctx, "/resolve", q, &track); err != nil {
		return nil, err
	}
	streamURL, _ := track.audioStreamURLAndExt()
	if track.ID == "" && streamURL == "" {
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
	streamURL, ext := track.audioStreamURLAndExt()
	if streamURL == "" {
		return "", fmt.Errorf("%w: no stream URL returned", ErrTypeTubeUnavailable)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return "", err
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
	if err := c.doJSON(ctx, "/lyrics", q, &lyrics); err != nil {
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
	if !typeTubeEnabled() || typeTubeCircuitOpen() {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), typeTubeMetaTimeout)
	defer cancel()
	tracks, err := currentTypeTube().Search(ctx, query, limit)
	if err != nil {
		recordTypeTubeFailure(err)
		slog.Warn("[TypeTube] Search failed; falling back to native YouTube search",
			"query", query,
			"quota_exhausted", errors.Is(err, ErrTypeTubeQuotaExhausted),
			"regional_403", errors.Is(err, ErrTypeTubeRegionalBlocked),
			"error", err,
		)
		return nil, false
	}
	var matched []utils.GetUrlTrack
	for _, tr := range tracks {
		if store.IsQueryMatchValid(query, tr.Title, tr.Channel, tr.Duration) {
			matched = append(matched, tr)
		}
	}
	if len(matched) == 0 {
		if len(tracks) > 0 {
			slog.Warn("[TypeTube] Search result mismatched query; falling back to native YouTube search",
				"query", query,
				"resolved_title", tracks[0].Title,
				"duration_sec", tracks[0].Duration,
			)
		}
		return nil, false
	}
	recordTypeTubeSuccess()
	return matched, true
}

func tryTypeTubeResolve(videoIDOrURL string) (*utils.GetUrlTrack, bool) {
	if !typeTubeEnabled() || typeTubeCircuitOpen() {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), typeTubeMetaTimeout)
	defer cancel()
	tr, err := currentTypeTube().ResolveTrack(ctx, videoIDOrURL)
	if err != nil {
		recordTypeTubeFailure(err)
		slog.Warn("[TypeTube] Track resolve failed; falling back to native resolver",
			"target", videoIDOrURL,
			"quota_exhausted", errors.Is(err, ErrTypeTubeQuotaExhausted),
			"regional_403", errors.Is(err, ErrTypeTubeRegionalBlocked),
			"error", err,
		)
		return nil, false
	}
	recordTypeTubeSuccess()
	resolved := toGetUrlTrack(*tr)
	return &resolved, true
}

func tryTypeTubeDownload(videoID string) (string, bool) {
	if !typeTubeEnabled() || typeTubeCircuitOpen() || strings.TrimSpace(videoID) == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), typeTubeDownloadTimeout)
	defer cancel()
	path, err := currentTypeTube().DownloadAudio(ctx, videoID, config.DownloadsDir)
	if err != nil || path == "" {
		if err != nil {
			recordTypeTubeFailure(err)
		}
		slog.Warn("[TypeTube] Audio download failed; falling back to existing downloader",
			"video_id", videoID,
			"quota_exhausted", errors.Is(err, ErrTypeTubeQuotaExhausted),
			"regional_403", errors.Is(err, ErrTypeTubeRegionalBlocked),
			"error", err,
		)
		return "", false
	}
	recordTypeTubeSuccess()
	slog.Info("[TypeTube] Audio downloaded via TypeTube", "video_id", videoID, "path", path)
	return path, true
}
