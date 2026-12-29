package bot

import (
	"log/slog"
	"strings"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/store"
)

type membershipRecorder interface {
	ObserveDirectoryMembership(int64, int64, store.DirectoryMembership, int32) (bool, error)
}

func ownMembershipState(status td.ChatMemberStatus) (store.DirectoryMembership, bool) {
	switch s := status.(type) {
	case *td.ChatMemberStatusBanned, *td.ChatMemberStatusLeft:
		return store.DirectoryInactive, true
	case *td.ChatMemberStatusMember, *td.ChatMemberStatusAdministrator:
		return store.DirectoryActive, true
	case *td.ChatMemberStatusRestricted:
		if s != nil && s.IsMember {
			return store.DirectoryActive, true
		}
		if s != nil {
			return store.DirectoryInactive, true
		}
	case *td.ChatMemberStatusCreator:
		if s != nil && s.IsMember {
			return store.DirectoryActive, true
		}
		if s != nil {
			return store.DirectoryInactive, true
		}
	}
	return "", false
}

// The TDLib own-bot update also represents blocked/unblocked in private chats.
func recordOwnMembership(botID int64, u *td.UpdateChatMember, rec membershipRecorder) (handled, applied bool, state store.DirectoryMembership, err error) {
	if botID <= 0 || u == nil || u.ChatId == 0 || u.ChatId == botID || u.Date <= 0 || u.NewChatMember == nil || u.OldChatMember == nil {
		return
	}
	if SenderID(u.NewChatMember.MemberId) != botID || SenderID(u.OldChatMember.MemberId) != botID {
		return
	}
	state, ok := ownMembershipState(u.NewChatMember.Status)
	if !ok {
		return false, false, "", nil
	}
	if u.ChatId > 0 && u.ActorUserId != u.ChatId {
		return false, false, "", nil
	}
	if rec == nil {
		return true, false, state, nil
	}
	applied, err = rec.ObserveDirectoryMembership(botID, u.ChatId, state, u.Date)
	return true, applied, state, err
}
func recordVoluntaryStart(botID int64, m *td.Message, rec membershipRecorder) error {
	if rec == nil || m == nil || m.ChatId <= 0 || m.ChatId == botID || m.IsOutgoing || m.Date <= 0 || m.SenderID() != m.ChatId {
		return nil
	}
	_, err := rec.ObserveDirectoryMembership(botID, m.ChatId, store.DirectoryActive, m.Date)
	return err
}

// Only explicit remote block or departure signals qualify. Generic permission
// errors, denied actions, floods, offline responses and timeouts are not proof.
func authoritativeDeparture(id int64, code int32, message string) bool {
	if id == 0 || (code != 400 && code != 403) {
		return false
	}
	msg := strings.ToUpper(strings.TrimSpace(message))
	if id > 0 {
		return msg == "USER_IS_BLOCKED" || msg == "BOT_BLOCKED" || msg == "BOT WAS BLOCKED BY THE USER" || msg == "FORBIDDEN: BOT WAS BLOCKED BY THE USER"
	}
	return msg == "USER_NOT_PARTICIPANT" || msg == "BOT_WAS_KICKED" || msg == "BOT WAS KICKED FROM THE SUPERGROUP CHAT" || msg == "BOT WAS KICKED FROM THE GROUP CHAT" || msg == "FORBIDDEN: BOT WAS KICKED FROM THE SUPERGROUP CHAT" || msg == "FORBIDDEN: BOT WAS KICKED FROM THE GROUP CHAT"
}
func recordMembershipSendFailure(botID int64, u *td.UpdateMessageSendFailed, rec membershipRecorder) error {
	if rec == nil || botID <= 0 || u == nil || u.Error == nil || u.Message == nil {
		return nil
	}
	m := u.Message
	if !m.IsOutgoing || m.ChatId == botID || m.Date <= 0 || !authoritativeDeparture(m.ChatId, u.Error.Code, u.Error.Message) {
		return nil
	}
	// Timestamp of the original attempt, not callback arrival; a late failure
	// cannot override a later voluntary action or re-add event.
	_, err := rec.ObserveDirectoryMembership(botID, m.ChatId, store.DirectoryInactive, m.Date)
	return err
}
func handleMembershipSendFailure(c *td.Client, u *td.UpdateMessageSendFailed) error {
	if c != nil && c.Me() != nil && store.Instance != nil {
		if err := recordMembershipSendFailure(c.Me().Id, u, store.Instance); err != nil {
			slog.Warn("[Directory] membership failure observation unavailable")
		}
	}
	return td.ContinueGroups
}
