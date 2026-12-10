/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"html"
	"strconv"
	"strings"

	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"

	td "github.com/AshokShau/gotdbot"
)

func sendSeekCard(c *td.Client, chatID int64, text string) error {
	_, err := c.SendMessage(chatID, text, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           closeOnlyKeyboard(),
	})
	return err
}

func parseSeekTimestamp(raw string) (int32, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}

	var total int32
	for _, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 {
			return 0, false
		}
		total = total*60 + int32(v)
	}
	return total, true
}

// seekHandler handles the /seek command.
func seekHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}
	chatID := m.ChatId

	if !room.ChatCache.IsActive(chatID) {
		return sendSeekCard(
			c,
			chatID,
			"▸ <b>ɴᴏ ᴀᴄᴛɪᴠᴇ sᴛʀᴇᴀᴍ</b>\n\n<blockquote>Nothing is currently playing in this room to seek.</blockquote>",
		)
	}

	playingSong := room.ChatCache.GetPlayingTrack(chatID)
	if playingSong == nil {
		return sendSeekCard(
			c,
			chatID,
			"▸ <b>ɴᴏ ᴀᴄᴛɪᴠᴇ sᴛʀᴇᴀᴍ</b>\n\n<blockquote>Nothing is currently playing in this room to seek.</blockquote>",
		)
	}

	args := strings.TrimSpace(Args(m))
	usageCard := "⏩ <b>sᴇᴇᴋ ᴄᴏɴᴛʀᴏʟ</b>\n\n" +
		"<blockquote>Jump to a timestamp or skip forward in the current track.\n\n" +
		"• <code>/seek 1:15</code>\n" +
		"• <code>/seek 45</code></blockquote>"

	if args == "" {
		return sendSeekCard(c, chatID, usageCard)
	}

	var toSeek int32
	if strings.Contains(args, ":") {
		ts, ok := parseSeekTimestamp(args)
		if !ok {
			return sendSeekCard(c, chatID, usageCard)
		}
		toSeek = ts
	} else {
		seekTime, err := strconv.Atoi(args)
		if err != nil {
			return sendSeekCard(c, chatID, usageCard)
		}
		if seekTime < 10 {
			return sendSeekCard(
				c,
				chatID,
				"⚠ <b>ᴍɪɴɪᴍᴜᴍ sᴇᴇᴋ sᴛᴇᴘ</b>\n\n<blockquote>Relative seek offset must be at least <code>10</code> seconds, or use <code>/seek 1:15</code> for a timestamp.</blockquote>",
			)
		}

		currDurInt, err := web.Manager.PlayedTime(c, chatID)
		if err != nil {
			return sendSeekCard(
				c,
				chatID,
				"⚠ <b>ᴛɪᴍᴇsᴛᴀᴍᴘ ᴜɴᴀᴠᴀɪʟᴀʙʟᴇ</b>\n\n<blockquote>Unable to read the current playback timestamp.</blockquote>",
			)
		}
		toSeek = int32(currDurInt) + int32(seekTime)
	}

	if playingSong.Duration > 0 && toSeek >= playingSong.Duration {
		return sendSeekCard(
			c,
			chatID,
			fmt.Sprintf(
				"⚠ <b>ᴏᴜᴛ ᴏꜰ ʀᴀɴɢᴇ</b>\n\n<blockquote>Cannot seek past track end (<code>%s</code>).</blockquote>",
				utils.SecToMin(playingSong.Duration),
			),
		)
	}

	if _, err := web.Manager.SeekRoom(c, chatID, float64(toSeek)); err != nil {
		return sendSeekCard(
			c,
			chatID,
			"⚠ <b>sᴇᴇᴋ ꜰᴀɪʟᴇᴅ</b>\n\n<blockquote>Unable to seek right now. Try again shortly.</blockquote>",
		)
	}

	title := html.EscapeString(truncate(playingSong.Name, 54))
	if strings.TrimSpace(playingSong.URL) != "" {
		title = fmt.Sprintf("<a href=\"%s\">%s</a>", html.EscapeString(playingSong.URL), title)
	}
	totalTag := "LIVE"
	if playingSong.Duration > 0 {
		totalTag = utils.SecToMin(playingSong.Duration)
	}
	callerMention := formatUserMention(m.SenderID(), firstName(c, m))

	return sendSeekCard(
		c,
		chatID,
		fmt.Sprintf(
			"⏩ <b>sᴛʀᴇᴀᴍ sᴇᴇᴋᴇᴅ</b>\n\n"+
				"<blockquote>✦ <b>ᴛɪᴛʟᴇ :-</b> %s\n"+
				"✦ <b>ᴛɪᴍᴇsᴛᴀᴍᴘ :-</b> <code>%s / %s</code>\n"+
				"✦ <b>sᴇᴇᴋᴇᴅ ʙʏ :-</b> %s</blockquote>",
			title,
			utils.SecToMin(toSeek),
			totalTag,
			callerMention,
		),
	)
}
