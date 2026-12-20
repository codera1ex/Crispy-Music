/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"github.com/codera1ex/crispy-music/internal/web"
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
			"<pre>Only group administrators or the bot owner can manage authorized DJs in this group.</pre>",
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
				"<pre>No authorized DJs have been added in this group yet.\n"+
				"Admins can authorize a member with /auth by reply, mention, or user ID.</pre>",
		)
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("✦ <b>ᴀᴜᴛʜᴏʀɪᴢᴇᴅ ᴜsᴇʀs</b> (<code>%d</code>)\n\n<pre>", len(authUsers)))
	for i, userID := range authUsers {
		if i > 0 {
			b.WriteString("\n")
		}
		name := resolveUserDisplayName(c, userID)
		b.WriteString(fmt.Sprintf("%d. %s (%d)", i+1, formatUserMention(userID, name), userID))
	}
	b.WriteString("</pre>")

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
				"<pre>Reply to a user message, mention a member, or provide a user ID or @username.\n"+
				"• /auth @username\n"+
				"• /auth 123456789</pre>",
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
					"<pre>✦ ᴜsᴇʀ :- %s\n"+
					"This user already has authorized DJ permissions in this group.</pre>",
				targetMention,
			),
		)
	}

	if err = store.Instance.AddAuthUser(chatID, userID); err != nil {
		c.Logger.Error("failed to add authorized user", "chat_id", chatID, "user_id", userID, "error", err)
		return sendAuthCard(
			c,
			chatID,
			"✕ <b>ᴀᴜᴛʜᴏʀɪᴢᴀᴛɪᴏɴ ꜰᴀɪʟᴇᴅ</b>\n\n<pre>Unable to save authorization right now. Please try again.</pre>",
		)
	}
	web.HubInstance.BroadcastChatSettings(c, chatID)

	return sendAuthCard(
		c,
		chatID,
		fmt.Sprintf(
			"✓ <b>ᴜsᴇʀ ᴀᴜᴛʜᴏʀɪᴢᴇᴅ</b>\n\n"+
				"<pre>✦ ᴜsᴇʀ :- %s\n"+
				"✦ ɢʀᴀɴᴛᴇᴅ ʙʏ :- %s\n"+
				"This user can now use playback, skip, pause, and queue controls in this group.</pre>",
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
				"<pre>Reply to a user message, mention a member, or provide a user ID or @username.\n"+
				"• /removeauth @username\n"+
				"• /removeauth 123456789</pre>",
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
					"<pre>✦ ᴜsᴇʀ :- %s\n"+
					"This user is not currently on this group's authorized list.</pre>",
				targetMention,
			),
		)
	}

	if err = store.Instance.RemoveAuthUser(chatID, userID); err != nil {
		c.Logger.Error("failed to remove authorized user", "chat_id", chatID, "user_id", userID, "error", err)
		return sendAuthCard(
			c,
			chatID,
			"✕ <b>ʀᴇᴠᴏᴋᴇ ꜰᴀɪʟᴇᴅ</b>\n\n<pre>Unable to remove authorized access right now. Please try again.</pre>",
		)
	}
	web.HubInstance.BroadcastChatSettings(c, chatID)

	return sendAuthCard(
		c,
		chatID,
		fmt.Sprintf(
			"🗑 <b>ᴀᴜᴛʜᴏʀɪᴢᴀᴛɪᴏɴ ʀᴇᴠᴏᴋᴇᴅ</b>\n\n"+
				"<pre>✦ ᴜsᴇʀ :- %s\n"+
				"✦ ʀᴇᴠᴏᴋᴇᴅ ʙʏ :- %s\n"+
				"Authorized playback permissions have been removed from this user.</pre>",
			targetMention,
			adminMention,
		),
	)
}
