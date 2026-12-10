/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/utils"
	"fmt"
	"html"
	"runtime"
	"time"

	td "github.com/AshokShau/gotdbot"
)

// pingHandler handles the /ping command.
func pingHandler(c *td.Client, m *td.Message) error {
	deleteCmd(c, m)

	start := time.Now()

	msg, err := m.ReplyText(c, "⏳ <b>Checking latency…</b>", replyOpts)
	if err != nil {
		return err
	}

	latency := time.Since(start).Milliseconds()
	uptime := getFormattedDuration(time.Since(startTime))

	response := fmt.Sprintf(
		"◈ <b>Crispy Music · Diagnostics</b>\n"+
			"────────────────────\n"+
			"⚡ <b>Latency</b> · <code>%d ms</code>\n"+
			"⏱ <b>Uptime</b> · <code>%s</code>\n"+
			"⚙ <b>Goroutines</b> · <code>%d</code>",
		latency, uptime, runtime.NumGoroutine(),
	)

	_, err = msg.EditText(c, response, &td.EditMessageTextOpts{ParseMode: "HTML"})
	return err
}

// startKeyboard builds the minimal inline keyboard for /start without repo/source links.
func startKeyboard(botUsername string) *td.ReplyMarkupInlineKeyboard {
	cmdBtn := utils.HelpBtn
	cmdBtn.Text = "📖 Commands"

	if botUsername == "" {
		return &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{{cmdBtn}},
		}
	}

	rows := [][]td.InlineKeyboardButton{
		{
			{
				Text:  "➕ Add to Group",
				Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s?startgroup=true", botUsername)},
				Style: td.ButtonStylePrimary{},
			},
		},
		{
			{
				Text:  "🎧 Open Player",
				Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s/web", botUsername)},
				Style: td.ButtonStyleDefault{},
			},
			cmdBtn,
		},
	}
	return &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

// startHandler handles the /start command.
func startHandler(c *td.Client, m *td.Message) error {
	chatID := m.ChatId
	go storeChatToDB(chatID)

	var botName, botUsername string
	if me := c.Me(); me != nil {
		botName = html.EscapeString(me.FirstName)
		if me.Usernames != nil {
			botUsername = me.Usernames.EditableUsername
		}
	}
	if botName == "" {
		botName = "Crispy Music"
	}

	if m.IsPrivate() {
		userID := m.SenderID()
		if userID == 0 {
			userID = chatID
		}
		userName := html.EscapeString(firstName(c, m))
		if userName == "" {
			userName = "Listener"
		}

		imgPrefix := ""
		if config.StartImg != "" {
			imgPrefix = fmt.Sprintf("<img src=\"%s\"/>\n", html.EscapeString(config.StartImg))
		}

		response := imgPrefix + fmt.Sprintf(
			"<p>╭─── ✧ <b>%s</b> ✧ ───╮<br/>"+
				"│\u00a0 ʜᴇʏ, <a href=\"tg://user?id=%d\">%s</a><br/>"+
				"╰─────────────────╯</p>\n"+
				"<p>♪ <b>ʜɪɢʜ-ǫᴜᴀʟɪᴛʏ ɢʀᴏᴜᴘ ᴍᴜsɪᴄ</b><br/>"+
				"\u00a0 • ʟɪᴠᴇ ᴠᴏɪᴄᴇ &amp; sʏɴᴄᴇᴅ ᴍɪɴɪ ᴀᴘᴘ<br/>"+
				"\u00a0 • sᴍᴀʀᴛ ǫᴜᴇᴜᴇ &amp; ᴀᴜᴛᴏᴘʟᴀʏ<br/>"+
				"\u00a0 • ᴢᴇʀᴏ ᴀᴅs · ɪɴsᴛᴀɴᴛ ᴘʟᴀʏʙᴀᴄᴋ</p>\n"+
				"<p>╭─────────────────╮<br/>"+
				"│\u00a0 sᴛᴀʀᴛ ᴡɪᴛʜ <code>/play song</code><br/>"+
				"╰─────────────────╯</p>",
			botName,
			userID,
			userName,
		)

		richMessage := &td.InputRichMessage{
			Source: &td.RichMessageSourceHtml{
				Text: response,
			},
		}

		_, err := c.SendRichMessage(chatID, richMessage, &td.SendMessageOpts{
			ReplyMarkup: startKeyboard(botUsername),
		})

		return err
	}

	deleteCmd(c, m)

	uptime := getFormattedDuration(time.Since(startTime))
	htmlText := fmt.Sprintf(
		"<h3>🎵 %s · Online</h3>\n"+
			"<p>Synchronized music &amp; live voice rooms ready · <code>%s</code> uptime.</p>\n"+
			"<p><b>Quick Start:</b> Send <code>/play &lt;song&gt;</code> or open <code>/player</code></p>",
		botName,
		uptime,
	)

	var markup *td.ReplyMarkupInlineKeyboard
	if botUsername != "" {
		markup = &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{
				{
					{
						Text:  "🎧 Open Player",
						Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s/web?startapp=%d", botUsername, chatID)},
						Style: td.ButtonStylePrimary{},
					},
				},
			},
		}
	}

	richMessage := &td.InputRichMessage{
		Source: &td.RichMessageSourceHtml{
			Text: htmlText,
		},
	}

	_, err := m.ReplyRichMessage(c, richMessage, &td.SendMessageOpts{ReplyMarkup: markup})
	return err
}
