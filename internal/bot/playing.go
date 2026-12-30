/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"context"
	"crypto/sha256"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"

	td "github.com/AshokShau/gotdbot"
)

var trackRequesterCache = room.NewCache[int64](6 * time.Hour)

var thumbHTTPClient = &http.Client{
	Timeout: 5 * time.Second,
}

func trackRequesterKey(chatID int64, trackID string) string {
	return fmt.Sprintf("%d:%s", chatID, trackID)
}

func recordTrackRequester(chatID int64, trackID string, userID int64) {
	if trackID == "" || userID <= 0 {
		return
	}
	trackRequesterCache.Set(trackRequesterKey(chatID, trackID), userID)
}

func getTrackRequester(chatID int64, trackID string) int64 {
	if trackID == "" {
		return 0
	}
	if uid, ok := trackRequesterCache.Get(trackRequesterKey(chatID, trackID)); ok {
		return uid
	}
	return 0
}

func formatRequesterHTML(chatID int64, trackID, fallbackName string) string {
	name := strings.TrimSpace(fallbackName)
	if name == "" {
		name = "Listener"
	}
	escaped := html.EscapeString(name)
	if uid := getTrackRequester(chatID, trackID); uid > 0 && name != utils.AutoPlay {
		return fmt.Sprintf("<a href=\"tg://user?id=%d\">%s</a>", uid, escaped)
	}
	return escaped
}

var (
	noiseBracketRe = regexp.MustCompile(`(?i)\s*[\(\[](?:official\s*(?:music\s*|lyric(?:al)?\s*)?(?:video|audio)|lyric(?:al)?\s*video|music\s*video|full\s*(?:song|video|audio)|4k|hd|8d\s*audio|slowed\s*(?:\+|&amp;|&)?\s*reverb|audio|video)[\)\]]`)
	noisePipeRe    = regexp.MustCompile(`\s*\|.*$`)
	multiSpaceRe   = regexp.MustCompile(`\s{2,}`)
)

func cleanDisplayTitle(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "Untitled Track"
	}
	cleaned := noiseBracketRe.ReplaceAllString(trimmed, "")
	cleaned = noisePipeRe.ReplaceAllString(cleaned, "")
	cleaned = multiSpaceRe.ReplaceAllString(cleaned, " ")
	cleaned = strings.TrimSpace(strings.Trim(cleaned, "-|"))
	if cleaned == "" {
		return trimmed
	}
	return cleaned
}

func formatRequesterPlain(fallbackName string) string {
	name := strings.TrimSpace(fallbackName)
	if name == "" {
		name = "Listener"
	}
	if name == utils.AutoPlay {
		return "🔁 Autoplay"
	}
	return html.EscapeString(name)
}

func formatUserMention(userID int64, displayName string) string {
	name := strings.TrimSpace(displayName)
	if name == "" {
		name = "Listener"
	}
	escaped := html.EscapeString(name)
	if userID > 0 {
		return fmt.Sprintf("<a href=\"tg://user?id=%d\">%s</a>", userID, escaped)
	}
	return escaped
}

func closeOnlyKeyboard() *td.ReplyMarkupInlineKeyboard {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text:  "ᴄʟᴏsᴇ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
					Style: td.ButtonStyleDanger{},
				},
			},
		},
	}
}

func actionFeedbackKeyboard(botUsername string) *td.ReplyMarkupInlineKeyboard {
	closeBtn := td.InlineKeyboardButton{
		Text:  "ᴄʟᴏsᴇ",
		Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
		Style: td.ButtonStyleDanger{},
	}
	if botUsername == "" {
		return &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{{closeBtn}},
		}
	}
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text:  "ᴀʟʟ ᴄᴏᴍᴍᴀɴᴅs",
					Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s?start=help", botUsername)},
					Style: td.ButtonStylePrimary{},
				},
				closeBtn,
			},
		},
	}
}

func sendActionFeedback(c *td.Client, chatID, userID int64, userName, actionText string) error {
	if c == nil || chatID == 0 {
		return fmt.Errorf("feedback destination unavailable")
	}
	_, botUsername := botIdentity(c)
	text := fmt.Sprintf("%s ʙʏ %s", actionText, formatUserMention(userID, userName))
	_, err := SendHTML(c, chatID, text, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           actionFeedbackKeyboard(botUsername),
	})
	return err
}

func playbackControlsRow(paused bool) []td.InlineKeyboardButton {
	toggleBtn := td.InlineKeyboardButton{
		Text:  "II",
		Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_pause")},
		Style: td.ButtonStyleDefault{},
	}
	if paused {
		toggleBtn = td.InlineKeyboardButton{
			Text:  "▷",
			Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_resume")},
			Style: td.ButtonStylePrimary{},
		}
	}

	return []td.InlineKeyboardButton{
		toggleBtn,
		{
			Text:  "↻",
			Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_restart")},
			Style: td.ButtonStyleDefault{},
		},
		{
			Text:  "▸▸I",
			Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_skip")},
			Style: td.ButtonStyleDefault{},
		},
		{
			Text:  "□",
			Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_stop")},
			Style: td.ButtonStyleDanger{},
		},
	}
}

