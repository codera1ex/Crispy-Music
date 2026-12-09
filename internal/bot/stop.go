/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/web"
	"fmt"
	"html"

	td "github.com/AshokShau/gotdbot"
)

// stopHandler handles the /stop command.
func stopHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	chatID := m.ChatId

	web.StopPlayback(c, chatID)
	_, _ = m.ReplyText(
		c,
		fmt.Sprintf("⏹ <b>Session Ended</b> · <code>STOPPED</code>\n────────────────────\n👤 <b>Stopped by</b> · %s", html.EscapeString(firstName(c, m))),
		replyOpts,
	)
	return nil
}
