/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"html"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"

	td "github.com/AshokShau/gotdbot"
)

const (
	ownerProfileURL = "https://t.me/pplitsme"
	loadingFrameMs  = 350 * time.Millisecond
)

var (
	startBannerMu   sync.Mutex
	lastStartBanner string

	// defaultStartBanners holds fallback 16:9 landscape banner image URLs for /start.
	// Paste your 16:9 landscape aesthetic image URLs below, or set the START_IMGS
	// environment variable to a comma-separated list of URLs.
	defaultStartBanners = []string{
		// "https://example.com/landscape-1.jpg",
		// "https://example.com/landscape-2.jpg",
	}
)

func loadStartBanners() []string {
	var banners []string
	if raw := strings.TrimSpace(os.Getenv("START_IMGS")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if u := strings.TrimSpace(part); u != "" {
				banners = append(banners, u)
			}
		}
	}
	if len(banners) == 0 {
		for _, u := range defaultStartBanners {
			if trimmed := strings.TrimSpace(u); trimmed != "" {
				banners = append(banners, trimmed)
			}
		}
	}
	if len(banners) == 0 {
		if fallback := strings.TrimSpace(config.StartImg); fallback != "" {
			banners = append(banners, fallback)
		}
	}
	return banners
}

// nextStartBanner selects a landscape banner URL without repeating consecutive draws.
func nextStartBanner() string {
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

func bannerImgTag() string {
	banner := nextStartBanner()
	if banner == "" {
		return ""
	}
	return fmt.Sprintf("<img src=\"%s\"/>\n", html.EscapeString(banner))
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
		"╭─── ✦ ᴘɪɴɢ ᴘᴏɴɢ ✦ ───╮\n"+
			"│  ʟᴀᴛᴇɴᴄʏ :- <code>%dms</code>\n"+
			"╰──────────────────╯\n\n"+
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

func buildPrivateStartHTML(botName string, userID int64, userName string) string {
	return bannerImgTag() + fmt.Sprintf(
		"<p>╭─── ✦ ɪɴꜰᴏʀᴍᴀᴛɪᴏɴ ✦ ───╮<br/>"+
			"│\u00a0 ʜᴇʏ :- <a href=\"tg://user?id=%d\">%s</a><br/>"+
			"│\u00a0 ɪ ᴀᴍ :- <b>%s</b><br/>"+
			"╰───────────────────╯</p>\n"+
			"<p>✦ ᴄʀʏsᴛᴀʟ-ᴄʟᴇᴀʀ ʜᴅ ɢʀᴏᴜᴘ ᴀᴜᴅɪᴏ<br/>"+
			"✦ ʟɪᴠᴇ ᴠᴏɪᴄᴇ &amp; sʏɴᴄᴇᴅ ᴍɪɴɪ ᴀᴘᴘ<br/>"+
			"✦ sᴍᴀʀᴛ ǫᴜᴇᴜᴇ &amp; ɴᴏɴ-sᴛᴏᴘ ᴀᴜᴛᴏᴘʟᴀʏ<br/>"+
			"✦ ᴢᴇʀᴏ ᴀᴅs · ʟᴀɢ-ꜰʀᴇᴇ sᴛʀᴇᴀᴍɪɴɢ<br/>"+
			"✦ ꜰᴀsᴛ ɪɴʟɪɴᴇ sᴇᴀʀᴄʜ &amp; ᴘʟᴀʏʟɪsᴛs</p>\n"+
			"<p>╭───────────────────╮<br/>"+
			"│\u00a0 ᴘᴏᴡᴇʀᴇᴅ ʙʏ :- <a href=\"%s\">ᴘᴘʟɪᴛsᴍᴇ</a><br/>"+
			"╰───────────────────╯</p>",
		userID,
		userName,
		botName,
		ownerProfileURL,
	)
}

func buildStartAboutHTML(botName string) string {
	return fmt.Sprintf(
		"<p>╭─── ✦ ᴀʙᴏᴜᴛ ✦ ───╮<br/>"+
			"│\u00a0 <b>%s</b><br/>"+
			"╰───────────────╯</p>\n"+
			"<p>✦ ʜɪɢʜ-ǫᴜᴀʟɪᴛʏ ɢʀᴏᴜᴘ ᴍᴜsɪᴄ &amp; ʟɪᴠᴇ ᴠᴏɪᴄᴇ ʙᴏᴛ<br/>"+
			"✦ sʏɴᴄᴇᴅ ᴍɪɴɪ ᴀᴘᴘ · sᴍᴀʀᴛ ǫᴜᴇᴜᴇ · ᴀᴜᴛᴏᴘʟᴀʏ<br/>"+
			"✦ ʙᴜɪʟᴛ ꜰᴏʀ ꜰᴀsᴛ, ᴀᴅ-ꜰʀᴇᴇ ʟɪsᴛᴇɴɪɴɢ</p>\n"+
			"<p>╭───────────────╮<br/>"+
			"│\u00a0 ᴘᴏᴡᴇʀᴇᴅ ʙʏ :- <a href=\"%s\">ᴘᴘʟɪᴛsᴍᴇ</a><br/>"+
			"╰───────────────╯</p>",
		botName,
		ownerProfileURL,
	)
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
		richMessage := &td.InputRichMessage{
			Source: &td.RichMessageSourceHtml{
				Text: buildStartAboutHTML(botName),
			},
		}
		_, err := c.EditMessageTextContent(cb.ChatId, &td.InputMessageRichMessage{Message: richMessage}, cb.MessageId, &td.EditMessageTextContentOpts{
			ReplyMarkup: startAboutKeyboard(),
		})
		return err

	case "start_home":
		_ = cb.Answer(c, "Home", nil)
		userName := "Listener"
		if user, err := c.GetUser(cb.SenderUserId); err == nil && user != nil {
			if escaped := html.EscapeString(user.FirstName); escaped != "" {
				userName = escaped
			}
		}
		richMessage := &td.InputRichMessage{
			Source: &td.RichMessageSourceHtml{
				Text: buildPrivateStartHTML(botName, cb.SenderUserId, userName),
			},
		}
		_, err := c.EditMessageTextContent(cb.ChatId, &td.InputMessageRichMessage{Message: richMessage}, cb.MessageId, &td.EditMessageTextContentOpts{
			ReplyMarkup: startKeyboard(botUsername),
		})
		return err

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

		richMessage := &td.InputRichMessage{
			Source: &td.RichMessageSourceHtml{
				Text: buildPrivateStartHTML(botName, userID, userName),
			},
		}

		_, err := c.SendRichMessage(chatID, richMessage, &td.SendMessageOpts{
			ReplyMarkup: startKeyboard(botUsername),
		})

		return err
	}

	deleteCmd(c, m)

	uptime := getFormattedDuration(time.Since(startTime))
	htmlText := bannerImgTag() + fmt.Sprintf(
		"<p>╭─── ✦ ᴏɴʟɪɴᴇ ✦ ───╮<br/>"+
			"│\u00a0 <b>%s</b> ɪs ᴀʟɪᴠᴇ<br/>"+
			"╰────────────────╯</p>\n"+
			"<p>✦ ᴜᴘᴛɪᴍᴇ :- <code>%s</code><br/>"+
			"✦ ʀᴇᴀᴅʏ ꜰᴏʀ ʜᴅ ᴍᴜsɪᴄ &amp; ʟɪᴠᴇ ᴠᴏɪᴄᴇ ʀᴏᴏᴍs</p>",
		botName,
		html.EscapeString(uptime),
	)

	richMessage := &td.InputRichMessage{
		Source: &td.RichMessageSourceHtml{
			Text: htmlText,
		},
	}

	_, err := c.SendRichMessage(chatID, richMessage, &td.SendMessageOpts{ReplyMarkup: groupStartKeyboard(botUsername)})
	return err
}
