/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"strings"

	"github.com/codera1ex/crispy-music/internal/store"

	td "github.com/AshokShau/gotdbot"
)

func sendAuthCard(c *td.Client, chatID int64, text string) error {
	_, err := c.SendMessage(chatID, text, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           closeOnlyKeyboard(),
	})
	return err
}

func requireGroupAuthAdmin(c *td.Client, m *td.Message) bool {
	if m == nil || m.IsPrivate() {
		return false
	}

	deleteCmd(c, m)

	if isGroupHelpAdmin(c, m) {
		return true
	}

	_ = sendAuthCard(
		c,
		m.ChatId,
		"⛔ <b>ᴀᴅᴍɪɴs ᴏɴʟʏ</b>\n\n"+
			"<blockquote>Only group administrators or the bot owner can manage authorized DJs in this group.</blockquote>",
	)
	return false
}

func authListHandler(c *td.Client, m *td.Message) error {
	if !requireGroupAuthAdmin(c, m) {
		return td.EndGroups
	}

	authUsers := store.Instance.GetAuthUsers(m.ChatId)
	if len(authUsers) == 0 {
		return sendAuthCard(
			c,
			m.ChatId,
			"▸ <b>ᴀᴜᴛʜᴏʀɪᴢᴇᴅ ᴜsᴇʀs</b>\n\n"+
				"<blockquote>No authorized DJs have been added in this group yet.\n\n"+
				"Admins can authorize a member with <code>/auth</code> by reply, mention, or user ID.</blockquote>",
		)
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("✦ <b>ᴀᴜᴛʜᴏʀɪᴢᴇᴅ ᴜsᴇʀs</b> (<code>%d</code>)\n\n<blockquote>", len(authUsers)))
	for i, userID := range authUsers {
		if i > 0 {
			b.WriteString("\n")
		}
		name := resolveUserDisplayName(c, userID)
		b.WriteString(fmt.Sprintf("<b>%d.</b> %s (<code>%d</code>)", i+1, formatUserMention(userID, name), userID))
	}
	b.WriteString("</blockquote>")

	return sendAuthCard(c, m.ChatId, b.String())
}

func addAuthHandler(c *td.Client, m *td.Message) error {
	if !requireGroupAuthAdmin(c, m) {
		return td.EndGroups
	}

	userID, targetName, err := resolveTargetUser(c, m)
	if err != nil {
		return sendAuthCard(
			c,
			m.ChatId,
			"⚠ <b>ᴜɴᴀʙʟᴇ ᴛᴏ ʀᴇsᴏʟᴠᴇ ᴜsᴇʀ</b>\n\n"+
				"<blockquote>Reply to a user message, mention a member, or provide a user ID or @username.\n\n"+
				"• <code>/auth @username</code>\n"+
				"• <code>/auth 123456789</code></blockquote>",
		)
	}

	chatID := m.ChatId
	targetMention := formatUserMention(userID, targetName)
	adminMention := formatUserMention(m.SenderID(), firstName(c, m))

	if store.Instance.IsAuthUser(chatID, userID) {
		return sendAuthCard(
			c,
			chatID,
			fmt.Sprintf(
				"▸ <b>ᴀʟʀᴇᴀᴅʏ ᴀᴜᴛʜᴏʀɪᴢᴇᴅ</b>\n\n"+
					"<blockquote>✦ <b>ᴜsᴇʀ :-</b> %s\n\n"+
					"This user already has authorized DJ permissions in this group.</blockquote>",
				targetMention,
			),
		)
	}

	if err = store.Instance.AddAuthUser(chatID, userID); err != nil {
		c.Logger.Error("failed to add authorized user", "chat_id", chatID, "user_id", userID, "error", err)
		return sendAuthCard(
			c,
			chatID,
			"✕ <b>ᴀᴜᴛʜᴏʀɪᴢᴀᴛɪᴏɴ ꜰᴀɪʟᴇᴅ</b>\n\n<blockquote>Unable to save authorization right now. Please try again.</blockquote>",
		)
	}

	return sendAuthCard(
		c,
		chatID,
		fmt.Sprintf(
			"✓ <b>ᴜsᴇʀ ᴀᴜᴛʜᴏʀɪᴢᴇᴅ</b>\n\n"+
				"<blockquote>✦ <b>ᴜsᴇʀ :-</b> %s\n"+
				"✦ <b>ɢʀᴀɴᴛᴇᴅ ʙʏ :-</b> %s\n\n"+
				"This user can now use playback, skip, pause, and queue controls in this group.</blockquote>",
			targetMention,
			adminMention,
		),
	)
}

func removeAuthHandler(c *td.Client, m *td.Message) error {
	if !requireGroupAuthAdmin(c, m) {
		return td.EndGroups
	}

	userID, targetName, err := resolveTargetUser(c, m)
	if err != nil {
		return sendAuthCard(
			c,
			m.ChatId,
			"⚠ <b>ᴜɴᴀʙʟᴇ ᴛᴏ ʀᴇsᴏʟᴠᴇ ᴜsᴇʀ</b>\n\n"+
				"<blockquote>Reply to a user message, mention a member, or provide a user ID or @username.\n\n"+
				"• <code>/removeauth @username</code>\n"+
				"• <code>/removeauth 123456789</code></blockquote>",
		)
	}

	chatID := m.ChatId
	targetMention := formatUserMention(userID, targetName)
	adminMention := formatUserMention(m.SenderID(), firstName(c, m))

	if !store.Instance.IsAuthUser(chatID, userID) {
		return sendAuthCard(
			c,
			chatID,
			fmt.Sprintf(
				"▸ <b>ɴᴏᴛ ᴀᴜᴛʜᴏʀɪᴢᴇᴅ</b>\n\n"+
					"<blockquote>✦ <b>ᴜsᴇʀ :-</b> %s\n\n"+
					"This user is not currently on this group's authorized list.</blockquote>",
				targetMention,
			),
		)
	}

	if err = store.Instance.RemoveAuthUser(chatID, userID); err != nil {
		c.Logger.Error("failed to remove authorized user", "chat_id", chatID, "user_id", userID, "error", err)
		return sendAuthCard(
			c,
			chatID,
			"✕ <b>ʀᴇᴠᴏᴋᴇ ꜰᴀɪʟᴇᴅ</b>\n\n<blockquote>Unable to remove authorized access right now. Please try again.</blockquote>",
		)
	}

	return sendAuthCard(
		c,
		chatID,
		fmt.Sprintf(
			"🗑 <b>ᴀᴜᴛʜᴏʀɪᴢᴀᴛɪᴏɴ ʀᴇᴠᴏᴋᴇᴅ</b>\n\n"+
				"<blockquote>✦ <b>ᴜsᴇʀ :-</b> %s\n"+
				"✦ <b>ʀᴇᴠᴏᴋᴇᴅ ʙʏ :-</b> %s\n\n"+
				"Authorized playback permissions have been removed from this user.</blockquote>",
			targetMention,
			adminMention,
		),
	)
}
