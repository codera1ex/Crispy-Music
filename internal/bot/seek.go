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
			"▸ <b>ɴᴏ ᴀᴄᴛɪᴠᴇ sᴛʀᴇᴀᴍ</b>\n\n<pre>Nothing is currently playing in this room to seek.</pre>",
		)
	}

	playingSong := room.ChatCache.GetPlayingTrack(chatID)
	if playingSong == nil {
		return sendSeekCard(
			c,
			chatID,
			"▸ <b>ɴᴏ ᴀᴄᴛɪᴠᴇ sᴛʀᴇᴀᴍ</b>\n\n<pre>Nothing is currently playing in this room to seek.</pre>",
		)
	}

	args := strings.TrimSpace(Args(m))
	usageCard := "⏩ <b>sᴇᴇᴋ ᴄᴏɴᴛʀᴏʟ</b>\n\n" +
		"<pre>Jump to a timestamp or skip forward in the current track.\n" +
		"• /seek 1:15\n" +
		"• /seek 45</pre>"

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
				"⚠ <b>ᴍɪɴɪᴍᴜᴍ sᴇᴇᴋ sᴛᴇᴘ</b>\n\n<pre>Relative seek offset must be at least 10 seconds, or use /seek 1:15 for a timestamp.</pre>",
			)
		}

		currDurInt, err := web.Manager.PlayedTime(c, chatID)
		if err != nil {
			return sendSeekCard(
				c,
				chatID,
				"⚠ <b>ᴛɪᴍᴇsᴛᴀᴍᴘ ᴜɴᴀᴠᴀɪʟᴀʙʟᴇ</b>\n\n<pre>Unable to read the current playback timestamp.</pre>",
			)
		}
		toSeek = int32(currDurInt) + int32(seekTime)
	}

	if playingSong.Duration > 0 && toSeek >= playingSong.Duration {
		return sendSeekCard(
			c,
			chatID,
			fmt.Sprintf(
				"⚠ <b>ᴏᴜᴛ ᴏꜰ ʀᴀɴɢᴇ</b>\n\n<pre>Cannot seek past track end (%s).</pre>",
				utils.SecToMin(playingSong.Duration),
			),
		)
	}

	if _, err := web.Manager.SeekRoom(c, chatID, float64(toSeek)); err != nil {
		return sendSeekCard(
			c,
			chatID,
			"⚠ <b>sᴇᴇᴋ ꜰᴀɪʟᴇᴅ</b>\n\n<pre>Unable to seek right now. Try again shortly.</pre>",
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
				"<pre>✦ ᴛɪᴛʟᴇ :- %s\n"+
				"✦ ᴛɪᴍᴇsᴛᴀᴍᴘ :- %s / %s\n"+
				"✦ sᴇᴇᴋᴇᴅ ʙʏ :- %s</pre>",
			title,
			utils.SecToMin(toSeek),
			totalTag,
			callerMention,
		),
	)
}
