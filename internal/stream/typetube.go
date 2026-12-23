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
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/utils"
)

const (
	typeTubeMetaTimeout      = 2500 * time.Millisecond
	typeTubeDownloadTimeout  = 10 * time.Second
	typeTubeMaxBodyBytes     = 4 << 20
	typeTubeErrorSnippetMax  = 4096
	typeTube403Threshold     = 2
	typeTube403Cooldown      = 5 * time.Minute
	typeTubeTimeoutThreshold = 3
	typeTubeTimeoutCooldown  = 3 * time.Minute
)

var bareYouTubeIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

var (
	ErrTypeTubeDisabled         = errors.New("typetube: disabled (TYPETUBE_API_KEY not set)")
	ErrTypeTubeRegionalBlocked  = errors.New("typetube: track restricted to cluster region (HTTP 403)")
	ErrTypeTubeUnavailable      = errors.New("typetube: service unavailable")
	errTypeTubeUpstreamRejected = errors.New("typetube: upstream rejected (HTTP 503)")
)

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
	if len(trimmed) >= 3 && strings.EqualFold(trimmed[:3], "yt:") {
		trimmed = strings.TrimSpace(trimmed[3:])
	}
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		return trimmed
	}
	if vid := extractVideoID(trimmed); vid != "" {
		return "https://www.youtube.com/watch?v=" + vid
	}
	if bareYouTubeIDRe.MatchString(trimmed) {
		return "https://www.youtube.com/watch?v=" + trimmed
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
	typeTubeMu        sync.RWMutex
	typeTubeClient    typeTubeProvider = newHTTPTypeTubeClient()
	typeTubeNow                        = time.Now
	typeTube403Mu     sync.Mutex
	typeTube403Streak int
	typeTube403Until  time.Time
	typeTube403Logged bool

	typeTubeTimeoutMu         sync.Mutex
	typeTubeTimeoutStreak     int
	typeTubeTimeoutUntil      time.Time
	typeTubeTimeoutLogged     bool
	typeTubeTimeoutGeneration uint64
)

func isTypeTubeDownloadInCooldown() (bool, time.Duration) {
	typeTube403Mu.Lock()
	defer typeTube403Mu.Unlock()
	if typeTube403Until.IsZero() {
		return false, 0
	}
	rem := typeTube403Until.Sub(typeTubeNow())
	if rem <= 0 {
		typeTube403Until = time.Time{}
		typeTube403Streak = 0
		typeTube403Logged = false
		return false, 0
	}
	return true, rem
}

func recordTypeTubeStreamResult(err error) {
	typeTube403Mu.Lock()
	defer typeTube403Mu.Unlock()
	if err == nil {
		typeTube403Streak = 0
		typeTube403Until = time.Time{}
		typeTube403Logged = false
		return
	}
	if !errors.Is(err, ErrTypeTubeRegionalBlocked) {
		return
	}
	typeTube403Streak++
	if typeTube403Streak >= typeTube403Threshold {
		typeTube403Until = typeTubeNow().Add(typeTube403Cooldown)
		if !typeTube403Logged {
			typeTube403Logged = true
			slog.Warn("[TypeTube] Entering audio download cooldown after consecutive HTTP 403s",
				"streak", typeTube403Streak,
				"cooldown", typeTube403Cooldown,
			)
		}
	}
}

func resetTypeTubeCooldownForTest() {
	typeTube403Mu.Lock()
	typeTube403Streak = 0
	typeTube403Until = time.Time{}
	typeTube403Logged = false
	typeTube403Mu.Unlock()
}

func admitTypeTubeTimeout() (uint64, bool) {
	typeTubeTimeoutMu.Lock()
	defer typeTubeTimeoutMu.Unlock()
	now := typeTubeNow()
	if !typeTubeTimeoutUntil.IsZero() {
		if now.Before(typeTubeTimeoutUntil) {
			return typeTubeTimeoutGeneration, false
		}
		typeTubeTimeoutUntil = time.Time{}
		typeTubeTimeoutStreak = 0
		typeTubeTimeoutLogged = false
		typeTubeTimeoutGeneration++
	}
	return typeTubeTimeoutGeneration, true
}

