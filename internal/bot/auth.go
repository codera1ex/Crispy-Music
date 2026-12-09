/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"fmt"
	"strings"

	td "github.com/AshokShau/gotdbot"
)

// requireAdmin verifies that the command is being used in a group and that
// the sender is either the chat creator or an administrator.
func requireAdmin(c *td.Client, m *td.Message) bool {
	if m.IsPrivate() {
		return false
	}

	status, err := room.GetUserAdmin(c, m.ChatId, m.SenderID(), false)
	if err != nil {
		c.Logger.Warn("failed to get user admin status", "error", err)
		_, _ = m.ReplyText(c, "Unable to verify administrator status.", nil)
		return false
	}

	switch status.Status.(type) {
	case *td.ChatMemberStatusCreator, *td.ChatMemberStatusAdministrator:
		return true
	default:
		_, _ = m.ReplyText(c, "You must be an administrator to use this command.", nil)
		return false
	}
}

func authListHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	if m.IsPrivate() {
		return td.EndGroups
	}

	authUsers := store.Instance.GetAuthUsers(m.ChatId)
	if len(authUsers) == 0 {
		_, err := m.ReplyText(c, "▸ <b>Authorized DJs</b> · None configured in this group.", replyOpts)
		return err
	}

	var text strings.Builder
	text.WriteString("▸ <b>Authorized DJs</b>\n────────────────────\n")

	for _, userID := range authUsers {
		fmt.Fprintf(
			&text,
			"• <a href=\"tg://user?id=%d\"><code>%d</code></a>\n",
			userID,
			userID,
		)
	}

	_, err := m.ReplyText(c, text.String(), replyOpts)
	return err
}

func addAuthHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	if !requireAdmin(c, m) {
		return td.EndGroups
	}

	userID, err := getTargetUserID(c, m)
	if err != nil {
		_, replyErr := m.ReplyText(c, "Unable to resolve that user. Reply to a user message or provide a valid user ID/username.", nil)
		if replyErr != nil {
			c.Logger.Warn("failed to send target user error", "error", replyErr)
		}
		return td.EndGroups
	}

	chatID := m.ChatId

	if store.Instance.IsAuthUser(chatID, userID) {
		_, err = m.ReplyText(c, "▸ User is already authorized.", replyOpts)
		return err
	}

	if err = store.Instance.AddAuthUser(chatID, userID); err != nil {
		c.Logger.Error("failed to add authorized user", "chat_id", chatID, "user_id", userID, "error", err)
		_, replyErr := m.ReplyText(c, "✕ Failed to authorize user.", replyOpts)
		if replyErr != nil {
			return replyErr
		}

		return td.EndGroups
	}

	_, err = m.ReplyText(
		c,
		fmt.Sprintf("✓ <b>Authorized</b> · <code>%d</code> can now control room playback.", userID),
		replyOpts,
	)
	return err
}

func removeAuthHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	if !requireAdmin(c, m) {
		return td.EndGroups
	}

	userID, err := getTargetUserID(c, m)
	if err != nil {
		_, replyErr := m.ReplyText(c, "Unable to resolve that user. Reply to a user message or provide a valid user ID/username.", nil)
		if replyErr != nil {
			c.Logger.Warn("failed to send target user error", "error", replyErr)
		}
		return td.EndGroups
	}

	chatID := m.ChatId

	if !store.Instance.IsAuthUser(chatID, userID) {
		_, err = m.ReplyText(c, "▸ User is not in the authorized list.", replyOpts)
		return err
	}

	if err = store.Instance.RemoveAuthUser(chatID, userID); err != nil {
		c.Logger.Error("failed to remove authorized user", "chat_id", chatID, "user_id", userID, "error", err)

		_, replyErr := m.ReplyText(c, "✕ Failed to remove authorized user.", replyOpts)
		if replyErr != nil {
			return replyErr
		}

		return td.EndGroups
	}

	_, err = m.ReplyText(c, fmt.Sprintf("✓ <b>Revoked</b> · <code>%d</code> removed from authorized DJs.", userID), replyOpts)
	return err
}
