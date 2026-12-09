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

	td "github.com/AshokShau/gotdbot"
)

func pauseHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	chatID := m.ChatId

	if !room.ChatCache.IsActive(chatID) {
		_, _ = m.ReplyText(c, "▸ <b>Room Idle</b> · Nothing is playing right now.", replyOpts)
		return nil
	}

	if _, err := web.Manager.Pause(c, chatID); err != nil {
		_, _ = m.ReplyText(c, "⚠ Unable to pause playback. Try again shortly.", replyOpts)
		return nil
	}

	markup := web.WebAppControlButtons("pause", c.Me().Usernames.EditableUsername, chatID)
	_, err := m.ReplyText(
		c,
		fmt.Sprintf("⏸ <b>Playback Paused</b> · <code>PAUSED</code>\n────────────────────\n👤 <b>Paused by</b> · %s", html.EscapeString(firstName(c, m))),
		&td.SendMessageOpts{ParseMode: "HTML", DisableWebPagePreview: true, ReplyMarkup: markup},
	)
	return err
}

func resumeHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	chatID := m.ChatId

	if !room.ChatCache.IsActive(chatID) {
		_, _ = m.ReplyText(c, "▸ <b>Room Idle</b> · Nothing is playing right now.", replyOpts)
		return nil
	}

	if _, err := web.Manager.Resume(c, chatID); err != nil {
		_, _ = m.ReplyText(c, "⚠ Unable to resume playback. Try again shortly.", replyOpts)
		return nil
	}

	markup := web.WebAppControlButtons("resume", c.Me().Usernames.EditableUsername, chatID)
	_, err := m.ReplyText(
		c,
		fmt.Sprintf("▶ <b>Playback Resumed</b> · <code>PLAYING</code>\n────────────────────\n👤 <b>Resumed by</b> · %s", html.EscapeString(firstName(c, m))),
		&td.SendMessageOpts{ParseMode: "HTML", DisableWebPagePreview: true, ReplyMarkup: markup},
	)
	return err
}
