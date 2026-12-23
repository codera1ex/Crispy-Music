/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"
	"sort"
	"time"

	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

var (
	cookieExpiryMu       sync.Mutex
	cookieExpiryNotifier func(cookieFile, reason string)
	lastCookieExpirySent time.Time
)

func RegisterCookieExpiryNotifier(fn func(cookieFile, reason string)) {
	cookieExpiryMu.Lock()
	cookieExpiryNotifier = fn
	cookieExpiryMu.Unlock()
}

func notifyCookieExpiry(cookieFile, reason string) {
	cookieExpiryMu.Lock()
	fn := cookieExpiryNotifier
	if fn == nil || (!lastCookieExpirySent.IsZero() && time.Since(lastCookieExpirySent) < 30*time.Minute) {
		cookieExpiryMu.Unlock()
		return
	}
	lastCookieExpirySent = time.Now()
	cookieExpiryMu.Unlock()
	go fn(cookieFile, reason)
}

// youTubeData provides an interface for fetching track and playlist information from YouTube.
type youTubeData struct {
	Query    string
	ApiUrl   string
	APIKey   string
	Patterns map[string]*regexp.Regexp
}

var youtubePatterns = map[string]*regexp.Regexp{
	"youtube":   regexp.MustCompile(`(?i)^(?:https?://)?(?:www\.)?youtube\.com/.*`),
	"youtu_be":  regexp.MustCompile(`(?i)^(?:https?://)?(?:www\.)?youtu\.be/.*`),
	"yt_music":  regexp.MustCompile(`(?i)^(?:https?://)?music\.youtube\.com/.*`),
	"yt_shorts": regexp.MustCompile(`(?i)^(?:https?://)?(?:www\.)?youtube\.com/shorts/.*`),
}

// newYouTubeData initializes a youTubeData instance with pre-compiled regex patterns and a cleaned query.
func newYouTubeData(query string) *youTubeData {
	return &youTubeData{
		Query:    strings.TrimSpace(query),
		ApiUrl:   strings.TrimRight(config.ApiUrl, "/"),
		APIKey:   config.ApiKey,
		Patterns: youtubePatterns,
	}
}

func (y *youTubeData) isValid() bool {
	if y.Query == "" {
		slog.Info("The query or patterns are empty.")
		return false
	}

	for _, pattern := range y.Patterns {
		if pattern.MatchString(y.Query) {
			return true
		}
	}
	return false
}

func (y *youTubeData) getInfo() (*utils.PlatformTracks, error) {
	if !y.isValid() {
		return nil, errors.New("the provided URL is invalid or the platform is not supported")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()

	y.Query = normalizeYouTubeURL(y.Query)
	videoID := extractVideoID(y.Query)
	playlistID := extractPlaylistID(y.Query)

	switch {
	case playlistID != "":
		if strings.HasPrefix(playlistID, "RD") && !strings.HasPrefix(playlistID, "RDCLAK") {
			return GetYouTubeMixPlaylist(ctx, playlistID)
		}
		return getYouTubePlaylist(ctx, playlistID)

	case videoID != "":
		if tr, ok := tryTypeTubeResolve(y.Query); ok && tr != nil {
			return &utils.PlatformTracks{Results: []utils.GetUrlTrack{*tr}}, nil
		}
		for _, query := range []string{videoID, y.Query} {
			tracks, err := searchYouTube(query, 10)
			if err != nil {
				continue
			}

			for _, track := range tracks {
				if track.Id == videoID {
					return &utils.PlatformTracks{Results: []utils.GetUrlTrack{track}}, nil
				}
			}
		}

		if title, err := getYouTubeTitleFromOEmbed(videoID); err == nil && title != "" {
			tracks, err := searchYouTube(title, 10)
			if err == nil {
				for _, track := range tracks {
					if track.Id == videoID {
						return &utils.PlatformTracks{Results: []utils.GetUrlTrack{track}}, nil
					}
				}
			}
		}

		slog.Warn("Video ID was extracted but no matching track was found in search results", "video_id", videoID)
		return getYouTubeVideo(ctx, videoID)
	}

	return nil, errors.New("no video or playlist results were found")
}

func filterAndRankSearchCandidates(query string, candidates []utils.GetUrlTrack) []utils.GetUrlTrack {
	type scoredTrack struct {
		track utils.GetUrlTrack
		score int
	}
	scored := make([]scoredTrack, 0, len(candidates))
	for idx, cand := range candidates {
		sc, ok := store.ScoreSearchCandidate(query, cand.Title, cand.Channel)
		if !ok {
			continue
		}
		// YouTube Music returns results ordered by popularity & relevance;
		// boost top-ranked relevant candidates so official popular tracks win.
		if sc > 0 {
			switch idx {
			case 0:
				sc += 300
			case 1:
				sc += 200
			case 2:
				sc += 120
			case 3:
				sc += 60
			case 4:
				sc += 30
			}
			sc += indianMusicPreferenceBoost(cand.Title, cand.Channel)
		}
		scored = append(scored, scoredTrack{track: cand, score: sc})
	}
	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].score > scored[j].score
	})
	out := make([]utils.GetUrlTrack, len(scored))
	for i, s := range scored {
		out[i] = s.track
	}
	return out
}


