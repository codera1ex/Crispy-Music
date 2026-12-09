/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"

	td "github.com/AshokShau/gotdbot"
)

// queueHandler displays the current playback queue with detailed information.
func queueHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	chatID := m.ChatId

	chat, err := c.GetChat(chatID)
	if err != nil {
		_, _ = m.ReplyText(c, "⚠ Unable to load chat info.", replyOpts)
		return nil
	}

	queue := room.ChatCache.GetQueue(chatID)
	if len(queue) == 0 {
		_, _ = m.ReplyText(c, "▸ <b>Queue Empty</b> · Add tracks with <code>/play</code>.", replyOpts)
		return nil
	}

	if !room.ChatCache.IsActive(chatID) {
		_, _ = m.ReplyText(c, "▸ <b>Room Idle</b> · Nothing is playing right now.", replyOpts)
		return nil
	}

	current := queue[0]
	playedTime, _ := web.Manager.PlayedTime(c, chatID)
	progress := "00:00"
	if playedTime > 0 && playedTime < math.MaxInt {
		progress = utils.SecToMin(int32(playedTime))
	}
	loopTag := "OFF"
	if current.Loop > 0 {
		loopTag = fmt.Sprintf("×%d", current.Loop)
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("▸ <b>Queue · %s</b>\n", html.EscapeString(chat.Title)))
	b.WriteString("────────────────────\n")
	b.WriteString(fmt.Sprintf("🎵 <b>Now Playing</b> · <code>%s</code>\n", html.EscapeString(truncate(current.Name, 45))))
	b.WriteString(fmt.Sprintf("⏱ <code>%s / %s</code>  ·  🔁 <code>%s</code>\n", progress, utils.SecToMin(current.Duration), loopTag))
	b.WriteString(fmt.Sprintf("👤 <b>Requested by</b> · %s\n", html.EscapeString(current.User)))

	if len(queue) > 1 {
		b.WriteString(fmt.Sprintf("\n<b>Up Next</b> · <code>%d</code>\n", len(queue)-1))

		for i, song := range queue[1:] {
			if i >= 14 {
				break
			}
			b.WriteString("<b>")
			b.WriteString(strconv.Itoa(i + 1))
			b.WriteString(".</b> ")
			b.WriteString(html.EscapeString(truncate(song.Name, 45)))
			b.WriteString(" · <code>")
			b.WriteString(utils.SecToMin(song.Duration))
			b.WriteString("</code>\n")
		}

		if len(queue) > 15 {
			b.WriteString(fmt.Sprintf("<i>…and %d more tracks</i>\n", len(queue)-15))
		}
	}

	b.WriteString(fmt.Sprintf("\n📦 <b>Total</b> · <code>%d</code> track(s)", len(queue)))

	text := b.String()
	if len(text) > 4096 {
		text = fmt.Sprintf(
			"▸ <b>Queue · %s</b>\n────────────────────\n🎵 <code>%s</code>\n⏱ <code>%s / %s</code> · 📦 <code>%d</code> track(s)",
			html.EscapeString(chat.Title),
			html.EscapeString(truncate(current.Name, 45)),
			progress,
			utils.SecToMin(current.Duration),
			len(queue),
		)
	}

	_, err = m.ReplyText(c, text, replyOpts)
	return err
}