func isGenuineTypeTubeTimeout(parentCtx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if parentCtx != nil && parentCtx.Err() != nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func recordTypeTubeTimeoutResult(parentCtx context.Context, gen uint64, recorded *bool, err error) {
	if recorded != nil && *recorded {
		return
	}
	typeTubeTimeoutMu.Lock()
	defer typeTubeTimeoutMu.Unlock()

	if gen != typeTubeTimeoutGeneration {
		if recorded != nil {
			*recorded = true
		}
		return
	}

	if err == nil {
		typeTubeTimeoutStreak = 0
		typeTubeTimeoutUntil = time.Time{}
		typeTubeTimeoutLogged = false
		if recorded != nil {
			*recorded = true
		}
		return
	}

	if !isGenuineTypeTubeTimeout(parentCtx, err) {
		return
	}

	if recorded != nil {
		*recorded = true
	}
	typeTubeTimeoutStreak++
	if typeTubeTimeoutStreak >= typeTubeTimeoutThreshold {
		typeTubeTimeoutUntil = typeTubeNow().Add(typeTubeTimeoutCooldown)
		typeTubeTimeoutStreak = 0
		typeTubeTimeoutLogged = true
		typeTubeTimeoutGeneration++
		slog.Warn("[TypeTube] Entering timeout cooldown after consecutive timeouts",
			"threshold", typeTubeTimeoutThreshold,
			"cooldown", typeTubeTimeoutCooldown,
		)
	}
}

func resetTypeTubeTimeoutCooldownForTest() {
	typeTubeTimeoutMu.Lock()
	typeTubeTimeoutStreak = 0
	typeTubeTimeoutUntil = time.Time{}
	typeTubeTimeoutLogged = false
	typeTubeTimeoutGeneration++
	typeTubeTimeoutMu.Unlock()
}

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
		metaClient: &http.Client{Timeout: typeTubeMetaTimeout, Transport: newTypeTubeTransport()},
		dlClient:   &http.Client{Timeout: typeTubeDownloadTimeout, Transport: newTypeTubeTransport()},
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
		return fmt.Errorf("%w: %w", ErrTypeTubeUnavailable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return ErrTypeTubeRegionalBlocked
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		return fmt.Errorf("%w: %w", ErrTypeTubeUnavailable, errTypeTubeUpstreamRejected)
	}
	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, typeTubeErrorSnippetMax))
		var errPayload struct {
			Error *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if len(snippet) > 0 && json.Unmarshal(snippet, &errPayload) == nil {
			code, msg := errPayload.Code, errPayload.Message
			if errPayload.Error != nil {
				if errPayload.Error.Code != "" {
					code = errPayload.Error.Code
				}
				if errPayload.Error.Message != "" {
					msg = errPayload.Error.Message
				}
			}
			if code != "" || msg != "" {
				return fmt.Errorf("%w: status %d (%s: %s)", ErrTypeTubeUnavailable, resp.StatusCode, code, msg)
			}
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
	if !typeTubeEnabled() || typeTubeMetaCooldown.active() {
		return nil, false
	}
	gen, ok := admitTypeTubeTimeout()
	if !ok {
		return nil, false
	}
	parentCtx := context.Background()
	ctx, cancel := context.WithTimeout(parentCtx, typeTubeMetaTimeout)
	defer cancel()
	var recorded bool
	tracks, err := currentTypeTube().Search(ctx, query, limit)
	recordTypeTubeTimeoutResult(parentCtx, gen, &recorded, err)
	typeTubeMetaCooldown.record(shouldTripTypeTubeMetaCooldown(parentCtx, err))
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
	if !typeTubeEnabled() || typeTubeMetaCooldown.active() {
		return nil, false
	}
	gen, ok := admitTypeTubeTimeout()
	if !ok {
		return nil, false
	}
	parentCtx := context.Background()
	ctx, cancel := context.WithTimeout(parentCtx, typeTubeMetaTimeout)
	defer cancel()
	var recorded bool
	tr, err := currentTypeTube().ResolveTrack(ctx, videoIDOrURL)
	recordTypeTubeTimeoutResult(parentCtx, gen, &recorded, err)
	typeTubeMetaCooldown.record(shouldTripTypeTubeMetaCooldown(parentCtx, err))
	if err != nil {
		slog.Warn("[TypeTube] Track resolve failed; falling back to native resolver", "target", videoIDOrURL, "regional_403", errors.Is(err, ErrTypeTubeRegionalBlocked), "error", err)
		return nil, false
	}
	resolved := toGetUrlTrack(*tr)
	return &resolved, true
}

func tryTypeTubeDownload(videoID string) (string, bool) {
	return tryTypeTubeDownloadCtx(context.Background(), videoID)
}

func tryTypeTubeDownloadCtx(parent context.Context, videoID string) (string, bool) {
	if parent == nil {
		parent = context.Background()
	}
	if parent.Err() != nil {
		return "", false
	}
	if !typeTubeEnabled() || typeTubeMetaCooldown.active() || strings.TrimSpace(videoID) == "" {
		return "", false
	}
	if inCooldown, _ := isTypeTubeDownloadInCooldown(); inCooldown {
		return "", false
	}
	gen, ok := admitTypeTubeTimeout()
	if !ok {
		return "", false
	}
	ctx, cancel := context.WithTimeout(parent, typeTubeDownloadTimeout)
	defer cancel()
	var recorded bool
	path, err := currentTypeTube().DownloadAudio(ctx, videoID, config.DownloadsDir)
	if errors.Is(err, context.Canceled) || parent.Err() != nil {
		return "", false
	}
	recordTypeTubeTimeoutResult(parent, gen, &recorded, err)
	typeTubeMetaCooldown.record(shouldTripTypeTubeMetaCooldown(parent, err))
	recordTypeTubeStreamResult(err)
	if err != nil || path == "" {
		slog.Warn("[TypeTube] Audio download failed; falling back to existing downloader", "video_id", videoID, "regional_403", errors.Is(err, ErrTypeTubeRegionalBlocked), "error", err)
		return "", false
	}
	slog.Info("[TypeTube] Audio downloaded via TypeTube", "video_id", videoID, "path", path)
	return path, true
}

func newTypeTubeTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = 200
	tr.MaxIdleConnsPerHost = 64
	tr.MaxConnsPerHost = 100
	tr.IdleConnTimeout = 90 * time.Second
	tr.ForceAttemptHTTP2 = true
	return tr
}

func shouldTripTypeTubeMetaCooldown(parent context.Context, err error) bool {
	if err == nil {
		return false
	}
	if parent != nil && parent.Err() != nil {
		return false
	}
	if errors.Is(err, ErrTypeTubeRegionalBlocked) || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, errTypeTubeUpstreamRejected) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "deadline exceeded") ||
		strings.Contains(msg, "client.timeout") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "unexpected eof")
}