var preferredIndianLabelsAndArtists = []string{
	// Major Indian labels
	"t-series", "tseries", "sony music india", "sony music south", "zee music",
	"tips official", "tips music", "yrf", "yash raj films", "saregama",
	"speed records", "desi music factory", "white hill music", "jass records",
	"coke studio", "aditya music", "lahari music", "think music", "eros now",
	"times music", "universal music india", "warner music india", "dmf play",
	// Top Indian & Desi artists
	"arijit singh", "atif aslam", "shreya ghoshal", "sonu nigam", "pritam",
	"a.r. rahman", "ar rahman", "diljit dosanjh", "karan aujla", "ap dhillon",
	"sidhu moose wala", "jubin nautiyal", "darshan raval", "vishal mishra",
	"anuv jain", "mohit chauhan", "rahat fateh ali khan", "neha kakkar",
	"badshah", "yo yo honey singh", "honey singh", "shubh", "armaan malik",
	"b praak", "sachet", "parampara", "mithoon", "anirudh", "sid sriram",
	"kishore kumar", "lata mangeshkar", "udit narayan", "alka yagnik",
	"sunidhi chauhan", "shaan", "kumar sanu", "mohammed rafi", "vishal-shekhar",
	"amit trivedi", "shankar ehsaan loy", "sachin-jigar", "tanishk bagchi",
	"raftaar", "kr$na", "krsna", "divine", "mc stan", "seedhe maut", "talha anjum",
}

func indianMusicPreferenceBoost(title, channel string) int {
	combined := strings.ToLower(title + " " + channel)
	for _, kw := range preferredIndianLabelsAndArtists {
		if strings.Contains(combined, kw) {
			return 140
		}
	}
	return 0
}

func validateTypeTubeSearchResult(query string, track utils.GetUrlTrack) (string, bool) {
	if !store.VersionModifiersCompatible(query, track.Title) {
		return "incompatible_version_modifier", false
	}
	if !store.QueryMatchesTitle(query, track.Title, track.Channel) {
		return "title_mismatch", false
	}
	return "", true
}

func (y *youTubeData) search() (*utils.PlatformTracks, error) {
	if y.isValid() {
		return y.getInfo()
	}

	if tracks, ok := tryTypeTubeSearch(y.Query, 10); ok && len(tracks) > 0 {
		if reason, valid := validateTypeTubeSearchResult(y.Query, tracks[0]); valid {
			return &utils.PlatformTracks{Results: tracks}, nil
		} else {
			slog.Warn("[TypeTube] Search result rejected by relevance guard",
				"query", y.Query,
				"track_id", tracks[0].Id,
				"title", tracks[0].Title,
				"artist", tracks[0].Channel,
				"reason", reason,
				"fallback_provider", "youtube_music",
			)
		}
	}

	tracks, err := searchYouTubeMusic(context.Background(), y.Query, 10)
	if err != nil {
		return nil, err
	}

	ranked := filterAndRankSearchCandidates(y.Query, tracks)
	return &utils.PlatformTracks{Results: ranked}, nil
}

