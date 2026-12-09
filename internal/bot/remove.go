/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/web"
	"fmt"
	"html"
	"sort"
	"strconv"
	"strings"

	td "github.com/AshokShau/gotdbot"
)

// removeHandler handles the /remove command.
func removeHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	chatID := m.ChatId

	if !room.ChatCache.IsActive(chatID) {
		_, _ = m.ReplyText(c, "▸ <b>Room Idle</b> · Nothing is playing right now.", replyOpts)
		return nil
	}

	queue := room.ChatCache.GetQueue(chatID)
	if len(queue) == 0 {
		_, _ = m.ReplyText(c, "▸ <b>Queue Empty</b> · There are no tracks to remove.", replyOpts)
		return nil
	}

	args := Args(m)
	if args == "" {
		_, _ = m.ReplyText(c, "▸ <b>Remove from Queue</b>\n────────────────────\n<b>Usage:</b> <code>/remove &lt;index or range&gt;</code>\n• <code>/remove 1</code> · Single track\n• <code>/remove 1-5</code> · Range\n• <code>/remove 1,3,5</code> · List", replyOpts)
		return nil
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
					end = len(queue)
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
		_, _ = m.ReplyText(c, "Please provide a valid track number or range.", nil)
		return nil
	}

	uniqueTracks := make(map[int]bool)
	var sortedTracks []int
	for _, t := range tracksToRemove {
		if t > 0 && t <= len(queue) && !uniqueTracks[t] {
			uniqueTracks[t] = true
			sortedTracks = append(sortedTracks, t)
		}
	}

	if len(sortedTracks) == 0 {
		_, _ = m.ReplyText(c, "No valid tracks to remove.", nil)
		return nil
	}

	sort.Slice(sortedTracks, func(i, j int) bool {
		return sortedTracks[i] > sortedTracks[j]
	})

	for _, t := range sortedTracks {
		room.ChatCache.RemoveTrack(chatID, t)
	}

	web.HubInstance.BroadcastRoomState(c, chatID)

	var err error
	if len(sortedTracks) == 1 {
		_, err = m.ReplyText(c, fmt.Sprintf("🗑 <b>Removed Track</b> · <code>#%d</code>\n👤 <b>By</b> · %s", sortedTracks[0], html.EscapeString(firstName(c, m))), replyOpts)
	} else {
		_, err = m.ReplyText(c, fmt.Sprintf("🗑 <b>Removed Tracks</b> · <code>%d</code> items\n👤 <b>By</b> · %s", len(sortedTracks), html.EscapeString(firstName(c, m))), replyOpts)
	}

	return err
}
