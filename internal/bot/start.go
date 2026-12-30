/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/store"

	td "github.com/AshokShau/gotdbot"
)

const (
	channelURL     = "https://t.me/pplitsme"
	supportChatURL = "https://t.me/halocaine"
	bannersDir     = "internal/web/static/banners"
	bannerWidth    = int32(1280)
	bannerHeight   = int32(720)
	loadingFrameMs = 350 * time.Millisecond
)

var (
	startBannerMu   sync.Mutex
	lastStartBanner string
	bannerAnimOnce  sync.Once
)

func init() {
	ensureAnimatedBanners()
	logLoadedStartBanners()
}

func isStaticImageExt(ext string) bool {
	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp":
		return true
	default:
		return false
	}
}

func isAnimatedExt(ext string) bool {
	return ext == ".mp4" || ext == ".gif"
}

func stripURLSuffix(target string) string {
	if idx := strings.IndexAny(target, "?#"); idx >= 0 {
		return target[:idx]
	}
	return target
}

func isAnimatedBanner(banner string) bool {
	ext := strings.ToLower(filepath.Ext(stripURLSuffix(banner)))
	return isAnimatedExt(ext)
}

func isRemoteBannerURL(banner string) bool {
	lower := strings.ToLower(strings.TrimSpace(banner))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func encodeBannerMP4(ffmpegPath, srcPath, outPath string) error {
	tmpPath := strings.TrimSuffix(outPath, ".mp4") + ".tmp.mp4"
	_ = os.Remove(tmpPath)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	cmd := exec.CommandContext(
		ctx,
		ffmpegPath,
		"-y",
		"-loop", "1",
		"-i", srcPath,
		"-vf", "scale=1280:720:force_original_aspect_ratio=increase,crop=1280:720,scale=2560:1440:flags=lanczos,zoompan=z='min(zoom+0.0007,1.08)':d=120:x='iw/2-(iw/zoom/2)':y='ih/2-(ih/zoom/2)':s=1280x720:fps=30,format=yuv420p",
		"-t", "4",
		"-c:v", "libx264",
		"-preset", "medium",
		"-crf", "20",
		"-movflags", "+faststart",
		"-an",
		tmpPath,
	)
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func isDedicatedFeatureBanner(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "play_guide") ||
		strings.HasPrefix(lower, "playing_bg") ||
		strings.HasPrefix(lower, "settings_bg") ||
		strings.HasPrefix(lower, "admin_bg")
}

// ensureSingleAnimatedBanner converts a named static image in bannersDir to a 16:9 (1280x720)
// looping MP4 if ffmpeg is available, falling back to the static file path or "" if missing.
func ensureSingleAnimatedBanner(fileName string) string {
	srcPath := filepath.Join(bannersDir, fileName)
	stem := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	outPath := filepath.Join(bannersDir, stem+"_anim.mp4")

	srcInfo, srcErr := os.Stat(srcPath)
	outInfo, outErr := os.Stat(outPath)
	if outErr == nil && outInfo.Size() > 0 {
		if srcErr != nil || !outInfo.ModTime().Before(srcInfo.ModTime()) {
			return outPath
		}
	}

	if srcErr != nil {
		return ""
	}

	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return srcPath
	}

	if err := encodeBannerMP4(ffmpegPath, srcPath, outPath); err != nil {
		slog.Warn("[StartBanners] Failed to animate banner image; falling back to static image", "source", srcPath, "error", err)
		return srcPath
	}
	slog.Info("[StartBanners] Generated 16:9 looping banner animation", "source", srcPath, "output", outPath)
	return outPath
}

