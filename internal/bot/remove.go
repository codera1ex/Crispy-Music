/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"html"
	"sort"
	"strconv"
	"strings"

	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/web"

	td "github.com/AshokShau/gotdbot"
)

func sendRemoveCard(c *td.Client, chatID int64, text string) error {
	_, err := c.SendMessage(chatID, text, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           closeOnlyKeyboard(),
	})
	return err
}

// removeHandler handles the /remove command.
func removeHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	chatID := m.ChatId

	if !room.ChatCache.IsActive(chatID) {
		return sendRemoveCard(
			c,
			chatID,
			"▸ <b>ɴᴏ ᴀᴄᴛɪᴠᴇ sᴛʀᴇᴀᴍ</b>\n\n<blockquote>Nothing is currently playing in this room.</blockquote>",
		)
	}

	queue := room.ChatCache.GetQueue(chatID)
	if len(queue) <= 1 {
		return sendRemoveCard(
			c,
			chatID,
			"▸ <b>ǫᴜᴇᴜᴇ ᴇᴍᴘᴛʏ</b>\n\n<blockquote>There are no upcoming queued tracks to remove.</blockquote>",
		)
	}

	args := strings.TrimSpace(Args(m))
	usageCard := "🗑 <b>ʀᴇᴍᴏᴠᴇ ꜰʀᴏᴍ ǫᴜᴇᴜᴇ</b>\n\n" +
		"<blockquote>Remove one or more upcoming tracks by queue position.\n\n" +
		"• <code>/remove 1</code>\n" +
		"• <code>/remove 1-5</code>\n" +
		"• <code>/remove 1,3,5</code></blockquote>"

	if args == "" {
		return sendRemoveCard(c, chatID, usageCard)
	}

	var tracksToRemove []int
	for part := range strings.SplitSeq(args, ",") {
		part = strings.TrimSpace(part)
		if strings.Contains(part, "-") {
			rangeParts := strings.Split(part, "-")
			if len(rangeParts) != 2 {
				continue
			}
			start, err1 := strconv.Atoi(strings.TrimSpace(rangeParts[0]))
			end, err2 := strconv.Atoi(strings.TrimSpace(rangeParts[1]))
			if err1 == nil && err2 == nil {
				if start > end {
					start, end = end, start
				}
				if start < 1 {
					start = 1
				}
				if end >= len(queue) {
					end = len(queue) - 1
				}
				for i := start; i <= end; i++ {
					tracksToRemove = append(tracksToRemove, i)
				}
			}
		} else {
			if val, err := strconv.Atoi(part); err == nil {
				tracksToRemove = append(tracksToRemove, val)
			}
		}
	}

	if len(tracksToRemove) == 0 {
		return sendRemoveCard(c, chatID, usageCard)
	}

	uniqueTracks := make(map[int]bool)
	var sortedTracks []int
	for _, t := range tracksToRemove {
		if t > 0 && t < len(queue) && !uniqueTracks[t] {
			uniqueTracks[t] = true
			sortedTracks = append(sortedTracks, t)
		}
	}

	if len(sortedTracks) == 0 {
		return sendRemoveCard(
			c,
			chatID,
			fmt.Sprintf(
				"⚠ <b>ᴏᴜᴛ ᴏꜰ ʀᴀɴɢᴇ</b>\n\n<blockquote>Valid queue positions are between <code>1</code> and <code>%d</code>.</blockquote>",
				len(queue)-1,
			),
		)
	}

	sort.Slice(sortedTracks, func(i, j int) bool {
		return sortedTracks[i] > sortedTracks[j]
	})

	var removedTitles []string
	for _, t := range sortedTracks {
		if queue[t] != nil {
			removedTitles = append(removedTitles, queue[t].Name)
		}
		room.ChatCache.RemoveTrack(chatID, t)
	}

	web.HubInstance.BroadcastRoomState(c, chatID)
	callerMention := formatUserMention(m.SenderID(), firstName(c, m))

	if len(sortedTracks) == 1 {
		pos := sortedTracks[0]
		title := "Track"
		if len(removedTitles) > 0 && strings.TrimSpace(removedTitles[0]) != "" {
			title = html.EscapeString(truncate(removedTitles[0], 54))
		}
		return sendRemoveCard(
			c,
			chatID,
			fmt.Sprintf(
				"🗑 <b>ᴛʀᴀᴄᴋ ʀᴇᴍᴏᴠᴇᴅ</b>\n\n"+
					"<blockquote>✦ <b>ᴛɪᴛʟᴇ :-</b> %s\n"+
					"✦ <b>ᴘᴏsɪᴛɪᴏɴ :-</b> <code>#%d</code>\n"+
					"✦ <b>ʀᴇᴍᴏᴠᴇᴅ ʙʏ :-</b> %s</blockquote>",
				title,
				pos,
				callerMention,
			),
		)
	}

	firstTitle := "Multiple tracks"
	if len(removedTitles) > 0 && strings.TrimSpace(removedTitles[len(removedTitles)-1]) != "" {
		firstTitle = fmt.Sprintf("%s (+%d more)", html.EscapeString(truncate(removedTitles[len(removedTitles)-1], 44)), len(sortedTracks)-1)
	}
	return sendRemoveCard(
		c,
		chatID,
		fmt.Sprintf(
			"🗑 <b>ᴛʀᴀᴄᴋs ʀᴇᴍᴏᴠᴇᴅ</b>\n\n"+
				"<blockquote>✦ <b>ᴛʀᴀᴄᴋs :-</b> %s\n"+
				"✦ <b>ᴄᴏᴜɴᴛ :-</b> <code>%d</code> removed\n"+
				"✦ <b>ʀᴇᴍᴏᴠᴇᴅ ʙʏ :-</b> %s</blockquote>",
			firstTitle,
			len(sortedTracks),
			callerMention,
		),
	)
}
