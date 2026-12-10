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
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"

	td "github.com/AshokShau/gotdbot"
)

const (
	ownerProfileURL = "https://t.me/pplitsme"
	bannersDir      = "internal/web/static/banners"
	loadingFrameMs  = 350 * time.Millisecond
)

var (
	startBannerMu   sync.Mutex
	lastStartBanner string
	bannerAnimOnce  sync.Once

	// defaultStartBanners holds fallback 16:9 landscape banner image/video URLs for /start.
	// You can also drop static images (.png, .jpg, .jpeg, .webp) into internal/web/static/banners/
	// to have them auto-animated into seamless 4s MP4 loops at startup, or set START_IMGS.
	defaultStartBanners = []string{
		// "https://example.com/landscape-1.jpg",
		// "https://example.com/landscape-2.jpg",
	}
)

func init() {
	ensureAnimatedBanners()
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

// ensureAnimatedBanners converts static images in bannersDir into smooth 4s looping
// *_anim.mp4 files via ffmpeg when available, falling back silently if ffmpeg is absent.
func ensureAnimatedBanners() {
	bannerAnimOnce.Do(func() {
		info, err := os.Stat(bannersDir)
		if err != nil || !info.IsDir() {
			return
		}

		ffmpegPath, err := exec.LookPath("ffmpeg")
		if err != nil {
			return
		}

		entries, err := os.ReadDir(bannersDir)
		if err != nil {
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

			tmpPath := filepath.Join(bannersDir, stem+"_anim.tmp.mp4")
			_ = os.Remove(tmpPath)

			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
			runErr := cmd.Run()
			cancel()

			if runErr != nil {
				_ = os.Remove(tmpPath)
				continue
			}

			if err := os.Rename(tmpPath, outPath); err != nil {
				_ = os.Remove(tmpPath)
			}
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
		if strings.HasSuffix(name, ".tmp.mp4") {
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

func loadStartBanners() []string {
	seen := make(map[string]bool)
	var banners []string
	add := func(candidate string) {
		trimmed := strings.TrimSpace(candidate)
		if trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			banners = append(banners, trimmed)
		}
	}

	if raw := strings.TrimSpace(os.Getenv("START_IMGS")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			add(part)
		}
	}

	for _, path := range scanBannerDir() {
		add(path)
	}

	for _, u := range defaultStartBanners {
		add(u)
	}

	if len(banners) == 0 {
		add(config.StartImg)
	}

	return banners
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
	if me := c.Me(); me != nil {
		botName = html.EscapeString(me.FirstName)
		if me.Usernames != nil {
			botUsername = me.Usernames.EditableUsername
		}
	}
	if botName == "" {
		botName = "Crispy Music"
	}
	return botName, botUsername
}

func supportURL() string {
	if u := strings.TrimSpace(config.SupportGroup); u != "" {
		return u
	}
	return ownerProfileURL
}

func supportButton() td.InlineKeyboardButton {
	return td.InlineKeyboardButton{
		Text:  "sᴜᴘᴘᴏʀᴛ",
		Type:  &td.InlineKeyboardButtonTypeUrl{Url: supportURL()},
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
					Text:  "ᴀᴅᴅ ᴍᴇ ɪɴ ɢʀᴏᴜᴘ",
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
	deleteCmd(c, m)

	start := time.Now()

	msg, err := m.ReplyText(c, "✦ ᴘɪɴɢɪɴɢ...", replyOpts)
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

	_, err = msg.EditText(c, response, &td.EditMessageTextOpts{
		ParseMode:   "HTML",
		ReplyMarkup: pingKeyboard(),
	})
	return err
}

// startKeyboard builds the emoji-free small-caps inline keyboard for PM /start.
func startKeyboard(botUsername string) *td.ReplyMarkupInlineKeyboard {
	helpBtn := td.InlineKeyboardButton{
		Text:  "ʜᴇʟᴘ",
		Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_all")},
		Style: td.ButtonStyleDefault{},
	}
	ownerBtn := td.InlineKeyboardButton{
		Text:  "ᴏᴡɴᴇʀ",
		Type:  &td.InlineKeyboardButtonTypeUrl{Url: ownerProfileURL},
		Style: td.ButtonStyleDefault{},
	}
	aboutBtn := td.InlineKeyboardButton{
		Text:  "ᴀʙᴏᴜᴛ",
		Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("start_about")},
		Style: td.ButtonStyleDefault{},
	}

	if botUsername == "" {
		return &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{
				{helpBtn},
				{ownerBtn, aboutBtn},
			},
		}
	}

	rows := [][]td.InlineKeyboardButton{
		{
			{
				Text:  "ᴀᴅᴅ ᴛᴏ ɢʀᴏᴜᴘ",
				Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s?startgroup=true", botUsername)},
				Style: td.ButtonStylePrimary{},
			},
		},
		{
			{
				Text:  "ᴏᴘᴇɴ ᴘʟᴀʏᴇʀ",
				Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s/web", botUsername)},
				Style: td.ButtonStyleDefault{},
			},
			helpBtn,
		},
		{
			ownerBtn,
			aboutBtn,
		},
	}
	return &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

func startAboutKeyboard() *td.ReplyMarkupInlineKeyboard {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text:  "ʙᴀᴄᴋ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("start_home")},
					Style: td.ButtonStylePrimary{},
				},
				{
					Text:  "ᴏᴡɴᴇʀ",
					Type:  &td.InlineKeyboardButtonTypeUrl{Url: ownerProfileURL},
					Style: td.ButtonStyleDefault{},
				},
			},
		},
	}
}

