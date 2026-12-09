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

// startHandler handles the /start command.
func startHandler(c *td.Client, m *td.Message) error {
	chatID := m.ChatId
	go storeChatToDB(chatID)

	if m.IsPrivate() {
		if err := sendMenuWidget(c, m, "home"); err == nil {
			return nil
		} else {
			c.Logger.Warnf("start widget unavailable, using rich message: %v", err)
		}
		botName := html.EscapeString(c.Me().FirstName)
		if botName == "" {
			botName = "Crispy Music"
		}
		response := fmt.Sprintf(
			"<img src=\"%s\"/>\n"+
				"<h3>Welcome, %s</h3>\n"+
				"<p><b>%s</b> delivers ultra-synchronized Web Player rooms and live voice chat right inside Telegram.</p>\n"+
				"<p><b>Sources:</b> <code>YouTube</code> · <code>Spotify</code> · <code>Apple Music</code> · <code>SoundCloud</code> · <code>Deezer</code></p>\n"+
				"<p>Add the bot to a group, send <code>/play</code>, and open the Mini App room. Use <code>/privacy</code> for data details.</p>",
			html.EscapeString(config.StartImg),
			html.EscapeString(firstName(c, m)),
			botName,
		)

		richMessage := &td.InputRichMessage{
			Source: &td.RichMessageSourceHtml{
				Text: response,
			},
		}

		_, err := m.ReplyRichMessage(c, richMessage, &td.SendMessageOpts{
			ReplyMarkup: utils.AddMeMarkup(c.Me().Usernames.EditableUsername),
		})

		return err
	}

	deleteCmd(c, m)

	uptime := getFormattedDuration(time.Since(startTime))
	botName := html.EscapeString(c.Me().FirstName)
	if botName == "" {
		botName = "Crispy Music"
	}
	htmlText := fmt.Sprintf(
		"<h3>◈ %s · Online</h3>\n"+
			"<p><b>Uptime:</b> <code>%s</code> · <b>Status:</b> <code>READY</code></p>\n"+
			"<p>Use <code>/play &lt;song or link&gt;</code> to start a track, or <code>/player</code> to launch the Mini App room.</p>\n"+
			"<p><tg-button type=\"url\" url=\"%s\">Updates</tg-button> <tg-button type=\"url\" url=\"%s\">Support</tg-button></p>",
		botName,
		uptime,
		html.EscapeString(config.SupportChannel),
		html.EscapeString(config.SupportGroup),
	)

	richMessage := &td.InputRichMessage{
		Source: &td.RichMessageSourceHtml{
			Text: htmlText,
		},
	}

	_, err := m.ReplyRichMessage(c, richMessage, nil)
	return err
}
