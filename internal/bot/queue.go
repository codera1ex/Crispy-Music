/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	td "github.com/AshokShau/gotdbot"
)

// queueHandler displays the unified current playback queue with close button.
func queueHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	text, _ := buildQueueCard(c, m.ChatId)
	_, err := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           closeOnlyKeyboard(),
	})
	return err
}
