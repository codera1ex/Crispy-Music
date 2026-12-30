package bot

import (
	"fmt"
	"html"
	"slices"
	"strings"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"
)

func checkBotAdmin(c *td.Client, chatID int64, replyErr func(htmlMsg, plainMsg string)) bool {
	botName, _ := botIdentity(c)
	plainName := html.UnescapeString(botName)
	botStatus, err := room.GetUserAdmin(c, chatID, c.Me().Id, false)
	if err != nil {
		if strings.Contains(err.Error(), "is not an administrator in chat") {
			replyErr(
				fmt.Sprintf("🔒 <b>ᴀᴅᴍɪɴ ʀɪɢʜᴛs ɴᴇᴇᴅᴇᴅ</b>\n\n<pre>Promote %s with Manage Chat &amp; Invite Users permissions.</pre>", botName),
				fmt.Sprintf("Promote %s with Manage Chat & Invite Users rights.", plainName),
			)
		} else {
			c.Logger.Warn("GetUserAdmin error", "error", err)
			replyErr(
				"⚠️ <b>ᴠᴇʀɪꜰɪᴄᴀᴛɪᴏɴ ꜰᴀɪʟᴇᴅ</b>\n\n<pre>Unable to verify bot admin status right now. Try /reload.</pre>",
				"Unable to verify bot admin status. Try /reload.",
			)
		}
		return false
	}
	switch s := botStatus.Status.(type) {
	case *td.ChatMemberStatusCreator:
		return true
	case *td.ChatMemberStatusAdministrator:
		if s.Rights == nil || !s.Rights.CanManageChat {
			replyErr(
				fmt.Sprintf("🔒 <b>ᴍɪssɪɴɢ ᴘᴇʀᴍɪssɪᴏɴ</b>\n\n<pre>Grant Manage Chat rights to %s and try again.</pre>", botName),
				fmt.Sprintf("Grant Manage Chat rights to %s and try again.", plainName),
			)
			return false
		}
		return true
	default:
		replyErr(
			fmt.Sprintf("🔒 <b>ʙᴏᴛ ɴᴏᴛ ᴀᴅᴍɪɴ</b>\n\n<pre>Promote %s as admin and run /reload.</pre>", botName),
			fmt.Sprintf("Promote %s as admin and run /reload.", plainName),
		)
		return false
	}
}

func deleteCmd(c *td.Client, m *td.Message) {
	if c == nil || m == nil || m.IsPrivate() || store.Instance == nil {
		return
	}
	if store.Instance.GetCmdDelete(m.ChatId) {
		_ = m.Delete(c, &td.DeleteMessagesOpts{Revoke: true})
	}
}

func adminMode(c *td.Client, m *td.Message) bool { return adminModeWithDelete(c, m, true) }

func adminModeWithDelete(c *td.Client, m *td.Message, deleteBefore bool) bool {
	if !ensureForceSub(c, m) {
		return false
	}
	if m.IsPrivate() {
		return true
	}
	chatID := m.ChatId
	if !checkBotAdmin(c, chatID, func(h, _ string) { _, _ = ReplyHTML(m, c, h, replyOpts) }) {
		return false
	}
	if deleteBefore {
		deleteCmd(c, m)
	}
	userID := m.SenderID()
	switch store.Instance.GetAdminMode(chatID) {
	case utils.Everyone:
		return true
	case utils.Admins:
		if store.Instance.IsAdmin(chatID, userID) || store.Instance.IsAuthUser(chatID, userID) {
			return true
		}
		_, _ = ReplyHTML(m, c, "🔒 <b>ᴀᴅᴍɪɴs ᴏɴʟʏ</b>\n\n<pre>Only group admins or authorized DJs can use this control.</pre>", replyOpts)
		return false
	default:
		_, _ = ReplyHTML(m, c, "🔒 <b>ᴀᴄᴄᴇss ʀᴇsᴛʀɪᴄᴛᴇᴅ</b>\n\n<pre>You are not authorized to use this control.</pre>", replyOpts)
		return false
	}
}

func adminModeCB(c *td.Client, cb *td.UpdateNewCallbackQuery) bool {
	if !ensureForceSubCB(c, cb) {
		return false
	}
	if cb.IsPrivate() {
		return true
	}
	chatID := cb.ChatId
	if !checkBotAdmin(c, chatID, func(_, p string) { _ = cb.Answer(c, p, &td.CallbackAnswerOpts{ShowAlert: true}) }) {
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
	if !ensureForceSub(c, m) {
		return false
	}
	if m.IsPrivate() {
		return true
	}
	chatID := m.ChatID()
	if !checkBotAdmin(c, chatID, func(h, _ string) { _, _ = ReplyHTML(m, c, h, replyOpts) }) {
		return false
	}
	if store.Instance.GetPlayMode(chatID) {
		admins, err := room.GetAdmins(c, chatID, false)
		if err != nil {
			c.Logger.Warn("getAdmins error", "error", err)
			return false
		}
		senderID := m.SenderID()
		admin := slices.ContainsFunc(admins, func(a *td.ChatMember) bool { return SenderID(a.MemberId) == senderID })
		if !admin && !store.Instance.IsAuthUser(chatID, senderID) {
			_, _ = ReplyHTML(m, c, "🔒 <b>ᴘʟᴀʏ ᴍᴏᴅᴇ · ᴀᴅᴍɪɴs ᴏɴʟʏ</b>\n\n<pre>Only group admins or authorized users can queue tracks here.</pre>", replyOpts)
			return false
		}
	}
	return true
}