// ensureAnimatedBanners converts static images in bannersDir into smooth 4s 16:9 (1280x720)
// looping *_anim.mp4 files via ffmpeg when available, falling back silently if ffmpeg is absent.
func ensureAnimatedBanners() {
	bannerAnimOnce.Do(func() {
		info, err := os.Stat(bannersDir)
		if err != nil || !info.IsDir() {
			slog.Warn("[StartBanners] Banner directory not found; using START_IMGS or config.StartImg fallback", "dir", bannersDir, "error", err)
			return
		}

		ffmpegPath, err := exec.LookPath("ffmpeg")
		if err != nil {
			slog.Warn("[StartBanners] ffmpeg not found on PATH; static images in banners directory will be sent as 16:9 photos", "dir", bannersDir)
			return
		}

		entries, err := os.ReadDir(bannersDir)
		if err != nil {
			slog.Warn("[StartBanners] Unable to read banner directory", "dir", bannersDir, "error", err)
			return
		}

		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}

			name := entry.Name()
			ext := strings.ToLower(filepath.Ext(name))
			if !isStaticImageExt(ext) {
				continue
			}

			srcPath := filepath.Join(bannersDir, name)
			stem := strings.TrimSuffix(name, filepath.Ext(name))
			outPath := filepath.Join(bannersDir, stem+"_anim.mp4")

			srcInfo, srcErr := entry.Info()
			if outInfo, outErr := os.Stat(outPath); outErr == nil && outInfo.Size() > 0 && srcErr == nil && !outInfo.ModTime().Before(srcInfo.ModTime()) {
				continue
			}

			if runErr := encodeBannerMP4(ffmpegPath, srcPath, outPath); runErr != nil {
				slog.Warn("[StartBanners] Failed to animate banner image; falling back to static image", "source", srcPath, "error", runErr)
				continue
			}
			slog.Info("[StartBanners] Generated 16:9 looping banner animation", "source", srcPath, "output", outPath)
		}
	})
}

func scanBannerDir() []string {
	entries, err := os.ReadDir(bannersDir)
	if err != nil {
		return nil
	}

	animatedStems := make(map[string]bool)
	var animatedPaths []string
	var staticPaths []string

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".tmp.mp4") || isDedicatedFeatureBanner(name) {
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		fullPath := filepath.Join(bannersDir, name)

		if isAnimatedExt(ext) {
			animatedPaths = append(animatedPaths, fullPath)
			stem := strings.TrimSuffix(name, filepath.Ext(name))
			if strings.HasSuffix(strings.ToLower(stem), "_anim") {
				animatedStems[strings.ToLower(stem[:len(stem)-len("_anim")])] = true
			}
			continue
		}

		if isStaticImageExt(ext) {
			staticPaths = append(staticPaths, fullPath)
		}
	}

	var results []string
	results = append(results, animatedPaths...)
	for _, path := range staticPaths {
		base := filepath.Base(path)
		stem := strings.ToLower(strings.TrimSuffix(base, filepath.Ext(base)))
		if !animatedStems[stem] {
			results = append(results, path)
		}
	}

	sort.Strings(results)
	return results
}

func loadStartBannersWithSources() (banners []string, source string) {
	seen := make(map[string]bool)
	add := func(candidate string) bool {
		trimmed := strings.TrimSpace(candidate)
		if trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			banners = append(banners, trimmed)
			return true
		}
		return false
	}

	envAdded := 0
	if raw := strings.TrimSpace(os.Getenv("START_IMGS")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if add(part) {
				envAdded++
			}
		}
	}

	dirAdded := 0
	for _, path := range scanBannerDir() {
		if add(path) {
			dirAdded++
		}
	}

	var sources []string
	if envAdded > 0 {
		sources = append(sources, fmt.Sprintf("START_IMGS(%d)", envAdded))
	}
	if dirAdded > 0 {
		sources = append(sources, fmt.Sprintf("%s(%d)", bannersDir, dirAdded))
	}

	if len(banners) == 0 {
		if add(config.StartImg) {
			sources = append(sources, "config.StartImg(1)")
		}
	}

	if len(sources) == 0 {
		return banners, "none"
	}
	return banners, strings.Join(sources, ", ")
}

func loadStartBanners() []string {
	banners, _ := loadStartBannersWithSources()
	return banners
}

func logLoadedStartBanners() {
	banners, source := loadStartBannersWithSources()
	if len(banners) == 0 {
		slog.Warn("[StartBanners] No start banners loaded", "dir", bannersDir)
		return
	}
	slog.Info("[StartBanners] Loaded start banners", "count", len(banners), "sources", source, "dir", bannersDir)
}

// nextStartBanner selects a banner URL or local file without repeating consecutive draws.
func nextStartBanner() string {
	ensureAnimatedBanners()

	startBannerMu.Lock()
	defer startBannerMu.Unlock()

	banners := loadStartBanners()
	if len(banners) == 0 {
		return ""
	}
	if len(banners) == 1 {
		lastStartBanner = banners[0]
		return banners[0]
	}

	idx := rand.IntN(len(banners))
	if banners[idx] == lastStartBanner {
		idx = (idx + 1 + rand.IntN(len(banners)-1)) % len(banners)
	}
	lastStartBanner = banners[idx]
	return banners[idx]
}