func formatBotBrandLink(botName, botUsername string) string {
	escapedName := html.EscapeString(resolveHelpBotName(botName))
	uname := strings.TrimPrefix(strings.TrimSpace(botUsername), "@")
	if uname == "" {
		return escapedName
	}
	return fmt.Sprintf("<a href=\"https://t.me/%s?start=start\">%s</a>", html.EscapeString(uname), escapedName)
}

func formatNowPlayingProgressBar(elapsed, duration float64) string {
	const segments = 10
	if duration <= 0 {
		return "▄▬▬▬▬▬▬▬▬▬▬ 0%"
	}
	if elapsed < 0 {
		elapsed = 0
	}
	if elapsed > duration {
		elapsed = duration
	}
	pct := int(math.Round((elapsed / duration) * 100))
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	pos := int(math.Round((elapsed / duration) * float64(segments)))
	if pos < 0 {
		pos = 0
	}
	if pos > segments {
		pos = segments
	}
	var b strings.Builder
	for i := 0; i <= segments; i++ {
		if i == pos {
			b.WriteRune('▄')
		} else {
			b.WriteRune('▬')
		}
	}
	b.WriteString(fmt.Sprintf(" %d%%", pct))
	return b.String()
}

func nowPlayingKeyboardWithProgress(paused, autoplay bool, botUsername string, chatID int64, progressLabel string) *td.ReplyMarkupInlineKeyboard {
	if strings.TrimSpace(progressLabel) == "" {
		progressLabel = "▄▬▬▬▬▬▬▬▬▬▬ 0%"
	}
	progressRow := []td.InlineKeyboardButton{
		{
			Text:  progressLabel,
			Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_noop")},
			Style: td.ButtonStyleDefault{},
		},
	}

	autoplayLabel := "ᴀᴜᴛᴏᴘʟᴀʏ : ᴏꜰꜰ"
	var autoplayStyle td.ButtonStyle = td.ButtonStyleDefault{}
	if autoplay {
		autoplayLabel = "ᴀᴜᴛᴏᴘʟᴀʏ : ᴏɴ"
		autoplayStyle = td.ButtonStylePrimary{}
	}
	autoplayBtn := td.InlineKeyboardButton{
		Text:  autoplayLabel,
		Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_autoplay")},
		Style: autoplayStyle,
	}

	var row2 []td.InlineKeyboardButton
	if botUsername != "" {
		vd := "webapp_verify:np:0"
		if paused {
			vd = "webapp_verify:np:1"
		}
		row2 = append(row2, roomActionButton("ᴏᴘᴇɴ ʀᴏᴏᴍ", vd, botUsername, chatID))
	}
	row2 = append(row2, autoplayBtn)

	channelBtn := td.InlineKeyboardButton{
		Text:  "ᴄʜᴀɴɴᴇʟ",
		Type:  &td.InlineKeyboardButtonTypeUrl{Url: channelURL},
		Style: td.ButtonStyleDefault{},
	}
	skipBtn := td.InlineKeyboardButton{
		Text:  "sᴋɪᴘ",
		Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_skip")},
		Style: td.ButtonStyleDefault{},
	}

	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			progressRow,
			row2,
			{channelBtn, skipBtn},
		},
	}
}

func nowPlayingKeyboard(paused, autoplay bool, botUsername string, chatID int64) *td.ReplyMarkupInlineKeyboard {
	return nowPlayingKeyboardWithProgress(paused, autoplay, botUsername, chatID, "▄▬▬▬▬▬▬▬▬▬▬ 0%")
}

func queuedTrackKeyboard(paused bool, botUsername string, chatID int64) *td.ReplyMarkupInlineKeyboard {
	row2 := []td.InlineKeyboardButton{
		{
			Text:  "• ᴊᴏɪɴ ɴᴏᴡ •",
			Type:  &td.InlineKeyboardButtonTypeUrl{Url: channelURL},
			Style: td.ButtonStyleDefault{},
		},
	}
	if botUsername != "" {
		vd := "webapp_verify:q:0"
		if paused {
			vd = "webapp_verify:q:1"
		}
		row2 = append(row2, roomActionButton("• ᴏᴘᴇɴ ʀᴏᴏᴍ •", vd, botUsername, chatID))
	}

	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			playbackControlsRow(paused),
			row2,
		},
	}
}

