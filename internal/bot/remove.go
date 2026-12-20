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
			"▸ <b>ɴᴏ ᴀᴄᴛɪᴠᴇ sᴛʀᴇᴀᴍ</b>\n\n<pre>Nothing is currently playing in this room.</pre>",
		)
	}

	queue := room.ChatCache.GetQueue(chatID)
	if len(queue) <= 1 {
		return sendRemoveCard(
			c,
			chatID,
			"▸ <b>ǫᴜᴇᴜᴇ ᴇᴍᴘᴛʏ</b>\n\n<pre>There are no upcoming queued tracks to remove.</pre>",
		)
	}

	args := strings.TrimSpace(Args(m))
	usageCard := "🗑 <b>ʀᴇᴍᴏᴠᴇ ꜰʀᴏᴍ ǫᴜᴇᴜᴇ</b>\n\n" +
		"<pre>Remove one or more upcoming tracks by queue position.\n" +
		"• /remove 1\n" +
		"• /remove 1-5\n" +
		"• /remove 1,3,5</pre>"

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
				"⚠ <b>ᴏᴜᴛ ᴏꜰ ʀᴀɴɢᴇ</b>\n\n<pre>Valid queue positions are between 1 and %d.</pre>",
				len(queue)-1,
			),
		)
	}

	sort.Slice(sortedTracks, func(i, j int) bool {
		return sortedTracks[i] > sortedTracks[j]
	})

	var removedTitles []string
	var removedPositions []int
	for _, t := range sortedTracks {
		if queue[t] != nil && queue[t].TrackID != "" && room.ChatCache.RemoveTrackIfID(chatID, t, queue[t].TrackID) {
			removedTitles = append(removedTitles, queue[t].Name)
			removedPositions = append(removedPositions, t)
		}
	}
	if len(removedTitles) == 0 {
		return sendRemoveCard(c, chatID, "⚠ <b>Queue changed</b> · Refresh the queue and try again.")
	}
	sortedTracks = removedPositions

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
					"<pre>✦ ᴛɪᴛʟᴇ :- %s\n"+
					"✦ ᴘᴏsɪᴛɪᴏɴ :- #%d\n"+
					"✦ ʀᴇᴍᴏᴠᴇᴅ ʙʏ :- %s</pre>",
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
				"<pre>✦ ᴛʀᴀᴄᴋs :- %s\n"+
				"✦ ᴄᴏᴜɴᴛ :- %d removed\n"+
				"✦ ʀᴇᴍᴏᴠᴇᴅ ʙʏ :- %s</pre>",
			firstTitle,
			len(sortedTracks),
			callerMention,
		),
	)
}
