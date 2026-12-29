/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/web"

	td "github.com/AshokShau/gotdbot"
)

// stopHandler handles the /stop command.
func stopHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	chatID := m.ChatId

	feedback := "⏹ <b>sᴛʀᴇᴀᴍ sᴛᴏᴘᴘᴇᴅ</b>"
	if !web.StopPlayback(c, chatID) {
		feedback = "⚠ <b>Stop not confirmed. Playback cleanup pending.</b>"
	}
	sendActionFeedback(c, chatID, m.SenderID(), firstName(c, m), feedback)
	return nil
}