func sendQueuedTrackCard(c *td.Client, updater *td.Message, chatID int64, song *utils.PlayerCache, queuePos, extraCount int, totalDuration int32) error {
	if c == nil || song == nil {
		return nil
	}

	if updater != nil && updater.Id != 0 {
		_ = c.DeleteMessages(chatID, []int64{updater.Id}, &td.DeleteMessagesOpts{Revoke: true})
	}

	title := html.EscapeString(truncate(cleanDisplayTitle(song.Name), 34))
	titleHTML := fmt.Sprintf("<b>%s</b>", title)
	if u := strings.TrimSpace(song.URL); u != "" {
		titleHTML = fmt.Sprintf("<a href=\"%s\"><b>%s</b></a>", html.EscapeString(u), title)
	}
	if extraCount > 0 {
		titleHTML = fmt.Sprintf("%s (+%d more)", titleHTML, extraCount)
	}

	durValue := song.Duration
	if extraCount > 0 && totalDuration > 0 {
		durValue = totalDuration
	}
	durText := "LIVE"
	if durValue > 0 {
		durText = utils.SecToMin(durValue)
	}

	requester := formatRequesterPlain(song.User)
	botName, botUsername := botIdentity(c)

	caption := fmt.Sprintf(
		"🎵 <b>Queue by %s</b>\n\n"+
			"▸ %s\n\n"+
			"<pre>┌ Position  #%d in queue\n"+
			"├ Duration  %s\n"+
			"└ For       %s</pre>",
		formatBotBrandLink(botName, botUsername),
		titleHTML,
		queuePos,
		html.EscapeString(durText),
		requester,
	)

	paused := web.Manager.GetRoomStateData(c, chatID).Playback.Status == "paused"
	_, err := SendHTML(c, chatID, caption, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           queuedTrackKeyboard(paused, botUsername, chatID),
	})
	return err
}

func buildNowPlayingCaption(botName, botUsername string, chatID int64, song *utils.PlayerCache) string {
	title := html.EscapeString(truncate(cleanDisplayTitle(song.Name), 34))
	titleHTML := fmt.Sprintf("<b>%s</b>", title)
	if u := strings.TrimSpace(song.URL); u != "" {
		titleHTML = fmt.Sprintf("<a href=\"%s\"><b>%s</b></a>", html.EscapeString(u), title)
	}

	durTag := "LIVE"
	if song.Duration > 0 {
		durTag = utils.SecToMin(song.Duration)
	}

	platform := strings.TrimSpace(string(song.Platform))
	if platform == "" {
		platform = "Audio"
	}

	requester := formatRequesterPlain(song.User)

	return fmt.Sprintf(
		"<tg-emoji emoji-id=\"6041973732166078682\">🎧</tg-emoji> <b>—— %s ——</b> <tg-emoji emoji-id=\"6041973732166078682\">🎧</tg-emoji>\n\n"+
			"▸ %s\n\n"+
			"<blockquote><tg-emoji emoji-id=\"5850317551090800862\">⏱</tg-emoji> <b>Duration :</b> <code>%s</code>\n"+
			"<tg-emoji emoji-id=\"6044117517847236354\">📡</tg-emoji> <b>Platform :</b> <code>%s</code>\n"+
			"<tg-emoji emoji-id=\"6032653721853234759\">👤</tg-emoji> <b>For :</b> %s</blockquote>",
		formatBotBrandLink(botName, botUsername),
		titleHTML,
		html.EscapeString(durTag),
		html.EscapeString(platform),
		requester,
	)
}

func downloadToTempFile(url string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := thumbHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("thumbnail HTTP %d", resp.StatusCode)
	}

	tmp, err := os.CreateTemp("", "crispy-thumb-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()

	if _, err := io.Copy(tmp, io.LimitReader(resp.Body, 10<<20)); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return tmpPath, nil
}

func cropImageTo16x9(srcPath, outPath string) error {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}

	tmpOut := outPath + ".tmp.jpg"
	_ = os.Remove(tmpOut)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(
		ctx,
		ffmpegPath,
		"-y",
		"-i", srcPath,
		"-vf", "scale=1280:720:force_original_aspect_ratio=increase,crop=1280:720",
		"-frames:v", "1",
		"-q:v", "3",
		tmpOut,
	)
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmpOut)
		return err
	}

	if err := os.Rename(tmpOut, outPath); err != nil {
		_ = os.Remove(tmpOut)
		return err
	}
	return nil
}

