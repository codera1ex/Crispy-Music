/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/web"
	"html"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/AshokShau/gotdbot"
)

// handleParticipant processes every chat-member status change for the bot.
func handleParticipant(client *gotdbot.Client, update *gotdbot.UpdateChatMember) error {
	if client == nil || client.Me() == nil || update == nil || update.NewChatMember == nil || update.OldChatMember == nil {
		return gotdbot.ContinueGroups
	}
	chatID := update.ChatId
	userID := SenderID(update.NewChatMember.MemberId)
	// Persist bot's own membership state before any optional group lookup.
	handled, applied, state, err := recordOwnMembership(client.Me().Id, update, store.Instance)
	if err != nil {
		slog.Warn("[Directory] own membership observation failed")
	}
	if chatID >= 0 {
		return gotdbot.EndGroups
	}
	// The ledger above updates even for inaccessible groups. Preserve the
	// existing optional dispatch path below; do not stop/leave/send merely
	// because a previously excluded chat has an accounting observation.

	if handled && !applied && err == nil && store.Instance != nil {
		oldState, oldKnown := ownMembershipState(update.OldChatMember.Status)
		// Stale/duplicate membership transition cannot trigger prior dispatch.
		if !oldKnown || oldState != state {
			return gotdbot.EndGroups
		}
	}

	if userID != client.Me().Id {
		if isAdmin(update.OldChatMember.Status) || isAdmin(update.NewChatMember.Status) {
			room.UpdateAdminCache(chatID, update.NewChatMember)
			web.HubInstance.BroadcastChatSettings(client, chatID)
		}
		if isJoinedMemberTransition(update.OldChatMember.Status, update.NewChatMember.Status) {
			maybeEnqueueJoinDM(client, chatID, userID, false)
		}
		return gotdbot.EndGroups
	}
	if err := syncGroupAdminCommands(client, chatID, update.NewChatMember.Status); err != nil {
		client.Logger.Warn("Failed to update group administrator commands", "chat_id", chatID, "error", err)
	}

	// Preserve the prior group dispatch gate for ALL negative chat IDs.
	// Accounting above does not authorize welcome/log or other outbound behavior.
	chat, allowed := existingGroupDispatch(chatID, func(id int64) (*gotdbot.Supergroup, error) { return getSupergroup(client, id) })
	if !allowed {
		return gotdbot.EndGroups
	}

	oldStatus := update.OldChatMember.Status
	newStatus := update.NewChatMember.Status

	if !isStatus[*gotdbot.ChatMemberStatusLeft](newStatus) && !isStatus[*gotdbot.ChatMemberStatusBanned](newStatus) {
		go storeChatToDB(chatID)
	}

	if isAdmin(oldStatus) || isAdmin(newStatus) {
		room.UpdateAdminCache(chatID, update.NewChatMember)
	}

	if userID == client.Me().Id {
		hasDeleteRights := false
		if s, ok := newStatus.(*gotdbot.ChatMemberStatusAdministrator); ok {
			if s.Rights != nil && s.Rights.CanDeleteMessages {
				hasDeleteRights = true
			}
		}

		if !hasDeleteRights && store.Instance.GetCmdDelete(chatID) {
			_ = store.Instance.SetCmdDelete(chatID, false)
			client.Logger.Info("Bot lost delete message rights; disabled cmd_delete", "chat_id", chatID)
		}
	}

	client.Logger.Debug("Member status changed",
		"user_id", userID,
		"old_status", oldStatus,
		"new_status", newStatus,
		"chat_id", chatID,
	)

	return dispatchStatusChange(client, chatID, userID, oldStatus, newStatus, chat)
}

// dispatchStatusChange routes a member-status transition to the right handler.
func dispatchStatusChange(
	client *gotdbot.Client,
	chatID, userID int64,
	oldStatus, newStatus gotdbot.ChatMemberStatus,
	chat *gotdbot.Supergroup,
) error {
	wasLeft := isStatus[*gotdbot.ChatMemberStatusLeft](oldStatus)
	nowLeft := isStatus[*gotdbot.ChatMemberStatusLeft](newStatus)
	wasMember := isStatus[*gotdbot.ChatMemberStatusMember](oldStatus)
	nowMember := isStatus[*gotdbot.ChatMemberStatusMember](newStatus)
	wasAdmin := isStatus[*gotdbot.ChatMemberStatusAdministrator](oldStatus)
	nowAdmin := isStatus[*gotdbot.ChatMemberStatusAdministrator](newStatus)
	nowBanned := isStatus[*gotdbot.ChatMemberStatusBanned](newStatus)
	wasBanned := isStatus[*gotdbot.ChatMemberStatusBanned](oldStatus)
	wasRestricted := isStatus[*gotdbot.ChatMemberStatusRestricted](oldStatus)
	nowRestricted := isStatus[*gotdbot.ChatMemberStatusRestricted](newStatus)

	switch {
	case wasLeft && (nowMember || nowAdmin || nowRestricted):
		return onJoin(client, chatID, userID, chat)

	case (wasMember || wasAdmin || wasRestricted) && nowLeft:
		return onLeave(client, chatID, userID)

	case nowBanned:
		if acc, ok := assistant.DefaultPool().AccountByUserID(userID); ok && acc != nil {
			go web.HandleAssistantBannedInGroup(client, chatID, userID, acc.ID, acc.Username)
		}
		return onBan(client, chatID, userID)

	case wasBanned && nowLeft:
		slog.Info("User unbanned from chat", "user_id", userID, "chat_id", chatID)
		return nil

	case nowRestricted || wasRestricted:
		return onRestriction(client, chatID, userID, oldStatus, newStatus)

	default:
		return onPromotionOrDemotion(client, chatID, userID, wasAdmin, nowAdmin, chat)
	}
}

