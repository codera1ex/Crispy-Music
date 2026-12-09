/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/room"
	"fmt"
	"time"

	"github.com/AshokShau/gotdbot"
)

const reloadCooldown = 2 * time.Minute

var reloadRateLimit = room.NewCache[time.Time](reloadCooldown)

func reloadAdminCacheHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if m.IsPrivate() {
		return gotdbot.EndGroups
	}

	now := time.Now()
	reloadKey := fmt.Sprintf("reload:%d", m.ChatId)

	if lastUsed, ok := reloadRateLimit.Get(reloadKey); ok {
		if elapsed := now.Sub(lastUsed); elapsed < reloadCooldown {
			remaining := int32((reloadCooldown - elapsed).Seconds())
			_, _ = m.ReplyText(c, fmt.Sprintf("⏳ <b>Cooldown Active</b> · Try again in <code>%s</code>.", secondsToMinutes(remaining)), replyOpts)
			return nil
		}
	}

	reloadRateLimit.Set(reloadKey, now)

	reply, err := m.ReplyText(c, "⏳ <b>Refreshing administrator cache…</b>", replyOpts)
	if err != nil {
		c.Logger.Warn(
			"Failed to send reloading message",
			"chat_id", m.ChatId,
			"error", err,
		)
		return gotdbot.EndGroups
	}

	room.ClearAdminCache(m.ChatId)

	admins, err := room.GetAdmins(c, m.ChatId, true)
	if err != nil {
		c.Logger.Warn(
			"Failed to reload administrator cache",
			"chat_id", m.ChatId,
			"error", err,
		)
		if reply.Id != 0 {
			_, _ = reply.EditText(c, "✕ <b>Refresh Failed</b> · Unable to reload administrator cache.", &gotdbot.EditMessageTextOpts{ParseMode: "HTML"})
		} else {
			_, _ = m.ReplyText(c, "✕ <b>Refresh Failed</b> · Unable to reload administrator cache.", replyOpts)
		}
		return gotdbot.EndGroups
	}

	c.Logger.Info("Reloaded administrator cache", "chat_id", m.ChatId, "count", len(admins))
	_, _ = reply.EditText(c, fmt.Sprintf("✓ <b>Admin Cache Refreshed</b> · <code>%d</code> admin(s) synced.", len(admins)), &gotdbot.EditMessageTextOpts{ParseMode: "HTML"})
	return gotdbot.EndGroups
}

func secondsToMinutes(secs int32) string {
	m := secs / 60
	s := secs % 60
	return fmt.Sprintf("%02d:%02d", m, s)
}