// prepareTrackBanner16x9 resolves the track thumbnail cropped to 16:9 (1280x720)
// or falls back to a default 16:9 music banner when unavailable.
func prepareTrackBanner16x9(song *utils.PlayerCache) string {
	thumb := ""
	if song != nil {
		thumb = strings.TrimSpace(song.Thumbnail)
	}

	if thumb != "" {
		sum := sha256.Sum256([]byte(thumb))
		cacheDir := filepath.Join(config.DownloadsDir, "thumbs")
		cachedPath := filepath.Join(cacheDir, fmt.Sprintf("%x_16x9.jpg", sum[:12]))
		if info, err := os.Stat(cachedPath); err == nil && info.Size() > 0 {
			return cachedPath
		}

		if isRemoteBannerURL(thumb) {
			if rawTmp, err := downloadToTempFile(thumb); err == nil {
				cropErr := cropImageTo16x9(rawTmp, cachedPath)
				_ = os.Remove(rawTmp)
				if cropErr == nil {
					return cachedPath
				}
			}
			return thumb
		}

		if info, err := os.Stat(thumb); err == nil && !info.IsDir() {
			if err := cropImageTo16x9(thumb, cachedPath); err == nil {
				return cachedPath
			}
			return thumb
		}
	}

	if playingBg := ensureSingleAnimatedBanner("playing_bg.png"); playingBg != "" {
		return playingBg
	}
	return nextStartBanner()
}

var (
	nowPlayingMsgMu     sync.RWMutex
	nowPlayingMsgs      = make(map[int64]int64)
	nowPlayingTickers   = make(map[int64]context.CancelFunc)
	nowPlayingTickerSeq = make(map[int64]uint64)
)

func setNowPlayingMessageID(chatID, msgID int64) {
	if chatID == 0 || msgID == 0 {
		return
	}
	nowPlayingMsgMu.Lock()
	var cancel context.CancelFunc
	if prevMsgID := nowPlayingMsgs[chatID]; prevMsgID != 0 && prevMsgID != msgID {
		if prev, ok := nowPlayingTickers[chatID]; ok {
			cancel = prev
			delete(nowPlayingTickers, chatID)
		}
	}
	nowPlayingMsgs[chatID] = msgID
	nowPlayingMsgMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func clearNowPlayingMessageID(chatID, msgID int64) {
	if chatID == 0 {
		return
	}
	nowPlayingMsgMu.Lock()
	var cancel context.CancelFunc
	if msgID == 0 || nowPlayingMsgs[chatID] == msgID {
		delete(nowPlayingMsgs, chatID)
		if prev, ok := nowPlayingTickers[chatID]; ok {
			cancel = prev
			delete(nowPlayingTickers, chatID)
		}
	}
	nowPlayingMsgMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func startNowPlayingProgressTicker(c *td.Client, chatID, msgID int64, trackID string, duration int32, botUsername string) {
	if c == nil || chatID == 0 || msgID == 0 || duration <= 0 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	nowPlayingMsgMu.Lock()
	prev := nowPlayingTickers[chatID]
	nowPlayingTickerSeq[chatID]++
	mySeq := nowPlayingTickerSeq[chatID]
	nowPlayingTickers[chatID] = cancel
	nowPlayingMsgMu.Unlock()
	if prev != nil {
		prev()
	}

	go func() {
		defer func() {
			nowPlayingMsgMu.Lock()
			if nowPlayingTickerSeq[chatID] == mySeq {
				delete(nowPlayingTickers, chatID)
			}
			nowPlayingMsgMu.Unlock()
		}()

		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()

		lastBar := formatNowPlayingProgressBar(0, float64(duration))
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if getNowPlayingMessageID(chatID) != msgID {
					return
				}
				state := web.Manager.GetRoomStateData(c, chatID)
				if state.Track == nil || (trackID != "" && state.Track.ID != trackID) {
					return
				}
				if state.Playback.Status == "stopped" || state.Playback.Status == "idle" {
					return
				}
				if state.Playback.Status == "paused" {
					continue
				}
				bar := formatNowPlayingProgressBar(state.Playback.Position, float64(duration))
				if bar == lastBar {
					continue
				}
				lastBar = bar
				autoplay := room.ChatCache.GetAutoplay(chatID)
				markup := nowPlayingKeyboardWithProgress(false, autoplay, botUsername, chatID, bar)
				_, err := c.EditMessageReplyMarkup(chatID, msgID, &td.EditMessageReplyMarkupOpts{ReplyMarkup: markup})
				if err != nil {
					lower := strings.ToLower(err.Error())
					if strings.Contains(lower, "message_id_invalid") || strings.Contains(lower, "not found") || strings.Contains(lower, "deleted") {
						return
					}
				}
			}
		}
	}()
}

func getNowPlayingMessageID(chatID int64) int64 {
	if chatID == 0 {
		return 0
	}
	nowPlayingMsgMu.RLock()
	msgID := nowPlayingMsgs[chatID]
	nowPlayingMsgMu.RUnlock()
	return msgID
}

func syncNowPlayingAutoplayMarkup(c *td.Client, chatID int64, enabled bool) {
	if c == nil || chatID == 0 {
		return
	}
	msgID := getNowPlayingMessageID(chatID)
	if msgID == 0 {
		return
	}
	_, botUsername := botIdentity(c)
	paused := web.Manager.GetRoomStateData(c, chatID).Playback.Status == "paused"
	markup := nowPlayingKeyboard(paused, enabled, botUsername, chatID)
	_, _ = c.EditMessageReplyMarkup(chatID, msgID, &td.EditMessageReplyMarkupOpts{ReplyMarkup: markup})
}

