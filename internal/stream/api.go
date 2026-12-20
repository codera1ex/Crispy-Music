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
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/utils"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	api429DefaultCooldown = 2 * time.Minute
	api429MaxCooldown     = 15 * time.Minute
)

var (
	ErrAPIRateLimited         = errors.New("api: rate limited (HTTP 429)")
	ErrAPIRequestTimeout      = errors.New("onegrab: request timed out")
	ErrAPIUpstreamUnavailable = errors.New("onegrab: upstream server error")
	api429Now                 = time.Now
	api429Mu                  sync.Mutex
	api429Until               time.Time
	api429Logged              bool
)

const maxOneGrabJSONBytes = 2 << 20

func decodeOneGrabJSON(resp *http.Response, out any) error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOneGrabJSONBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxOneGrabJSONBytes {
		return fmt.Errorf("OneGrab JSON response exceeds %d bytes", maxOneGrabJSONBytes)
	}
	return json.Unmarshal(body, out)
}

func isAPIRateLimited() (bool, time.Duration) {
	api429Mu.Lock()
	defer api429Mu.Unlock()
	if api429Until.IsZero() {
		return false, 0
	}
	rem := api429Until.Sub(api429Now())
	if rem <= 0 {
		api429Until = time.Time{}
		api429Logged = false
		return false, 0
	}
	return true, rem
}

func recordAPIRateLimit(retryAfterHeader string) time.Duration {
	d := api429DefaultCooldown
	if sec, err := strconv.Atoi(strings.TrimSpace(retryAfterHeader)); err == nil && sec > 0 {
		d = time.Duration(sec) * time.Second
		if d > api429MaxCooldown {
			d = api429MaxCooldown
		}
	}
	api429Mu.Lock()
	api429Until = api429Now().Add(d)
	shouldLog := !api429Logged
	api429Logged = true
	api429Mu.Unlock()
	if shouldLog {
		slog.Warn("[API] Rate limited (HTTP 429); entering cooldown", "cooldown", d)
	}
	return d
}

func resetAPIRateLimitForTest() {
	api429Mu.Lock()
	api429Until = time.Time{}
	api429Logged = false
	api429Mu.Unlock()
}

// apiData provides a unified interface for fetching track and playlist information from various music platforms via an API gateway.
type apiData struct {
	Query    string
	ApiUrl   string
	APIKey   string
	Patterns map[string]*regexp.Regexp
}

var apiPatterns = map[string]*regexp.Regexp{
	utils.Apple:      regexp.MustCompile(`(?i)^https?:\/\/music\.apple\.com\/[a-zA-Z-]+\/(?:song\/(?:[^\/]+\/)?\d+|album\/[^\/]+\/\d+(?:\?i=\d+)?|playlist\/[^\/]+\/pl\.[\w.-]+|artist\/[^\/]+\/\d+)(?:\?.*)?$`),
	utils.Spotify:    regexp.MustCompile(`(?i)^(https?://)?([a-z0-9-]+\.)*spotify\.com/(track|playlist|album|artist)/[a-zA-Z0-9]+(\?.*)?$`),
	utils.JioSaavn:   regexp.MustCompile(`(?i)https?:\/\/(?:www\.)?(?:jiosaavn|saavn)\.com\/(?:s\/)?(song|album|playlist|featured)(?:\/[^\/]+)*\/([A-Za-z0-9_,-]+)(?:\/)?(?:\?.*)?$`),
	utils.Deezer:     regexp.MustCompile(`(?i)https?:\/\/(?:www\.)?deezer\.com\/(?:[a-z]{2}\/)?(track|album|playlist)\/(\d+)`),
	utils.SoundCloud: regexp.MustCompile(`(?i)^(https?://)?(www\.)?soundcloud\.com/[a-zA-Z0-9_-]+/(sets/)?[a-zA-Z0-9._-]+(\?.*)?$`),
	utils.Gaana:      regexp.MustCompile(`(?i)https?:\/\/(?:www\.)?gaana\.com\/(song|album|playlist|artist)\/([A-Za-z0-9\-]+)`),
	utils.Tidal:      regexp.MustCompile(`(?i)https?:\/\/(?:www\.|listen\.)?tidal\.com\/(?:browse\/)?(track|album|playlist)\/([a-zA-Z0-9-]+)(?:[\/?].*)?`),
	utils.MXPlayer:   regexp.MustCompile(`(?i)https?:\/\/(?:www\.)?mxplayer\.in\/(?:show|movie)\/.*`),
	utils.Twitch:     regexp.MustCompile(`(?i)https?:\/\/(?:www\.|m\.)?twitch\.tv\/(?:videos|[\w._-]+\/video)\/\d+`),
	utils.TwitchClip: regexp.MustCompile(
		`(?i)https?:\/\/(?:www\.|m\.)?(?:` +
			`twitch\.tv\/clip\/[\w-]+|` +
			`clips\.twitch\.tv\/[\w-]+|` +
			`twitch\.tv\/[\w-]+\/clip\/[\w-]+` +
			`)`,
	),
	utils.Kick:     regexp.MustCompile(`(?i)https?:\/\/(?:www\.)?kick\.com\/[\w._-]+\/videos\/[a-fA-F0-9-]+`),
	utils.KickClip: regexp.MustCompile(`(?i)https?:\/\/(?:www\.)?kick\.com\/[\w._-]+\/clips\/[\w-]+`),
}