func bannerInputFile(banner string) td.InputFile {
	if isRemoteBannerURL(banner) {
		return td.InputFileRemote{Id: banner}
	}
	return td.InputFileLocal{Path: banner}
}

func botIdentity(c *td.Client) (botName, botUsername string) {
	if c != nil {
		if me := c.Me(); me != nil {
			botName = html.EscapeString(me.FirstName)
			if me.Usernames != nil {
				botUsername = me.Usernames.EditableUsername
			}
		}
	}
	if botName == "" {
		botName = "Music Bot"
	}
	return botName, botUsername
}

func callbackUserDisplay(c *td.Client, userID int64) (int64, string) {
	userName := "Listener"
	if c != nil && userID != 0 {
		if user, err := c.GetUser(userID); err == nil && user != nil {
			if escaped := html.EscapeString(user.FirstName); escaped != "" {
				userName = escaped
			}
		}
	}
	return userID, userName
}

func supportButton() td.InlineKeyboardButton {
	return td.InlineKeyboardButton{
		Text:  "sᴜᴘᴘᴏʀᴛ",
		Type:  &td.InlineKeyboardButtonTypeUrl{Url: supportChatURL},
		Style: td.ButtonStyleDefault{},
	}
}

func pingKeyboard() *td.ReplyMarkupInlineKeyboard {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{supportButton()},
		},
	}
}

func groupStartKeyboard(botUsername string) *td.ReplyMarkupInlineKeyboard {
	if botUsername == "" {
		return pingKeyboard()
	}
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text:  "ᴀᴅᴅ ᴛᴏ ɢʀᴏᴜᴘ",
					Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s?startgroup=true", botUsername)},
					Style: td.ButtonStylePrimary{},
				},
				supportButton(),
			},
		},
	}
}

// pingHandler handles the /ping command.
func pingHandler(c *td.Client, m *td.Message) error {
	return finishCommand(func() error { return pingResponse(c, m) }, func() { deleteCmd(c, m) })
}

func pingResponse(c *td.Client, m *td.Message) error {

	start := time.Now()

	msg, err := ReplyHTML(m, c, "✦ ᴘɪɴɢɪɴɢ...", replyOpts)
	if err != nil {
		return err
	}

	latency := time.Since(start).Milliseconds()
	stats := gatherAppStats()
	uptime := getFormattedDuration(time.Since(startTime))

	ram := stats.AppMemUsed
	if stats.SystemMemUsed != "N/A" && stats.SystemMemTotal != "N/A" {
		ram = fmt.Sprintf("%s / %s", stats.SystemMemUsed, stats.SystemMemTotal)
	}

	cpu := stats.SystemCPU
	if cpu == "N/A" {
		cpu = stats.AppCPU
	}

	disk := "N/A"
	if stats.DiskUsed != "N/A" && stats.DiskTotal != "N/A" {
		disk = fmt.Sprintf("%s / %s", stats.DiskUsed, stats.DiskTotal)
	}

	response := fmt.Sprintf(
		"╭─ ✦ ᴘɪɴɢ ᴘᴏɴɢ ✦ ─╮\n"+
			"│ ʟᴀᴛᴇɴᴄʏ :- <code>%dms</code>\n"+
			"╰──────────────╯\n\n"+
			"✦ ᴜᴘᴛɪᴍᴇ :- <code>%s</code>\n"+
			"✦ ʀᴀᴍ :- <code>%s</code>\n"+
			"✦ ᴄᴘᴜ :- <code>%s</code>\n"+
			"✦ ᴅɪsᴋ :- <code>%s</code>",
		latency,
		html.EscapeString(uptime),
		html.EscapeString(ram),
		html.EscapeString(cpu),
		html.EscapeString(disk),
	)

	_, err = EditHTML(msg, c, response, &td.EditMessageTextOpts{
		ParseMode:   "HTML",
		ReplyMarkup: pingKeyboard(),
	})
	return err
}