func sendNowPlayingCard(c *td.Client, reply *td.Message, chatID int64, song *utils.PlayerCache) error {
	if c == nil || song == nil {
		return nil
	}

	if reply != nil && reply.Id != 0 {
		_ = c.DeleteMessages(chatID, []int64{reply.Id}, &td.DeleteMessagesOpts{Revoke: true})
	}

	botName, botUsername := botIdentity(c)
	caption := buildNowPlayingCaption(botName, botUsername, chatID, song)
	autoplay := room.ChatCache.GetAutoplay(chatID)
	markup := nowPlayingKeyboard(false, autoplay, botUsername, chatID)

	sentMsg, err := SendHTML(c, chatID, caption, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
	if err == nil && sentMsg != nil {
		setNowPlayingMessageID(chatID, sentMsg.Id)
		startNowPlayingProgressTicker(c, chatID, sentMsg.Id, song.TrackID, song.Duration, botUsername)
	}
	return err
}

func sendQueueCompleteCard(c *td.Client, chatID int64) error {
	if c == nil || chatID == 0 {
		return nil
	}
	clearNowPlayingMessageID(chatID, 0)
	botName, botUsername := botIdentity(c)
	text := fmt.Sprintf(
		"🎶 <b>%s</b> · ǫᴜᴇᴜᴇ ᴄᴏᴍᴘʟᴇᴛᴇ\n\n"+
			"<pre>✦ sᴛᴀᴛᴜs :- ɪᴅʟᴇ\n"+
			"✦ All queued tracks have finished playing and voice chat has closed.\n"+
			"Use /play song anytime to start another session.</pre>",
		botName,
	)

	closeBtn := td.InlineKeyboardButton{
		Text:  "ᴄʟᴏsᴇ",
		Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
		Style: td.ButtonStyleDanger{},
	}
	var row []td.InlineKeyboardButton
	if botUsername != "" {
		row = append(row, td.InlineKeyboardButton{
			Text:  "ᴏᴘᴇɴ ʀᴏᴏᴍ",
			Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s/web?startapp=%d", botUsername, chatID)},
			Style: td.ButtonStylePrimary{},
		})
	}
	row = append(row, closeBtn)

	_, err := SendHTML(c, chatID, text, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           &td.ReplyMarkupInlineKeyboard{Rows: [][]td.InlineKeyboardButton{row}},
	})
	return err
}

func sendPlayGuideCard(c *td.Client, m *td.Message) error {
	_, botUsername := botIdentity(c)

	caption := "🎵 <b>ʜᴏᴡ ᴛᴏ ᴘʟᴀʏ ᴍᴜsɪᴄ</b>\n\n" +
		"Please enter a song name, artist, or link after the command.\n\n" +
		"<pre>✦ Examples\n" +
		"/play Kesariya\n" +
		"/play https://youtu.be/...\n" +
		"/fplay Believer</pre>"

	closeBtn := td.InlineKeyboardButton{
		Text:  "ᴄʟᴏsᴇ",
		Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
		Style: td.ButtonStyleDanger{},
	}

	var rows [][]td.InlineKeyboardButton
	if botUsername != "" {
		rows = append(rows, []td.InlineKeyboardButton{
			{
				Text:  "ᴀʟʟ ᴄᴏᴍᴍᴀɴᴅs",
				Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s?start=help", botUsername)},
				Style: td.ButtonStylePrimary{},
			},
			closeBtn,
		})
	} else {
		rows = append(rows, []td.InlineKeyboardButton{closeBtn})
	}
	markup := &td.ReplyMarkupInlineKeyboard{Rows: rows}

	banner := ensureSingleAnimatedBanner("play_guide.png")
	if banner != "" && isAnimatedBanner(banner) {
		if _, err := c.SendAnimation(m.ChatId, bannerInputFile(banner), &td.SendAnimationOpts{
			Caption:     ApplyEmojiCaption(caption),
			ParseMode:   "HTML",
			Width:       bannerWidth,
			Height:      bannerHeight,
			ReplyMarkup: markup,
		}); err == nil {
			return nil
		}
	}

	if banner != "" {
		if _, err := c.SendPhoto(m.ChatId, bannerInputFile(banner), &td.SendPhotoOpts{
			Caption:     ApplyEmojiCaption(caption),
			ParseMode:   "HTML",
			Width:       bannerWidth,
			Height:      bannerHeight,
			ReplyMarkup: markup,
		}); err == nil {
			return nil
		}
	}

	_, err := SendHTML(c, m.ChatId, caption, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
	return err
}

func buildProgressTimeline(elapsed, total int32) string {
	if elapsed < 0 {
		elapsed = 0
	}
	pos := 0
	if total > 0 {
		if elapsed > total {
			elapsed = total
		}
		pos = int(math.Round(float64(elapsed) / float64(total) * 9))
		if pos < 0 {
			pos = 0
		}
		if pos > 9 {
			pos = 9
		}
	}

	var bar strings.Builder
	for i := 0; i < 10; i++ {
		if i == pos {
			bar.WriteRune('●')
		} else if i < pos {
			bar.WriteRune('━')
		} else {
			bar.WriteRune('─')
		}
	}

	endTag := "LIVE"
	if total > 0 {
		endTag = utils.SecToMin(total)
	}
	return fmt.Sprintf("%s %s %s", utils.SecToMin(elapsed), bar.String(), endTag)
}

func streamTypeLabel(song *utils.PlayerCache) string {
	kind := "Audio"
	if song.IsVideo {
		kind = "Video"
	}
	platform := strings.TrimSpace(song.Platform)
	switch strings.ToLower(platform) {
	case "", "unknown":
		return kind
	case utils.YouTube:
		return "YouTube · " + kind
	case utils.Spotify:
		return "Spotify · " + kind
	case utils.Apple:
		return "Apple Music · " + kind
	case utils.SoundCloud:
		return "SoundCloud · " + kind
	case utils.JioSaavn:
		return "JioSaavn · " + kind
	case utils.Telegram:
		return "Telegram · " + kind
	default:
		return strings.ToUpper(platform[:1]) + platform[1:] + " · " + kind
	}
}

func playingKeyboard(elapsed, total int32) *td.ReplyMarkupInlineKeyboard {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text:  buildProgressTimeline(elapsed, total),
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("playing_timeline")},
					Style: td.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "ǫᴜᴇᴜᴇ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_queue")},
					Style: td.ButtonStylePrimary{},
				},
				{
					Text:  "ᴄʟᴏsᴇ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
					Style: td.ButtonStyleDanger{},
				},
			},
		},
	}
}

