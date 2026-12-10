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

	botName := html.EscapeString(c.Me().FirstName)
	if botName == "" {
		botName = "Crispy Music"
	}
	botUsername := ""
	if c.Me() != nil && c.Me().Usernames != nil {
		botUsername = c.Me().Usernames.EditableUsername
	}

	if m.IsPrivate() {
		if err := sendMenuWidget(c, m, "home"); err == nil {
			return nil
		} else {
			c.Logger.Warnf("start widget unavailable, using rich message: %v", err)
		}
		response := fmt.Sprintf(
			"<img src=\"%s\"/>\n"+
				"<h3>🎵 %s</h3>\n"+
				"<p>Stream synchronized music &amp; live voice rooms together in Telegram.</p>\n"+
				"<p><b>Quick Start:</b> Add me to a group &amp; send <code>/play &lt;song&gt;</code></p>",
			html.EscapeString(config.StartImg),
			botName,
		)

		richMessage := &td.InputRichMessage{
			Source: &td.RichMessageSourceHtml{
				Text: response,
			},
		}

		_, err := m.ReplyRichMessage(c, richMessage, &td.SendMessageOpts{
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