func (y *youTubeData) getTrack() (*utils.TrackInfo, error) {
	if y.Query == "" {
		return nil, errors.New("the query is empty")
	}

	if !y.isValid() {
		return nil, errors.New("the provided URL is invalid or the platform is not supported")
	}

	if y.ApiUrl != "" && y.APIKey != "" {
		apiStart := time.Now()
		trackInfo, err := newApiData(y.Query).getTrackCached()
		if err == nil {
			return trackInfo, nil
		}
		if errors.Is(err, ErrAPIRateLimited) {
			slog.Debug("[YouTube] API getTrack skipped", "elapsed_ms", time.Since(apiStart).Milliseconds(), "error", err)
		} else {
			slog.Warn("[YouTube] API getTrack failed; falling back to native info", "elapsed_ms", time.Since(apiStart).Milliseconds(), "error", err)
		}
	}

	getInfo, err := y.getInfo()
	if err != nil {
		return nil, err
	}
	if len(getInfo.Results) == 0 {
		return nil, errors.New("no video results were found")
	}

	track := getInfo.Results[0]
	trackInfo := &utils.TrackInfo{
		Id:       track.Id,
		URL:      track.Url,
		Platform: utils.YouTube,
	}

	return trackInfo, nil
}

// downloadTrack handles the download of a track from YouTube.
func (y *youTubeData) downloadTrack(info *utils.TrackInfo, video bool) (string, error) {
	return y.downloadTrackCtx(context.Background(), info, video)
}

func (y *youTubeData) downloadTrackCtx(ctx context.Context, info *utils.TrackInfo, video bool) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !video && info.CdnURL != "" {
		return info.CdnURL, nil
	}
	if !video {
		ttStart := time.Now()
		if filePath, ok := tryTypeTubeDownloadCtx(ctx, info.Id); ok {
			slog.Info("[Download] Tier succeeded", "tier", "typetube", "video_id", info.Id, "elapsed_ms", time.Since(ttStart).Milliseconds())
			return filePath, nil
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		slog.Debug("[Download] Tier skipped/failed", "tier", "typetube", "video_id", info.Id, "elapsed_ms", time.Since(ttStart).Milliseconds())
	}
	if !video && y.ApiUrl != "" && y.APIKey != "" {
		apiStart := time.Now()
		filePath, err := y.downloadWithApiCtx(ctx, info.Id, video)
		if err == nil && filePath != "" {
			slog.Info("[Download] Tier succeeded", "tier", "api", "video_id", info.Id, "elapsed_ms", time.Since(apiStart).Milliseconds())
			return filePath, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		slog.Warn("[Download] API download failed", "tier", "api", "video_id", info.Id, "elapsed_ms", time.Since(apiStart).Milliseconds(), "error", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ytStart := time.Now()
	filePath, err := y.downloadWithYtDlpCtx(ctx, info.Id, video)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		slog.Warn("[Download] yt-dlp download failed", "tier", "ytdlp", "video_id", info.Id, "elapsed_ms", time.Since(ytStart).Milliseconds(), "error", err)
		return "", err
	}
	slog.Info("[Download] Tier succeeded", "tier", "ytdlp", "video_id", info.Id, "elapsed_ms", time.Since(ytStart).Milliseconds())
	return filePath, nil
}

var ytdlpSem = make(chan struct{}, 6)

// buildYtdlpParams constructs the command-line parameters for yt-dlp to download media.
func (y *youTubeData) buildYtdlpParams(videoID string, video bool) ([]string, string) {
	outputTemplate := filepath.Join(config.DownloadsDir, "%(id)s.%(ext)s")
	var cookieFile string

	params := []string{
		"yt-dlp",
		"-4",
		"--no-warnings",
		"--quiet",
		"--no-playlist",
		"--cache-dir", filepath.Join(os.TempDir(), "ytdlp-cache"),
		"--geo-bypass",
		"--retries", "1",
		"--fragment-retries", "2",
		"--continue",
		"--no-part",
		"--concurrent-fragments", "4",
		"--buffer-size", "16K",
		"--socket-timeout", "8",
		"--retry-sleep", "1",
		"--no-write-thumbnail",
		"--no-write-info-json",
		"--no-embed-metadata",
		"--no-embed-chapters",
		"--no-embed-subs",
		"--extractor-args", "youtube:player_js_version=actual",
		"-o", outputTemplate,
	}

	if video {
		formatSelector := "bestvideo[height<=720]+bestaudio/best[height<=720]"
		params = append(params, "-f", formatSelector, "--merge-output-format", "mp4")
	} else {
		params = append(params, "-f", "bestaudio[ext=webm]/bestaudio[ext=m4a]/bestaudio")
	}

	cookieFile = y.getCookieFile()
	if cookieFile != "" {
		params = append(params, "--cookies", cookieFile)
	} else if config.Proxy != "" {
		params = append(params, "--proxy", config.Proxy)
	}

	videoURL := "https://www.youtube.com/watch?v=" + videoID
	params = append(params, videoURL, "--print", "after_move:filepath")

	return params, cookieFile
}

// downloadWithYtDlp downloads media from YouTube using the yt-dlp command-line tool.
func (y *youTubeData) downloadWithYtDlp(videoID string, video bool) (string, error) {
	return y.downloadWithYtDlpCtx(context.Background(), videoID, video)
}

func (y *youTubeData) downloadWithYtDlpCtx(parent context.Context, videoID string, video bool) (string, error) {
	if parent == nil {
		parent = context.Background()
	}
	if err := parent.Err(); err != nil {
		return "", err
	}
	if videoID == "" {
		return "", errors.New("videoID is empty")
	}
	select {
	case ytdlpSem <- struct{}{}:
		defer func() { <-ytdlpSem }()
	case <-parent.Done():
		return "", parent.Err()
	}
	ytdlpParams, cookieFile := y.buildYtdlpParams(videoID, video)
	timeout := 45 * time.Second
	if video {
		timeout = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, ytdlpParams[0], ytdlpParams[1:]...)
	output, err := cmd.Output()
	if err != nil {
		if parent.Err() != nil {
			return "", parent.Err()
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			stderr := string(exitErr.Stderr)
			if strings.Contains(stderr, "Sign in to confirm you're not a bot") || strings.Contains(stderr, "cookies are no longer valid") {
				if cookieFile != "" {
					_ = os.Remove(cookieFile)
					config.RemoveCookiePath(cookieFile)
				}
				config.RefreshCookiesFromURL("yt-dlp bot verification")
				notifyCookieExpiry(cookieFile, "YouTube rejected session cookies (bot verification triggered)")
			}
			return "", fmt.Errorf("yt-dlp failed with exit code %d: %s", exitErr.ExitCode(), stderr)
		}

		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("yt-dlp timed out for video ID: %s", videoID)
		}

		return "", fmt.Errorf("an unexpected error occurred while downloading %s: %w", videoID, err)
	}

	downloadedPathStr := strings.TrimSpace(string(output))
	if downloadedPathStr == "" {
		return "", fmt.Errorf("no output path was returned for %s", videoID)
	}

	if _, err := os.Stat(downloadedPathStr); os.IsNotExist(err) {
		return "", fmt.Errorf("the file was not found at the reported path: %s", downloadedPathStr)
	}

	return downloadedPathStr, nil
}

// getCookieFile retrieves the path to a cookie file from the configured list.
func (y *youTubeData) getCookieFile() string {
	cookiesPath := config.GetCookiesPaths()
	if len(cookiesPath) == 0 {
		return ""
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(cookiesPath))))
	if err != nil {
		slog.Info("Could not generate a random number", "error", err)
		return cookiesPath[0]
	}

	return cookiesPath[n.Int64()]
}