type playingTickerEntry struct {
	cancel context.CancelFunc
	msgID  int64
}

var (
	playingTickersMu sync.Mutex
	playingTickers   = make(map[int64]*playingTickerEntry)
)

func cancelPlayingTickerForMessage(chatID, messageID int64) {
	playingTickersMu.Lock()
	defer playingTickersMu.Unlock()

	if entry, ok := playingTickers[chatID]; ok && (messageID == 0 || entry.msgID == messageID) {
		entry.cancel()
		delete(playingTickers, chatID)
	}
}

func startPlayingTicker(c *td.Client, chatID, messageID int64, trackID, trackName string, initialLabel string) {
	if c == nil || chatID == 0 || messageID == 0 {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())

	playingTickersMu.Lock()
	if prev, ok := playingTickers[chatID]; ok {
		prev.cancel()
	}
	playingTickers[chatID] = &playingTickerEntry{cancel: cancel, msgID: messageID}
	playingTickersMu.Unlock()

	go func() {
		defer func() {
			cancel()
			playingTickersMu.Lock()
			if cur, ok := playingTickers[chatID]; ok && cur.msgID == messageID {
				delete(playingTickers, chatID)
			}
			playingTickersMu.Unlock()
		}()

		ticker := time.NewTicker(6 * time.Second)
		defer ticker.Stop()
		maxTimer := time.NewTimer(10 * time.Minute)
		defer maxTimer.Stop()

		lastLabel := initialLabel

		for {
			select {
			case <-ctx.Done():
				return
			case <-maxTimer.C:
				return
			case <-ticker.C:
				if !room.ChatCache.IsActive(chatID) {
					return
				}
				current := room.ChatCache.GetPlayingTrack(chatID)
				if current == nil || current.TrackID != trackID || current.Name != trackName {
					return
				}

				state := web.Manager.GetRoomStateData(c, chatID)
				if state.Playback.Status == "stopped" {
					return
				}
				if state.Playback.Status == "paused" {
					continue
				}

				playedSec, _ := web.Manager.PlayedTime(c, chatID)
				var elapsed int32
				if playedSec > 0 && playedSec < math.MaxInt {
					elapsed = int32(playedSec)
				}

				nextLabel := buildProgressTimeline(elapsed, current.Duration)
				if nextLabel == lastLabel {
					continue
				}

				_, err := c.EditMessageReplyMarkup(chatID, messageID, &td.EditMessageReplyMarkupOpts{
					ReplyMarkup: playingKeyboard(elapsed, current.Duration),
				})
				if err != nil {
					lowerErr := strings.ToLower(err.Error())
					if strings.Contains(lowerErr, "message is not modified") || strings.Contains(err.Error(), "MESSAGE_NOT_MODIFIED") {
						lastLabel = nextLabel
						continue
					}
					return
				}
				lastLabel = nextLabel
			}
		}
	}()
}