// onRestriction handles transitions involving chatMemberStatusRestricted.
func onRestriction(
	client *gotdbot.Client,
	chatID, userID int64,
	oldStatus, newStatus gotdbot.ChatMemberStatus,
) error {
	_, wasRestricted := oldStatus.(*gotdbot.ChatMemberStatusRestricted)
	newRestricted, nowRestricted := newStatus.(*gotdbot.ChatMemberStatusRestricted)

	switch {
	case wasRestricted && !nowRestricted:
		client.Logger.Info("User restriction lifted", "user_id", userID, "chat_id", chatID)

	case !wasRestricted && nowRestricted:
		client.Logger.Info("User restricted in chat", "user_id", userID, "chat_id", chatID)

	default:
		client.Logger.Info("User permissions updated while restricted",
			"user_id", userID,
			"chat_id", chatID,
			"can_send_basic_messages", newRestricted.Permissions.CanSendBasicMessages,
		)
	}

	return nil
}

func onJoin(
	client *gotdbot.Client,
	chatID, userID int64,
	chat *gotdbot.Supergroup,
) error {
	client.Logger.Info("User joined chat", "user_id", userID, "chat_id", chatID)
	if userID == client.Me().Id {
		client.Logger.Info("Bot joined chat", "chat_id", chatID)
		storeChatToDB(chatID)
		sendGroupWelcomeCard(client, chatID)
		sendJoinLog(client, chatID, chat)
	}

	return nil
}

func onLeave(client *gotdbot.Client, chatID, userID int64) error {
	client.Logger.Info("User left chat", "user_id", userID, "chat_id", chatID)

	if userID == client.Me().Id {
		web.StopPlayback(client, chatID)
	}

	return nil
}

func onBan(client *gotdbot.Client, chatID, userID int64) error {
	client.Logger.Debug("User banned from chat", "user_id", userID, "chat_id", chatID)

	if userID == client.Me().Id {
		web.StopPlayback(client, chatID)
	}

	return nil
}

func onPromotionOrDemotion(
	client *gotdbot.Client,
	chatID, userID int64,
	wasAdmin, nowAdmin bool,
	chat *gotdbot.Supergroup,
) error {
	switch {
	case !wasAdmin && nowAdmin:
		client.Logger.Info("User promoted in chat", "user_id", userID, "chat_id", chatID)

	case wasAdmin && !nowAdmin:
		client.Logger.Info("User demoted in chat", "user_id", userID, "chat_id", chatID)

	default:
		client.Logger.Info("onPromotionOrDemotion", "user_id", userID, "chat_id", chatID)
	}

	return nil
}

// existingGroupDispatch retains the legacy supergroup admission for any
// previously excluded chat. Passive status recording must not broaden dispatch.
func existingGroupDispatch(chatID int64, lookup func(int64) (*gotdbot.Supergroup, error)) (*gotdbot.Supergroup, bool) {
	if chatID >= 0 || lookup == nil {
		return nil, false
	}
	chat, err := lookup(chatID)
	return chat, err == nil && chat != nil
}

// getSupergroup fetches the Supergroup for a chat ID.
// Returns nil (and leaves the chat) when the chat should be abandoned.
func getSupergroup(client *gotdbot.Client, chatID int64) (*gotdbot.Supergroup, error) {
	rawID := stripChannelPrefix(chatID)
	chat, err := client.GetSupergroup(rawID)
	if err != nil {
		if strings.Contains(err.Error(), "Invalid supergroup identifier") {
			return nil, nil
		}

		client.Logger.Error("Failed to fetch supergroup", "chat_id", chatID, "error", err)
		return nil, err
	}

	if chat.IsDirectMessagesGroup {
		observedAt := int32(time.Now().Unix())
		if leaveErr := client.LeaveChat(chatID); leaveErr == nil && store.Instance != nil {
			_, _ = store.Instance.ObserveDirectoryMembership(client.Me().Id, chatID, store.DirectoryInactive, observedAt)
		}
		return nil, nil
	}

	return chat, nil
}

// stripChannelPrefix converts a full channel ID (e.g. -1001234567890) to its
// bare supergroup ID (1234567890) as expected by GetSupergroup.
func stripChannelPrefix(chatID int64) int64 {
	s := strings.TrimPrefix(strconv.FormatInt(chatID, 10), "-100")
	id, _ := strconv.ParseInt(s, 10, 64)
	return id
}

