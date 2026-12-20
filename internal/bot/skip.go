/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/web"

	td "github.com/AshokShau/gotdbot"
)

// skipHandler handles the /skip command.
func skipHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	chatID := m.ChatId

	if !room.ChatCache.IsActive(chatID) && !web.IsRoomPlaybackActiveOrTransitioning(chatID) {
		_, _ = m.ReplyText(c, "▸ <b>Room Idle</b> · Nothing is playing right now.", replyOpts)
		return nil
	}

	clearNowPlayingMessageID(chatID, 0)
	sendActionFeedback(c, chatID, m.SenderID(), firstName(c, m), "⏭ <b>ᴛʀᴀᴄᴋ sᴋɪᴘᴘᴇᴅ</b>")
	return web.PlayNext(c, chatID)
}