func resolvePlayingPhotoBanner() string {
	cropOrSource := func(srcPath, cacheName string) string {
		cached := filepath.Join(config.DownloadsDir, "thumbs", cacheName+"_16x9.jpg")
		srcInfo, srcErr := os.Stat(srcPath)
		if srcErr != nil || srcInfo.IsDir() {
			return ""
		}
		if outInfo, outErr := os.Stat(cached); outErr == nil && outInfo.Size() > 0 && !outInfo.ModTime().Before(srcInfo.ModTime()) {
			return cached
		}
		if err := cropImageTo16x9(srcPath, cached); err == nil {
			return cached
		}
		return srcPath
	}

	if path := cropOrSource(filepath.Join(bannersDir, "playing_bg.png"), "playing_bg"); path != "" {
		return path
	}

	entries, err := os.ReadDir(bannersDir)
	if err != nil {
		return ""
	}

	var fallbackCandidate string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if !isStaticImageExt(ext) {
			continue
		}
		fullPath := filepath.Join(bannersDir, name)
		if isDedicatedFeatureBanner(name) {
			if fallbackCandidate == "" {
				fallbackCandidate = fullPath
			}
			continue
		}
		return cropOrSource(fullPath, strings.TrimSuffix(name, filepath.Ext(name)))
	}

	if fallbackCandidate != "" {
		base := filepath.Base(fallbackCandidate)
		return cropOrSource(fallbackCandidate, strings.TrimSuffix(base, filepath.Ext(base)))
	}
	return ""
}

func playingTimelineCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	if cb == nil {
		return nil
	}

	chatID := cb.ChatId
	if !room.ChatCache.IsActive(chatID) {
		_ = cb.Answer(c, "No active playback.", nil)
		return nil
	}

	current := room.ChatCache.GetPlayingTrack(chatID)
	if current == nil {
		_ = cb.Answer(c, "No active playback.", nil)
		return nil
	}

	playedSec, _ := web.Manager.PlayedTime(c, chatID)
	var elapsed int32
	if playedSec > 0 && playedSec < math.MaxInt {
		elapsed = int32(playedSec)
	}
	if current.Duration > 0 && elapsed > current.Duration {
		elapsed = current.Duration
	}

	endTag := "LIVE"
	if current.Duration > 0 {
		endTag = utils.SecToMin(current.Duration)
	}
	_ = cb.Answer(c, fmt.Sprintf("Playing: %s / %s", utils.SecToMin(elapsed), endTag), nil)

	_, _ = c.EditMessageReplyMarkup(chatID, cb.MessageId, &td.EditMessageReplyMarkupOpts{
		ReplyMarkup: playingKeyboard(elapsed, current.Duration),
	})
	return nil
}

// playingHandler handles the /playing command.
func playingHandler(c *td.Client, m *td.Message) error {
	if !ensureForceSub(c, m) {
		return td.EndGroups
	}
	deleteCmd(c, m)
	chatID := m.ChatId

	if !room.ChatCache.IsActive(chatID) {
		_, err := SendHTML(c,
			chatID,
			"▸ <b>ɴᴏ ᴀᴄᴛɪᴠᴇ sᴛʀᴇᴀᴍ</b>\nNothing is currently playing in this room.",
			&td.SendMessageOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           closeOnlyKeyboard(),
			},
		)
		return err
	}

	song := room.ChatCache.GetPlayingTrack(chatID)
	if song == nil {
		_, err := SendHTML(c,
			chatID,
			"▸ <b>ɴᴏ ᴀᴄᴛɪᴠᴇ sᴛʀᴇᴀᴍ</b>\nNothing is currently playing in this room.",
			&td.SendMessageOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           closeOnlyKeyboard(),
			},
		)
		return err
	}

	botName, _ := botIdentity(c)
	callerID := m.SenderID()
	if callerID == 0 && m.IsPrivate() {
		callerID = chatID
	}
	callerMention := formatUserMention(callerID, firstName(c, m))

	title := html.EscapeString(truncate(song.Name, 54))
	if strings.TrimSpace(song.URL) != "" {
		title = fmt.Sprintf("<a href=\"%s\">%s</a>", html.EscapeString(song.URL), title)
	}

	playedSec, _ := web.Manager.PlayedTime(c, chatID)
	var elapsed int32
	if playedSec > 0 && playedSec < math.MaxInt {
		elapsed = int32(playedSec)
	}

	caption := fmt.Sprintf(
		"🎶 <b>%s</b> · ɴᴏᴡ ᴘʟᴀʏɪɴɢ\n"+
			"👤 ᴄʜᴇᴄᴋᴇᴅ ʙʏ :- %s\n\n"+
			"<pre>▶️ ɴᴏᴡ sᴛʀᴇᴀᴍɪɴɢ\n"+
			"✦ sᴛʀᴇᴀᴍɪɴɢ :- %s\n"+
			"✦ sᴛʀᴇᴀᴍ ᴛʏᴘᴇ :- %s\n"+
			"✦ ʀᴇǫᴜᴇsᴛᴇᴅ ʙʏ :- %s</pre>",
		botName,
		callerMention,
		title,
		html.EscapeString(streamTypeLabel(song)),
		formatRequesterHTML(chatID, song.TrackID, song.User),
	)

	initialTimeline := buildProgressTimeline(elapsed, song.Duration)
	markup := playingKeyboard(elapsed, song.Duration)

	var sentMsg *td.Message
	var sendErr error

	if banner := resolvePlayingPhotoBanner(); banner != "" {
		sentMsg, sendErr = c.SendPhoto(chatID, bannerInputFile(banner), &td.SendPhotoOpts{
			Caption:     ApplyEmojiCaption(caption),
			ParseMode:   "HTML",
			Width:       bannerWidth,
			Height:      bannerHeight,
			ReplyMarkup: markup,
		})
	}

	if sentMsg == nil || sendErr != nil {
		sentMsg, sendErr = SendHTML(c, chatID, caption, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           markup,
		})
	}

	if sendErr == nil && sentMsg != nil {
		startPlayingTicker(c, chatID, sentMsg.Id, song.TrackID, song.Name, initialTimeline)
	}
	return sendErr
}

