/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"context"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/room"

	"github.com/AshokShau/gotdbot"
)

const reloadCooldown = 2 * time.Minute

var reloadRateLimit = room.NewCache[time.Time](reloadCooldown)

func reloadAdminCacheHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if m.IsPrivate() {
		return gotdbot.EndGroups
	}

	deleteCmd(c, m)
	chatID := m.ChatId
	now := time.Now()
	reloadKey := fmt.Sprintf("reload:%d", chatID)

	if lastUsed, ok := reloadRateLimit.Get(reloadKey); ok {
		if elapsed := now.Sub(lastUsed); elapsed < reloadCooldown {
			remaining := int32((reloadCooldown - elapsed).Seconds())
			_, _ = c.SendMessage(
				chatID,
				fmt.Sprintf(
					"⏳ <b>ᴄᴏᴏʟᴅᴏᴡɴ ᴀᴄᴛɪᴠᴇ</b>\n\n<blockquote>Please wait <code>%s</code> before refreshing the admin cache again.</blockquote>",
					secondsToMinutes(remaining),
				),
				&gotdbot.SendMessageOpts{
					ParseMode:             "HTML",
					DisableWebPagePreview: true,
					ReplyMarkup:           closeOnlyKeyboard(),
				},
			)
			return nil
		}
	}

	reloadRateLimit.Set(reloadKey, now)

	reply, err := c.SendMessage(
		chatID,
		"⏳ <b>ʀᴇꜰʀᴇsʜɪɴɢ ᴀᴅᴍɪɴ ᴄᴀᴄʜᴇ…</b>\n\n<blockquote>Syncing group administrator permissions…</blockquote>",
		&gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
		},
	)
	if err != nil {
		c.Logger.Warn("Failed to send reloading message", "chat_id", chatID, "error", err)
		return gotdbot.EndGroups
	}

	room.ClearAdminCache(chatID)

	admins, err := room.GetAdmins(c, chatID, true)
	if err != nil {
		c.Logger.Warn("Failed to reload administrator cache", "chat_id", chatID, "error", err)
		failText := "✕ <b>ʀᴇꜰʀᴇsʜ ꜰᴀɪʟᴇᴅ</b>\n\n<blockquote>Unable to reload the group administrator cache right now.</blockquote>"
		if reply != nil && reply.Id != 0 {
			_, _ = reply.EditText(c, failText, &gotdbot.EditMessageTextOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           closeOnlyKeyboard(),
			})
		} else {
			_, _ = c.SendMessage(chatID, failText, &gotdbot.SendMessageOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           closeOnlyKeyboard(),
			})
		}
		return gotdbot.EndGroups
	}

	groupName := fmt.Sprintf("<code>%d</code>", chatID)
	if chat, chatErr := c.GetChat(chatID); chatErr == nil && chat != nil && strings.TrimSpace(chat.Title) != "" {
		groupName = html.EscapeString(chat.Title)
	}

	callerMention := formatUserMention(m.SenderID(), firstName(c, m))

	recheckCtx, cancelRecheck := context.WithTimeout(context.Background(), 10*time.Second)
	recheckReport := assistant.DefaultPool().RecheckGroup(recheckCtx, chatID)
	cancelRecheck()

	assistantLine := ""
	if recheckReport.Checked > 0 || assistant.DefaultPool().HasAssistants() {
		assistantLine = fmt.Sprintf("\n✦ <b>ᴀssɪsᴛᴀɴᴛs :-</b> <code>%d available · %d cleared · %d restricted</code>", recheckReport.Available, recheckReport.Cleared, recheckReport.StillRestricted)
	}

	c.Logger.Info("Reloaded administrator cache", "chat_id", chatID, "count", len(admins), "assistants_cleared", recheckReport.Cleared)
	successText := fmt.Sprintf(
		"✓ <b>ᴀᴅᴍɪɴ ᴄᴀᴄʜᴇ ʀᴇꜰʀᴇsʜᴇᴅ</b>\n\n"+
			"<blockquote>✦ <b>ɢʀᴏᴜᴘ :-</b> %s\n"+
			"✦ <b>ᴀᴅᴍɪɴs sʏɴᴄᴇᴅ :-</b> <code>%d</code>\n"+
			"✦ <b>ᴛʀɪɢɢᴇʀᴇᴅ ʙʏ :-</b> %s%s</blockquote>",
		groupName,
		len(admins),
		callerMention,
		assistantLine,
	)

	_, _ = reply.EditText(c, successText, &gotdbot.EditMessageTextOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           closeOnlyKeyboard(),
	})
	return gotdbot.EndGroups
}

func secondsToMinutes(secs int32) string {
	m := secs / 60
	s := secs % 60
	return fmt.Sprintf("%02d:%02d", m, s)
}