// newApiData creates and initializes a new apiData instance with the provided query.
func newApiData(query string) *apiData {
	return &apiData{
		Query:    strings.TrimSpace(query),
		ApiUrl:   strings.TrimRight(config.ApiUrl, "/"),
		APIKey:   config.ApiKey,
		Patterns: apiPatterns,
	}
}

func (a *apiData) isValid() bool {
	if a.Query == "" || a.ApiUrl == "" || a.APIKey == "" {
		return false
	}

	for _, pattern := range a.Patterns {
		if pattern.MatchString(a.Query) {
			return true
		}
	}
	return false
}

func (a *apiData) doRequest(endpoint, fullURL string) (*http.Response, error) {
	if oneGrabCooldown.active() {
		return nil, fmt.Errorf("%w: provider cooldown", ErrAPIRequestTimeout)
	}
	if limited, rem := isAPIRateLimited(); limited {
		slog.Debug("[OneGrab] Skipped due to active cooldown", "endpoint", endpoint, "remaining", rem.Round(time.Second))
		return nil, fmt.Errorf("%w: cooldown active (%s remaining)", ErrAPIRateLimited, rem.Round(time.Second))
	}

	start := time.Now()
	resp, err := sendRequest(http.MethodGet, fullURL, nil, map[string]string{"X-API-Key": a.APIKey})
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		if errors.Is(err, ErrAPIRequestTimeout) {
			oneGrabCooldown.record(true)
		}
		slog.Warn("[OneGrab]", "endpoint", endpoint, "status", 0, "elapsed_ms", elapsed, "error", err)
		return nil, err
	}
	oneGrabCooldown.record(false)

	if resp.StatusCode == http.StatusTooManyRequests {
		retryAfter := resp.Header.Get("Retry-After")
		_ = resp.Body.Close()
		cooldown := recordAPIRateLimit(retryAfter)
		slog.Warn("[OneGrab]", "endpoint", endpoint, "status", resp.StatusCode, "elapsed_ms", elapsed, "cooldown", cooldown)
		return nil, fmt.Errorf("%w: retry after %s", ErrAPIRateLimited, cooldown)
	}

	if resp.StatusCode != http.StatusOK {
		slog.Warn("[OneGrab]", "endpoint", endpoint, "status", resp.StatusCode, "elapsed_ms", elapsed)
	} else {
		slog.Info("[OneGrab]", "endpoint", endpoint, "status", resp.StatusCode, "elapsed_ms", elapsed)
	}
	return resp, nil
}

// getInfo retrieves metadata for a track or playlist from the API.
func (a *apiData) getInfo() (*utils.PlatformTracks, error) {
	if !a.isValid() {
		return nil, errors.New("the provided URL is invalid or the platform is not supported")
	}

	fullURL := fmt.Sprintf("%s/api/get_url?%s", a.ApiUrl, url.Values{"url": {a.Query}}.Encode())
	resp, err := a.doRequest("get_url", fullURL)
	if err != nil {
		if errors.Is(err, ErrAPIRateLimited) {
			return nil, err
		}
		return nil, fmt.Errorf("the GetInfo request failed: %w", err)
	}

	defer func(Body io.ReadCloser) {
		_ = Body.Close()
	}(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code while fetching info: %s", resp.Status)
	}

	var data utils.PlatformTracks
	if err := decodeOneGrabJSON(resp, &data); err != nil {
		return nil, fmt.Errorf("failed to decode the GetInfo response: %w", err)
	}
	return &data, nil
}

