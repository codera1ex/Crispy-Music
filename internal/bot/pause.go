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

func pauseHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	chatID := m.ChatId

	if !room.ChatCache.IsActive(chatID) {
		_, _ = ReplyHTML(m, c, "▸ <b>Room Idle</b> · Nothing is playing right now.", replyOpts)
		return nil
	}

	if _, err := web.Manager.Pause(c, chatID); err != nil {
		_, _ = ReplyHTML(m, c, "⚠ Unable to pause playback. Try again shortly.", replyOpts)
		return nil
	}

	sendActionFeedback(c, chatID, m.SenderID(), firstName(c, m), "⏸ <b>sᴛʀᴇᴀᴍ ᴘᴀᴜsᴇᴅ</b>")
	return nil
}

func resumeHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	chatID := m.ChatId

	if !room.ChatCache.IsActive(chatID) {
		_, _ = ReplyHTML(m, c, "▸ <b>Room Idle</b> · Nothing is playing right now.", replyOpts)
		return nil
	}

	if _, err := web.Manager.Resume(c, chatID); err != nil {
		_, _ = ReplyHTML(m, c, "⚠ Unable to resume playback. Try again shortly.", replyOpts)
		return nil
	}

	sendActionFeedback(c, chatID, m.SenderID(), firstName(c, m), "▶️ <b>sᴛʀᴇᴀᴍ ʀᴇsᴜᴍᴇᴅ</b>")
	return nil
}
