/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"
	"slices"
	"strings"

	td "github.com/AshokShau/gotdbot"
)

func checkBotAdmin(c *td.Client, chatID int64, replyErr func(msg string)) bool {
	botStatus, err := room.GetUserAdmin(c, chatID, c.Me().Id, false)
	if err != nil {
		if strings.Contains(err.Error(), "is not an administrator in chat") {
			replyErr("🔒 <b>Bot Admin Rights Needed</b>\n────────────────────\nPromote <b>Crispy Music</b> with <b>Manage Chat</b> &amp; <b>Invite Users</b> rights.")
		} else {
			c.Logger.Warn("GetUserAdmin error", "error", err)
			replyErr("⚠ Unable to verify bot administrator status.")
		}
		return false
	}

	switch s := botStatus.Status.(type) {
	case *td.ChatMemberStatusCreator:
		return true
	case *td.ChatMemberStatusAdministrator:
		if s.Rights == nil || !s.Rights.CanManageChat {
			replyErr("🔒 <b>Missing Permission</b>\n────────────────────\nGrant <b>Manage Chat</b> rights to Crispy Music.")
			return false
		}
		return true
	default:
		replyErr("🔒 <b>Bot Not Admin</b>\n────────────────────\nPromote the bot and run <code>/reload</code> to refresh permissions.")
		return false
	}
}

func deleteCmd(c *td.Client, m *td.Message) {
	if m == nil || m.IsPrivate() {
		return
	}
	if store.Instance.GetCmdDelete(m.ChatId) {
		_ = m.Delete(c, &td.DeleteMessagesOpts{Revoke: true})
	}
}

func adminMode(c *td.Client, m *td.Message) bool {

	if m.IsPrivate() {
		return true
	}

	chatID := m.ChatId

	if !checkBotAdmin(c, chatID, func(msg string) { _, _ = m.ReplyText(c, msg, replyOpts) }) {
		return false
	}

	deleteCmd(c, m)

	userID := m.SenderID()
	switch store.Instance.GetAdminMode(chatID) {
	case utils.Everyone:
		return true
	case utils.Admins:
		if store.Instance.IsAdmin(chatID, userID) || store.Instance.IsAuthUser(chatID, userID) {
			return true
		}
		_, _ = m.ReplyText(c, "🔒 <b>Admins Only</b> · Only group admins or authorized DJs can use this control.", replyOpts)
		return false
	default:
		_, _ = m.ReplyText(c, "🔒 <b>Access Restricted</b> · You are not authorized to use this control.", replyOpts)
		return false
	}
}

func adminModeCB(c *td.Client, cb *td.UpdateNewCallbackQuery) bool {
	if cb.IsPrivate() {
		return true
	}

	chatID := cb.ChatId

	if !checkBotAdmin(c, chatID, func(msg string) { _ = cb.Answer(c, msg, &td.CallbackAnswerOpts{ShowAlert: true}) }) {
		return false
	}

	userID := cb.SenderUserId
	switch store.Instance.GetAdminMode(chatID) {
	case utils.Everyone:
		return true
	case utils.Admins:
		if store.Instance.IsAdmin(chatID, userID) || store.Instance.IsAuthUser(chatID, userID) {
			return true
		}
		_ = cb.Answer(c, "You must be an administrator to use this action.", &td.CallbackAnswerOpts{ShowAlert: true})
		return false
	default:
		_ = cb.Answer(c, "You are not authorized to use this action.", &td.CallbackAnswerOpts{ShowAlert: true})
		return false
	}
}

func playMode(c *td.Client, m *td.Message) bool {
	if m.IsPrivate() {
		return true
	}

	chatID := m.ChatID()

	if !checkBotAdmin(c, chatID, func(msg string) { _, _ = m.ReplyText(c, msg, replyOpts) }) {
		return false
	}

	deleteCmd(c, m)

	if store.Instance.GetPlayMode(chatID) {
		admins, err := room.GetAdmins(c, chatID, false)
		if err != nil {
			c.Logger.Warn("getAdmins error", "error", err)
			return false
		}

		senderID := m.SenderID()
		admin := slices.ContainsFunc(admins, func(a *td.ChatMember) bool {
			return SenderID(a.MemberId) == senderID
		})
		if !admin && !store.Instance.IsAuthUser(chatID, senderID) {
			_, _ = m.ReplyText(c, "🔒 <b>Play Mode · Admins Only</b>\n────────────────────\nOnly group admins or authorized users can queue tracks here.", replyOpts)
			return false
		}
	}

	return true
}