func sendGroupWelcomeCard(client *gotdbot.Client, chatID int64) {
	if client == nil || chatID >= 0 {
		return
	}
	botName, botUsername := botIdentity(client)
	caption := fmt.Sprintf(
		"🎧 <b>%s</b> · ᴄᴏɴɴᴇᴄᴛᴇᴅ\n\n<pre>✦ ɢᴇᴛᴛɪɴɢ sᴛᴀʀᴛᴇᴅ\n"+
			"• Promote me with Manage Chat &amp; Delete Messages rights.\n"+
			"• Tap Verify &amp; Open below once to link this group's Web Room.\n"+
			"• Queue tracks with /play song name or open /player.\n"+
			"• Customize controls anytime via /settings.</pre>", botName,
	)
	markup := groupWelcomeKeyboard(botUsername, chatID)
	banner := resolvePlayingPhotoBanner()
	if banner != "" && isAnimatedBanner(banner) {
		if _, err := client.SendAnimation(chatID, bannerInputFile(banner), &gotdbot.SendAnimationOpts{
			Caption: ApplyEmojiCaption(caption), ParseMode: "HTML", Width: bannerWidth, Height: bannerHeight, ReplyMarkup: markup,
		}); err == nil {
			return
		}
	}
	if banner != "" {
		if _, err := client.SendPhoto(chatID, bannerInputFile(banner), &gotdbot.SendPhotoOpts{
			Caption: ApplyEmojiCaption(caption), ParseMode: "HTML", Width: bannerWidth, Height: bannerHeight, ReplyMarkup: markup,
		}); err == nil {
			return
		}
	}
	_, _ = client.SendMessage(chatID, caption, &gotdbot.SendMessageOpts{ParseMode: "HTML", DisableWebPagePreview: true, ReplyMarkup: markup})
}

func sendJoinLog(client *gotdbot.Client, chatID int64, _ *gotdbot.Supergroup) {
	if client == nil || config.LoggerId == 0 {
		return
	}
	title := "Unknown Group"
	if ch, err := client.GetChat(chatID); err == nil && ch != nil && strings.TrimSpace(ch.Title) != "" {
		title = html.EscapeString(strings.TrimSpace(ch.Title))
	}
	text := fmt.Sprintf("📥 <b>ɴᴇᴡ ɢʀᴏᴜᴘ ᴊᴏɪɴᴇᴅ</b>\n\n<pre>✦ ᴛɪᴛʟᴇ :- %s\n✦ ᴄʜᴀᴛ ɪᴅ :- %d</pre>", title, chatID)
	if _, err := client.SendMessage(config.LoggerId, text, &gotdbot.SendMessageOpts{ParseMode: "HTML", DisableWebPagePreview: true}); err != nil {
		slog.Warn("[JoinLog] Failed sending group join log", "logger_id", config.LoggerId, "chat_id", chatID, "error", err)
	}
}

func sendCookieExpiryAlert(c *gotdbot.Client, cookieFile, reason string) {
	if c == nil {
		return
	}
	target := config.LoggerId
	if target == 0 {
		target = config.OwnerId
	}
	if target == 0 {
		return
	}
	fileInfo := "none (no cookie file active)"
	if strings.TrimSpace(cookieFile) != "" {
		fileInfo = html.EscapeString(cookieFile) + " (auto-removed)"
	}
	text := fmt.Sprintf(
		"⚠️ <b>ʏᴏᴜᴛᴜʙᴇ ᴄᴏᴏᴋɪᴇs ᴇxᴘɪʀᴇᴅ</b>\n\n<pre>✦ ʀᴇᴀsᴏɴ :- %s\n✦ ꜰɪʟᴇ :- %s\n"+
			"Upload a fresh cookies.txt into data/ and set COOKIES_PATH=data/cookies.txt.</pre>",
		html.EscapeString(reason), fileInfo,
	)
	_, _ = c.SendMessage(target, text, &gotdbot.SendMessageOpts{ParseMode: "HTML", DisableWebPagePreview: true})
}

// storeChatToDB persists the chat ID in the database
func storeChatToDB(chatID int64) {
	if store.Instance == nil {
		return
	}
	slog.Debug("Storing chat reference", "chat_id", chatID)
	switch {
	case chatID > 0:
		if err := store.Instance.AddUser(chatID); err != nil {
			slog.Error("Failed to store user reference", "chat_id", chatID, "error", err)
		}

	case chatID < 0:
		if err := store.Instance.AddChat(chatID); err != nil {
			slog.Error("Failed to add chat to database", "chat_id", chatID, "error", err)
		}

	default:
		slog.Warn("Invalid chat ID", "chat_id", chatID)
	}
}

// isAdmin reports whether a ChatMemberStatus is admin-level.
func isAdmin(status gotdbot.ChatMemberStatus) bool {
	switch status.(type) {
	case *gotdbot.ChatMemberStatusAdministrator, *gotdbot.ChatMemberStatusCreator:
		return true
	default:
		return false
	}
}

func isStatus[T gotdbot.ChatMemberStatus](status gotdbot.ChatMemberStatus) bool {
	_, ok := status.(T)
	return ok
}