func buildQueueCard(c *td.Client, chatID int64) (string, bool) {
	queue := room.ChatCache.GetQueue(chatID)
	if len(queue) == 0 || !room.ChatCache.IsActive(chatID) {
		return "▸ <b>ǫᴜᴇᴜᴇ ᴇᴍᴘᴛʏ</b>\n<pre>┌ Status : Idle\n└ Use /play [song]</pre>", false
	}

	current := queue[0]
	playedTime, _ := web.Manager.PlayedTime(c, chatID)
	progress := "00:00"
	if playedTime > 0 && playedTime < math.MaxInt {
		progress = utils.SecToMin(int32(playedTime))
	}

	nowTitle := html.EscapeString(truncate(current.Name, 54))
	if strings.TrimSpace(current.URL) != "" {
		nowTitle = fmt.Sprintf("<a href=\"%s\">%s</a>", html.EscapeString(current.URL), nowTitle)
	}

	nowDuration := "<code>LIVE</code>"
	if current.Duration > 0 {
		nowDuration = fmt.Sprintf("<code>%s / %s</code>", progress, utils.SecToMin(current.Duration))
	}

	autoplayTag := "ᴏꜰꜰ"
	if room.ChatCache.GetAutoplay(chatID) {
		autoplayTag = "ᴏɴ"
	}

	upcoming := queue[1:]

	var b strings.Builder
	b.WriteString("▶️ <b>ᴄᴜʀʀᴇɴᴛʟʏ ᴘʟᴀʏɪɴɢ :-</b>\n\n")
	b.WriteString(fmt.Sprintf("✦ <b>ᴛɪᴛʟᴇ :-</b> %s\n", nowTitle))
	b.WriteString(fmt.Sprintf("✦ <b>ᴅᴜʀᴀᴛɪᴏɴ :-</b> %s\n", nowDuration))
	b.WriteString(fmt.Sprintf("✦ <b>ʀᴇǫᴜᴇsᴛᴇᴅ ʙʏ :-</b> %s\n", formatRequesterHTML(chatID, current.TrackID, current.User)))
	b.WriteString(fmt.Sprintf("✦ <b>ᴀᴜᴛᴏᴘʟᴀʏ :-</b> <code>%s</code>\n\n", autoplayTag))

	if len(upcoming) == 0 {
		b.WriteString("<pre>No upcoming tracks in queue.</pre>")
		return b.String(), true
	}

	b.WriteString("<pre>")
	const maxQueueMessageLen = 3980
	for i, song := range upcoming {
		title := html.EscapeString(truncate(song.Name, 44))
		if strings.TrimSpace(song.URL) != "" {
			title = fmt.Sprintf("<a href=\"%s\">%s</a>", html.EscapeString(song.URL), title)
		}
		dur := "LIVE"
		if song.Duration > 0 {
			dur = utils.SecToMin(song.Duration)
		}
		prefix := ""
		if i > 0 {
			prefix = "\n"
		}
		entry := fmt.Sprintf(
			"%s%d. %s\n└ %s · %s",
			prefix,
			i+2,
			title,
			dur,
			formatRequesterHTML(chatID, song.TrackID, song.User),
		)
		if b.Len()+len(entry)+64 > maxQueueMessageLen {
			remaining := len(upcoming) - i
			b.WriteString(fmt.Sprintf("\n...and %d more track(s)", remaining))
			break
		}
		b.WriteString(entry)
	}
	b.WriteString("</pre>")

	return strings.TrimSpace(b.String()), true
}