// startKeyboard builds the emoji-free upright small-caps inline keyboard for PM /start.
func startKeyboard(botUsername string) *td.ReplyMarkupInlineKeyboard {
	helpBtn := td.InlineKeyboardButton{
		Text:  "ʜᴇʟᴘ ᴀɴᴅ ᴄᴏᴍᴍᴀɴᴅ",
		Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_all")},
		Style: td.ButtonStyleDefault{},
	}
	channelBtn := td.InlineKeyboardButton{
		Text:  "ᴄʜᴀɴɴᴇʟ",
		Type:  &td.InlineKeyboardButtonTypeUrl{Url: channelURL},
		Style: td.ButtonStyleDefault{},
	}

	if botUsername == "" {
		return &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{
				{helpBtn},
				{channelBtn, supportButton()},
			},
		}
	}

	rows := [][]td.InlineKeyboardButton{
		{
			{
				Text:  "ᴏᴘᴇɴ ʀᴏᴏᴍ",
				Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s/web", botUsername)},
				Style: td.ButtonStylePrimary{},
			},
			{
				Text:  "ᴀᴅᴅ ᴛᴏ ɢʀᴏᴜᴘ",
				Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s?startgroup=true", botUsername)},
				Style: td.ButtonStyleDefault{},
			},
		},
		{
			helpBtn,
		},
		{
			channelBtn,
			supportButton(),
		},
	}
	return &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

func buildPrivateStartCaption(botName string, userID int64, userName string) string {
	return fmt.Sprintf(
		"✦ <b>Welcome,</b> <a href=\"tg://user?id=%d\">%s</a>!\n\n"+
			"<b>%s</b> · Stream synchronized high-quality music in Voice Chat and the Telegram Web Player.\n\n"+
			"<blockquote><b>Supported Platforms</b>\n"+
			"YouTube · Spotify · Apple Music · SoundCloud · Deezer · Twitch</blockquote>",
		userID,
		userName,
		botName,
	)
}

func buildPrivateStartRichHTML(banner, botName string, userID int64, userName string) string {
	imgPrefix := ""
	if banner != "" {
		imgPrefix = fmt.Sprintf("<img src=\"%s\"/>\n", html.EscapeString(banner))
	}
	return imgPrefix + fmt.Sprintf(
		"<p>✦ <b>Welcome,</b> <a href=\"tg://user?id=%d\">%s</a>!</p>\n"+
			"<p><b>%s</b> · Stream synchronized high-quality music in Voice Chat and the Telegram Web Player.</p>\n"+
			"<blockquote><b>Supported Platforms</b><br/>"+
			"YouTube · Spotify · Apple Music · SoundCloud · Deezer · Twitch</blockquote>",
		userID,
		userName,
		botName,
	)
}

func buildGroupStartCaption(botName, uptime string) string {
	return fmt.Sprintf(
		"✦ <b>%s</b> ɪs ᴏɴʟɪɴᴇ\n"+
			"⏱ ᴜᴘᴛɪᴍᴇ :- <code>%s</code>",
		botName,
		html.EscapeString(uptime),
	)
}

func buildGroupStartRichHTML(banner, botName, uptime string) string {
	imgPrefix := ""
	if banner != "" {
		imgPrefix = fmt.Sprintf("<img src=\"%s\"/>\n", html.EscapeString(banner))
	}
	return imgPrefix + fmt.Sprintf(
		"<p>✦ <b>%s</b> ɪs ᴏɴʟɪɴᴇ<br/>"+
			"⏱ ᴜᴘᴛɪᴍᴇ :- <code>%s</code></p>",
		botName,
		html.EscapeString(uptime),
	)
}

func sendStartBannerMessage(c *td.Client, chatID int64, banner, captionHTML, richHTML string, markup td.ReplyMarkup) error {
	if banner != "" && isAnimatedBanner(banner) {
		_, err := c.SendAnimation(chatID, bannerInputFile(banner), &td.SendAnimationOpts{
			Caption:     ApplyEmojiCaption(captionHTML),
			ParseMode:   "HTML",
			Width:       bannerWidth,
			Height:      bannerHeight,
			ReplyMarkup: markup,
		})
		return err
	}

	if banner != "" {
		_, err := c.SendPhoto(chatID, bannerInputFile(banner), &td.SendPhotoOpts{
			Caption:     ApplyEmojiCaption(captionHTML),
			ParseMode:   "HTML",
			Width:       bannerWidth,
			Height:      bannerHeight,
			ReplyMarkup: markup,
		})
		if err == nil {
			return nil
		}
		slog.Warn("[StartBanners] SendPhoto failed; falling back to RichMessage", "banner", banner, "error", err)
	}

	richMessage := &td.InputRichMessage{
		Source: &td.RichMessageSourceHtml{
			Text: richHTML,
		},
	}
	_, err := c.SendRichMessage(chatID, richMessage, &td.SendMessageOpts{
		ReplyMarkup: markup,
	})
	return err
}

