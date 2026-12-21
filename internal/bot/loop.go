/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"github.com/codera1ex/crispy-music/internal/room"
	"html"
	"strconv"

	td "github.com/AshokShau/gotdbot"
)

func loopHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	chatID := m.ChatId

	if !room.ChatCache.IsActive(chatID) {
		_, err := ReplyHTML(m, c, "▸ <b>Room Idle</b> · Nothing is playing right now.", replyOpts)
		return err
	}

	args := Args(m)
	if args == "" {
		_, err := ReplyHTML(m, c, "🔁 <b>Loop Control</b>\n────────────────────\n<b>Usage:</b> <code>/loop &lt;0-10&gt;</code>\n<code>0</code> disables repeat · <code>1–10</code> sets repeats", replyOpts)
		return err
	}

	argsInt, err := strconv.Atoi(args)
	if err != nil {
		_, _ = ReplyHTML(m, c, "✕ Enter a valid number between <code>0</code> and <code>10</code>.", replyOpts)
		return nil
	}

	if argsInt < 0 || argsInt > 10 {
		_, err = ReplyHTML(m, c, "⚠ Loop count must be between <code>0</code> and <code>10</code>.", replyOpts)
		return err
	}

	room.ChatCache.SetLoopCount(chatID, argsInt)

	badge := fmt.Sprintf("×%d", argsInt)
	if argsInt == 0 {
		badge = "ᴏꜰꜰ"
	}

	sendActionFeedback(c, chatID, m.SenderID(), firstName(c, m), fmt.Sprintf("🔁 <b>ʟᴏᴏᴘ sᴇᴛ ᴛᴏ %s</b>", html.EscapeString(badge)))
	return nil
}