func buildPrivateStartCaption(botName string, userID int64, userName string) string {
	return fmt.Sprintf(
		"╭── ✦ ɪɴꜰᴏ ✦ ──╮\n"+
			"│ ʜᴇʏ :- <a href=\"tg://user?id=%d\">%s</a>\n"+
			"│ ɪ ᴀᴍ :- <b>%s</b>\n"+
			"╰────────────╯\n\n"+
			"✦ ʜᴅ ɢʀᴏᴜᴘ ᴀᴜᴅɪᴏ\n"+
			"✦ ʟɪᴠᴇ ᴠᴏɪᴄᴇ &amp; ᴍɪɴɪ ᴀᴘᴘ\n"+
			"✦ sᴍᴀʀᴛ ǫᴜᴇᴜᴇ &amp; ᴀᴜᴛᴏᴘʟᴀʏ\n"+
			"✦ ᴢᴇʀᴏ ᴀᴅs · ɴᴏ ʟᴀɢ\n"+
			"✦ ꜰᴀsᴛ ɪɴʟɪɴᴇ &amp; ᴘʟᴀʏʟɪsᴛs\n\n"+
			"╭────────────╮\n"+
			"│ ᴘᴏᴡᴇʀᴇᴅ ʙʏ :- <a href=\"%s\">𝙥𝙥𝙡 𝙞𝙩𝙨 𝙢𝙚</a>\n"+
			"╰────────────╯",
		userID,
		userName,
		botName,
		ownerProfileURL,
	)
}

func buildPrivateStartRichHTML(banner, botName string, userID int64, userName string) string {
	imgPrefix := ""
	if banner != "" {
		imgPrefix = fmt.Sprintf("<img src=\"%s\"/>\n", html.EscapeString(banner))
	}
	return imgPrefix + fmt.Sprintf(
		"<p>╭── ✦ ɪɴꜰᴏ ✦ ──╮<br/>"+
			"│ ʜᴇʏ :- <a href=\"tg://user?id=%d\">%s</a><br/>"+
			"│ ɪ ᴀᴍ :- <b>%s</b><br/>"+
			"╰────────────╯</p>\n"+
			"<p>✦ ʜᴅ ɢʀᴏᴜᴘ ᴀᴜᴅɪᴏ<br/>"+
			"✦ ʟɪᴠᴇ ᴠᴏɪᴄᴇ &amp; ᴍɪɴɪ ᴀᴘᴘ<br/>"+
			"✦ sᴍᴀʀᴛ ǫᴜᴇᴜᴇ &amp; ᴀᴜᴛᴏᴘʟᴀʏ<br/>"+
			"✦ ᴢᴇʀᴏ ᴀᴅs · ɴᴏ ʟᴀɢ<br/>"+
			"✦ ꜰᴀsᴛ ɪɴʟɪɴᴇ &amp; ᴘʟᴀʏʟɪsᴛs</p>\n"+
			"<p>╭────────────╮<br/>"+
			"│ ᴘᴏᴡᴇʀᴇᴅ ʙʏ :- <a href=\"%s\">𝙥𝙥𝙡 𝙞𝙩𝙨 𝙢𝙚</a><br/>"+
			"╰────────────╯</p>",
		userID,
		userName,
		botName,
		ownerProfileURL,
	)
}

func buildStartAboutCaption(botName string) string {
	return fmt.Sprintf(
		"╭── ✦ ᴀʙᴏᴜᴛ ✦ ──╮\n"+
			"│ <b>%s</b>\n"+
			"╰────────────╯\n\n"+
			"✦ ʜᴅ ɢʀᴏᴜᴘ ᴍᴜsɪᴄ &amp; ᴠᴏɪᴄᴇ\n"+
			"✦ sʏɴᴄᴇᴅ ᴍɪɴɪ ᴀᴘᴘ &amp; ǫᴜᴇᴜᴇ\n"+
			"✦ ꜰᴀsᴛ · ᴀᴅ-ꜰʀᴇᴇ ʟɪsᴛᴇɴɪɴɢ\n\n"+
			"╭────────────╮\n"+
			"│ ᴘᴏᴡᴇʀᴇᴅ ʙʏ :- <a href=\"%s\">𝙥𝙥𝙡 𝙞𝙩𝙨 𝙢𝙚</a>\n"+
			"╰────────────╯",
		botName,
		ownerProfileURL,
	)
}