func editStartCard(c *td.Client, chatID, messageID int64, richHTML, captionHTML string, markup td.ReplyMarkup) error {
	richMessage := &td.InputRichMessage{
		Source: &td.RichMessageSourceHtml{
			Text: richHTML,
		},
	}
	_, err := c.EditMessageTextContent(chatID, &td.InputMessageRichMessage{Message: richMessage}, messageID, &td.EditMessageTextContentOpts{
		ReplyMarkup: markup,
	})
	if err == nil {
		return nil
	}

	_, capErr := c.EditMessageCaption(chatID, messageID, captionHTML, &td.EditMessageCaptionOpts{
		ParseMode:   "HTML",
		ReplyMarkup: markup,
	})
	return capErr
}

func playStartLoadingAnimation(c *td.Client, chatID int64) {
	msg, err := SendHTML(c, chatID, "<blockquote>✨ <b>Tuning your audio space…</b></blockquote>", &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
	})
	if err != nil || msg == nil {
		return
	}

	time.Sleep(loadingFrameMs)
	_ = c.DeleteMessages(chatID, []int64{msg.Id}, &td.DeleteMessagesOpts{Revoke: true})
}

func startCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	if cb == nil {
		return nil
	}

	data := cb.DataString()
	botName, botUsername := botIdentity(c)

	switch data {
	case "start_about", "start_home":
		_ = cb.Answer(c, "Home", nil)
		userID, userName := callbackUserDisplay(c, cb.SenderUserId)
		return editStartCard(
			c,
			cb.ChatId,
			cb.MessageId,
			buildPrivateStartRichHTML(nextStartBanner(), botName, userID, userName),
			buildPrivateStartCaption(botName, userID, userName),
			startKeyboard(botUsername),
		)

	default:
		_ = cb.Answer(c, "", nil)
		return nil
	}
}

// startHandler handles the /start command.
func startHandler(c *td.Client, m *td.Message) error {
	chatID := m.ChatId
	if c != nil && c.Me() != nil && store.Instance != nil {
		if err := recordVoluntaryStart(c.Me().Id, m, store.Instance); err != nil {
			slog.Warn("[Directory] voluntary start observation unavailable")
		}
	}
	go storeChatToDB(chatID)
	if m.SenderID() > 0 && m.SenderID() != chatID {
		go storeChatToDB(m.SenderID())
	}

	if !ensureForceSub(c, m) {
		return td.EndGroups
	}

	botName, botUsername := botIdentity(c)
	banner := nextStartBanner()

	if m.IsPrivate() {
		payload := strings.TrimSpace(Args(m))
		if strings.EqualFold(payload, "help") {
			return sendHelpMainMenu(c, chatID)
		}
		if strings.EqualFold(payload, "wordgrid_rules") {
			return sendWordGridRulesDM(c, chatID)
		}
		if strings.HasPrefix(payload, "mafia_join_") {
			return handleMafiaDeepLinkJoin(c, m, payload)
		}
		if strings.HasPrefix(payload, "verify_") {
			return handleVerifyDeepLink(c, m, payload)
		}

		userID := m.SenderID()
		if userID == 0 {
			userID = chatID
		}
		userName := html.EscapeString(firstName(c, m))
		if userName == "" {
			userName = "Listener"
		}

		playStartLoadingAnimation(c, chatID)

		return sendStartBannerMessage(
			c,
			chatID,
			banner,
			buildPrivateStartCaption(botName, userID, userName),
			buildPrivateStartRichHTML(banner, botName, userID, userName),
			startKeyboard(botUsername),
		)
	}

	uptime := getFormattedDuration(time.Since(startTime))
	return finishCommand(func() error {
		return sendStartBannerMessage(c, chatID, banner, buildGroupStartCaption(botName, uptime),
			buildGroupStartRichHTML(banner, botName, uptime), groupStartKeyboard(botUsername))
	}, func() { deleteCmd(c, m) })
}