// search queries the API for a track.
func (a *apiData) search() (*utils.PlatformTracks, error) {
	if a.isValid() {
		return a.getInfo()
	}

	fullURL := fmt.Sprintf("%s/api/search?%s", a.ApiUrl, url.Values{
		"query": {a.Query},
		"limit": {"10"},
	}.Encode())

	resp, err := a.doRequest("search", fullURL)
	if err != nil {
		if errors.Is(err, ErrAPIRateLimited) {
			return nil, err
		}
		return nil, fmt.Errorf("the search request failed: %w", err)
	}
	defer func(Body io.ReadCloser) {
		_ = Body.Close()
	}(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code during search: %s", resp.Status)
	}

	var data utils.PlatformTracks
	if err = decodeOneGrabJSON(resp, &data); err != nil {
		slog.Warn("Failed to decode search response", "error", err)
		return nil, fmt.Errorf("failed to decode the search response: %w", err)
	}

	return &data, nil
}

// getTrack retrieves detailed information for a single track from the API.
func (a *apiData) getTrack() (*utils.TrackInfo, error) {
	fullURL := fmt.Sprintf("%s/api/track?%s", a.ApiUrl, url.Values{"url": {a.Query}}.Encode())
	resp, err := a.doRequest("track", fullURL)
	if err != nil {
		if errors.Is(err, ErrAPIRateLimited) {
			return nil, err
		}
		return nil, fmt.Errorf("the GetTrack request failed: %w", err)
	}

	defer func(Body io.ReadCloser) {
		_ = Body.Close()
	}(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code while fetching the track: %s", resp.Status)
	}

	var data utils.TrackInfo
	if err = decodeOneGrabJSON(resp, &data); err != nil {
		slog.Warn("Failed to decode the GetTrack response", "error", err)
		return nil, fmt.Errorf("failed to decode the GetTrack response: %w", err)
	}

	return &data, nil
}

// getTrackCached deduplicates /api/track lookups via lookupCache (TTL + singleflight; errors are never cached).
func (a *apiData) getTrackCached() (*utils.TrackInfo, error) {
	trimmed := strings.TrimSpace(a.Query)
	keyTarget := trimmed
	if vid := extractVideoID(strings.TrimPrefix(trimmed, "yt:")); vid != "" {
		keyTarget = "https://www.youtube.com/watch?v=" + vid
	}
	val, err := lookupCache.doWithNegativeTTL("apitrack:"+keyTarget, 45*time.Second, func() (any, error) {
		return a.getTrack()
	})
	if err != nil || val == nil {
		return nil, err
	}
	return val.(*utils.TrackInfo), nil
}

// downloadTrack downloads a track using the API. If the track is a YouTube video and video format is requested,
func (a *apiData) downloadTrack(info *utils.TrackInfo, video bool) (string, error) {
	// if the track is from YouTube and video:true
	yt := newYouTubeData(a.Query)
	if info.Platform == utils.YouTube && video {
		return yt.downloadTrack(info, video)
	}

	filePath, err := processDownload(info)
	if err != nil {
		if info.Platform == utils.YouTube {
			return yt.downloadTrack(info, video)
		}
		return "", fmt.Errorf("the download process failed: %w", err)
	}

	if a.ApiUrl != "" && strings.Contains(filePath, a.ApiUrl) {
		return filePath, nil
	}

	if strings.EqualFold(info.Platform, utils.Spotify) || strings.EqualFold(info.Platform, utils.Apple) || strings.EqualFold(info.Platform, utils.Deezer) || strings.EqualFold(info.Platform, utils.Tidal) {
		return dlSpotifyAudio(info.Id, filePath)
	}

	return filePath, nil
}

// getRecommendations retrieves recommended tracks for a given track URL from the API gateway.
func (a *apiData) getRecommendations(_ context.Context, rawURL string) (*utils.PlatformTracks, error) {
	if a.ApiUrl == "" || a.APIKey == "" {
		return nil, errors.New("API URL or API key is not configured")
	}

	urlToUse := rawURL
	if urlToUse == "" {
		urlToUse = a.Query
	}
	if urlToUse == "" {
		return nil, errors.New("no URL provided for recommendations")
	}

	fullURL := fmt.Sprintf("%s/api/recommendations?%s", a.ApiUrl, url.Values{"url": {urlToUse}}.Encode())
	resp, err := a.doRequest("recommendations", fullURL)
	if err != nil {
		if errors.Is(err, ErrAPIRateLimited) {
			return nil, err
		}
		return nil, fmt.Errorf("the GetRecommendations request failed: %w", err)
	}

	defer func(Body io.ReadCloser) {
		_ = Body.Close()
	}(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code while fetching recommendations: %s", resp.Status)
	}

	var data utils.PlatformTracks
	if err := decodeOneGrabJSON(resp, &data); err != nil {
		return nil, fmt.Errorf("failed to decode the GetRecommendations response: %w", err)
	}
	return &data, nil
}