func buildStartAboutRichHTML(botName string) string {
	return fmt.Sprintf(
		"<p>╭── ✦ ᴀʙᴏᴜᴛ ✦ ──╮<br/>"+
			"│ <b>%s</b><br/>"+
			"╰────────────╯</p>\n"+
			"<p>✦ ʜᴅ ɢʀᴏᴜᴘ ᴍᴜsɪᴄ &amp; ᴠᴏɪᴄᴇ<br/>"+
			"✦ sʏɴᴄᴇᴅ ᴍɪɴɪ ᴀᴘᴘ &amp; ǫᴜᴇᴜᴇ<br/>"+
			"✦ ꜰᴀsᴛ · ᴀᴅ-ꜰʀᴇᴇ ʟɪsᴛᴇɴɪɴɢ</p>\n"+
			"<p>╭────────────╮<br/>"+
			"│ ᴘᴏᴡᴇʀᴇᴅ ʙʏ :- <a href=\"%s\">𝙥𝙥𝙡 𝙞𝙩𝙨 𝙢𝙚</a><br/>"+
			"╰────────────╯</p>",
		botName,
		ownerProfileURL,
	)
}

func buildGroupStartCaption(botName, uptime string) string {
	return fmt.Sprintf(
		"╭─ ✦ ᴏɴʟɪɴᴇ ✦ ─╮\n"+
			"│ <b>%s</b> ɪs ᴀʟɪᴠᴇ\n"+
			"╰────────────╯\n\n"+
			"✦ ᴜᴘᴛɪᴍᴇ :- <code>%s</code>\n"+
			"✦ ʜᴅ ᴍᴜsɪᴄ &amp; ᴠᴏɪᴄᴇ ʀᴏᴏᴍs",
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
		"<p>╭─ ✦ ᴏɴʟɪɴᴇ ✦ ─╮<br/>"+
			"│ <b>%s</b> ɪs ᴀʟɪᴠᴇ<br/>"+
			"╰────────────╯</p>\n"+
			"<p>✦ ᴜᴘᴛɪᴍᴇ :- <code>%s</code><br/>"+
			"✦ ʜᴅ ᴍᴜsɪᴄ &amp; ᴠᴏɪᴄᴇ ʀᴏᴏᴍs</p>",
		botName,
		html.EscapeString(uptime),
	)
}

func sendStartBannerMessage(c *td.Client, chatID int64, banner, captionHTML, richHTML string, markup td.ReplyMarkup) error {
	if banner != "" && isAnimatedBanner(banner) {
		_, err := c.SendAnimation(chatID, bannerInputFile(banner), &td.SendAnimationOpts{
			Caption:     captionHTML,
			ParseMode:   "HTML",
			ReplyMarkup: markup,
		})
		return err
	}

	if banner != "" && !isRemoteBannerURL(banner) {
		_, err := c.SendPhoto(chatID, td.InputFileLocal{Path: banner}, &td.SendPhotoOpts{
			Caption:     captionHTML,
			ParseMode:   "HTML",
			ReplyMarkup: markup,
		})
		return err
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
	msg, err := c.SendMessage(chatID, "✦ ʟᴏᴀᴅɪɴɢ.", nil)
	if err != nil || msg == nil {
		return
	}

	for _, frame := range []string{"✦ ʟᴏᴀᴅɪɴɢ..", "✦ ʟᴏᴀᴅɪɴɢ..."} {
		time.Sleep(loadingFrameMs)
		_, _ = msg.EditText(c, frame, nil)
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
	case "start_about":
		_ = cb.Answer(c, "About", nil)
		return editStartCard(
			c,
			cb.ChatId,
			cb.MessageId,
			buildStartAboutRichHTML(botName),
			buildStartAboutCaption(botName),
			startAboutKeyboard(),
		)

	case "start_home":
		_ = cb.Answer(c, "Home", nil)
		userName := "Listener"
		if user, err := c.GetUser(cb.SenderUserId); err == nil && user != nil {
			if escaped := html.EscapeString(user.FirstName); escaped != "" {
				userName = escaped
			}
		}
		return editStartCard(
			c,
			cb.ChatId,
			cb.MessageId,
			buildPrivateStartRichHTML(nextStartBanner(), botName, cb.SenderUserId, userName),
			buildPrivateStartCaption(botName, cb.SenderUserId, userName),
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
	go storeChatToDB(chatID)

	botName, botUsername := botIdentity(c)
	banner := nextStartBanner()

	if m.IsPrivate() {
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

	deleteCmd(c, m)

	uptime := getFormattedDuration(time.Since(startTime))
	return sendStartBannerMessage(
		c,
		chatID,
		banner,
		buildGroupStartCaption(botName, uptime),
		buildGroupStartRichHTML(banner, botName, uptime),
		groupStartKeyboard(botUsername),
	)
}