// downloadWithApi downloads a track using the external API.
func (y *youTubeData) downloadWithApi(videoID string, video bool) (string, error) {
	return y.downloadWithApiCtx(context.Background(), videoID, video)
}

func (y *youTubeData) downloadWithApiCtx(ctx context.Context, videoID string, _ bool) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	videoUrl := fmt.Sprintf("https://www.youtube.com/watch?v=%s", videoID)
	api := newApiData(videoUrl)
	track, err := api.getTrackCached()
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return processDownload(track)
}

// getRecommendations retrieves native YouTube mix recommendations without external API.
func (y *youTubeData) getRecommendations(ctx context.Context, rawURL string) (*utils.PlatformTracks, error) {
	urlToUse := rawURL
	if urlToUse == "" {
		urlToUse = y.Query
	}

	videoID := extractVideoID(urlToUse)
	if videoID == "" && urlToUse != "" && !strings.HasPrefix(urlToUse, "http") {
		if len(urlToUse) == 11 {
			videoID = urlToUse
		}
	}

	if videoID == "" {
		return nil, errors.New("no valid YouTube video ID found for recommendations")
	}

	if res, err := GetYouTubeMixPlaylist(ctx, "RDAMVM"+videoID); err == nil && res != nil && len(res.Results) >= 3 {
		return res, nil
	}
	return GetYouTubeMixPlaylist(ctx, "RD"+videoID)
}
