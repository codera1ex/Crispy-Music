/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"html"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"

	td "github.com/AshokShau/gotdbot"
)

var forceSubMemberCache = room.NewCache[bool](45 * time.Second)

func defaultForceSubTarget() string {
	if envTarget := strings.TrimSpace(os.Getenv("FORCE_SUB_CHANNEL")); envTarget != "" {
		return envTarget
	}
	return strings.TrimSpace(config.SupportChannel)
}

func forceSubMembershipKey(channelID, userID int64) string {
	return fmt.Sprintf("%d:%d", channelID, userID)
}

func invalidateForceSubMemberCache(channelID, userID int64) {
	if channelID != 0 && userID > 0 {
		forceSubMemberCache.Delete(forceSubMembershipKey(channelID, userID))
	}
}

func isChannelMemberStatus(status td.ChatMemberStatus) bool {
	switch s := status.(type) {
	case *td.ChatMemberStatusCreator, *td.ChatMemberStatusAdministrator, *td.ChatMemberStatusMember:
		return true
	case *td.ChatMemberStatusRestricted:
		return s != nil && s.IsMember
	default:
		return false
	}
}

func resolveForceSubTarget(c *td.Client, raw string) (store.ForceSubSettings, error) {
	canonical, username, chatID, inviteURL, err := store.NormalizeForceSubTarget(raw)
	if err != nil {
		return store.ForceSubSettings{}, err
	}

	cfg := store.ForceSubSettings{
		Channel:    canonical,
		ChannelID:  chatID,
		InviteLink: inviteURL,
	}

	if c != nil {
		if username != "" {
			chat, searchErr := c.SearchPublicChat(username)
			if searchErr != nil || chat == nil || chat.Id >= 0 {
				if searchErr != nil {
					return store.ForceSubSettings{}, fmt.Errorf("could not resolve %s: %w", canonical, searchErr)
				}
				return store.ForceSubSettings{}, fmt.Errorf("target %s must be a channel or group", canonical)
			}
			cfg.ChannelID = chat.Id
			cfg.ChannelTitle = strings.TrimSpace(chat.Title)
		} else if chatID < 0 {
			chat, chatErr := c.GetChat(chatID)
			if chatErr != nil || chat == nil {
				if chatErr != nil {
					return store.ForceSubSettings{}, fmt.Errorf("could not access chat %d: %w", chatID, chatErr)
				}
				return store.ForceSubSettings{}, fmt.Errorf("could not access chat %d", chatID)
			}
			cfg.ChannelTitle = strings.TrimSpace(chat.Title)
			if cfg.InviteLink == "" {
				cfg.InviteLink = strings.TrimSpace(config.SupportChannel)
			}
		}
	}

	if cfg.ChannelTitle == "" {
		cfg.ChannelTitle = cfg.Channel
	}
	if cfg.InviteLink == "" {
		cfg.InviteLink = channelURL
	}
	return cfg, nil
}

func ensureResolvedForceSubConfig(c *td.Client, cfg *store.ForceSubSettings) error {
	if cfg == nil {
		return fmt.Errorf("missing force-sub config")
	}
	if cfg.ChannelID < 0 {
		if cfg.ChannelTitle == "" && c != nil {
			if ch, err := c.GetChat(cfg.ChannelID); err == nil && ch != nil && strings.TrimSpace(ch.Title) != "" {
				cfg.ChannelTitle = strings.TrimSpace(ch.Title)
				_ = store.Instance.SetForceSubSettings(*cfg)
			}
		}
		if cfg.ChannelTitle == "" {
			cfg.ChannelTitle = cfg.Channel
		}
		if cfg.InviteLink == "" {
			cfg.InviteLink = channelURL
		}
		return nil
	}

	target := strings.TrimSpace(cfg.Channel)
	if target == "" {
		target = defaultForceSubTarget()
	}
	if target == "" {
		return fmt.Errorf("force-sub channel is not configured")
	}

	resolved, err := resolveForceSubTarget(c, target)
	if err != nil {
		return err
	}
	resolved.Enabled = cfg.Enabled
	*cfg = resolved
	_ = store.Instance.SetForceSubSettings(*cfg)
	return nil
}

func isDefinitiveNonMemberError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToUpper(err.Error())
	return strings.Contains(msg, "USER_NOT_PARTICIPANT") ||
		strings.Contains(msg, "NOT_A_MEMBER") ||
		strings.Contains(msg, "PARTICIPANT_ID_INVALID")
}

func checkUserForceSub(c *td.Client, userID int64, bypassCache bool) (bool, store.ForceSubSettings) {
	cfg := store.Instance.GetForceSubSettings()
	if !cfg.Enabled || userID <= 0 || isDevUserID(userID) || c == nil {
		return true, cfg
	}

	if err := ensureResolvedForceSubConfig(c, &cfg); err != nil || cfg.ChannelID >= 0 {
		slog.Warn("[ForceSub] Skipping check due to unresolved target channel", "channel", cfg.Channel, "error", err)
		return true, cfg
	}

	cacheKey := forceSubMembershipKey(cfg.ChannelID, userID)
	if !bypassCache {
		if cached, ok := forceSubMemberCache.Get(cacheKey); ok {
			return cached, cfg
		}
	}

	member, err := c.GetChatMember(cfg.ChannelID, &td.MessageSenderUser{UserId: userID})
	if err != nil {
		if isDefinitiveNonMemberError(err) {
			forceSubMemberCache.Set(cacheKey, false)
			return false, cfg
		}
		slog.Warn("[ForceSub] GetChatMember failed; failing open to avoid lockout", "channel_id", cfg.ChannelID, "user_id", userID, "error", err)
		return true, cfg
	}

	allowed := member != nil && isChannelMemberStatus(member.Status)
	forceSubMemberCache.Set(cacheKey, allowed)
	return allowed, cfg
}

func checkWebForceSub(c *td.Client, userID int64) (bool, string, string) {
	allowed, cfg := checkUserForceSub(c, userID, false)
	if allowed {
		return true, "", ""
	}
	title := strings.TrimSpace(cfg.ChannelTitle)
	if title == "" {
		title = strings.TrimSpace(cfg.Channel)
	}
	if title == "" {
		title = "Updates Channel"
	}
	joinURL := strings.TrimSpace(cfg.InviteLink)
	if joinURL == "" {
		joinURL = channelURL
	}
	return false, title, joinURL
}

func forceSubPromptMarkup(cfg store.ForceSubSettings) *td.ReplyMarkupInlineKeyboard {
	joinURL := strings.TrimSpace(cfg.InviteLink)
	if joinURL == "" {
		joinURL = channelURL
	}
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text:  "ᴊᴏɪɴ ᴄʜᴀɴɴᴇʟ",
					Type:  &td.InlineKeyboardButtonTypeUrl{Url: joinURL},
					Style: td.ButtonStylePrimary{},
				},
			},
			{
				{
					Text:  "ɪ ᴊᴏɪɴᴇᴅ · ᴠᴇʀɪꜰʏ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("fsub_verify")},
					Style: td.ButtonStyleDefault{},
				},
				{
					Text:  "ᴄʟᴏsᴇ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
					Style: td.ButtonStyleDanger{},
				},
			},
		},
	}
}

func sendForceSubPrompt(c *td.Client, chatID, userID int64, userName string, cfg store.ForceSubSettings) {
	if c == nil || chatID == 0 {
		return
	}
	targetName := strings.TrimSpace(cfg.ChannelTitle)
	if targetName == "" {
		targetName = strings.TrimSpace(cfg.Channel)
	}
	if targetName == "" {
		targetName = "our updates channel"
	}

	caption := fmt.Sprintf(
		"🔒 <b>ᴄʜᴀɴɴᴇʟ ᴍᴇᴍʙᴇʀsʜɪᴘ ʀᴇǫᴜɪʀᴇᴅ</b>\n\n"+
			"<blockquote>Hey %s, please join <b>%s</b> to unlock playback, playlists, and Mini App controls.\n\n"+
			"Tap <b>ᴊᴏɪɴ ᴄʜᴀɴɴᴇʟ</b> below, then tap <b>ɪ ᴊᴏɪɴᴇᴅ · ᴠᴇʀɪꜰʏ</b>.</blockquote>",
		formatUserMention(userID, userName),
		html.EscapeString(targetName),
	)

	_, _ = c.SendMessage(chatID, caption, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           forceSubPromptMarkup(cfg),
	})
}

func ensureForceSub(c *td.Client, m *td.Message) bool {
	if c == nil || m == nil {
		return true
	}
	userID := m.SenderID()
	if userID <= 0 {
		return true
	}
	allowed, cfg := checkUserForceSub(c, userID, false)
	if allowed {
		return true
	}
	deleteCmd(c, m)
	sendForceSubPrompt(c, m.ChatId, userID, firstName(c, m), cfg)
	return false
}

func ensureForceSubCB(c *td.Client, cb *td.UpdateNewCallbackQuery) bool {
	if c == nil || cb == nil || cb.SenderUserId <= 0 {
		return true
	}
	allowed, cfg := checkUserForceSub(c, cb.SenderUserId, false)
	if allowed {
		return true
	}
	targetName := strings.TrimSpace(cfg.ChannelTitle)
	if targetName == "" {
		targetName = strings.TrimSpace(cfg.Channel)
	}
	if targetName == "" {
		targetName = "the updates channel"
	}
	_ = cb.Answer(c, fmt.Sprintf("Join %s first to use this feature.", targetName), &td.CallbackAnswerOpts{ShowAlert: true})
	return false
}

func forceSubCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	if cb == nil {
		return nil
	}
	cfg := store.Instance.GetForceSubSettings()
	if !cfg.Enabled {
		_ = cb.Answer(c, "Verification complete.", nil)
		_ = c.DeleteMessages(cb.ChatId, []int64{cb.MessageId}, &td.DeleteMessagesOpts{Revoke: true})
		return nil
	}

	invalidateForceSubMemberCache(cfg.ChannelID, cb.SenderUserId)
	allowed, resolvedCfg := checkUserForceSub(c, cb.SenderUserId, true)
	if !allowed {
		targetName := strings.TrimSpace(resolvedCfg.ChannelTitle)
		if targetName == "" {
			targetName = strings.TrimSpace(resolvedCfg.Channel)
		}
		if targetName == "" {
			targetName = "the channel"
		}
		_ = cb.Answer(c, fmt.Sprintf("Not joined yet. Join %s first, then tap Verify again.", targetName), &td.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}

	_ = cb.Answer(c, "Membership verified! You are good to go.", &td.CallbackAnswerOpts{ShowAlert: false})
	verifiedHTML := "✅ <b>ᴍᴇᴍʙᴇʀsʜɪᴘ ᴠᴇʀɪꜰɪᴇᴅ</b>\n\n<blockquote>Thank you for joining! You can now use <code>/play</code>, <code>/player</code>, and all playlists.</blockquote>"
	_, _ = c.EditMessageText(cb.ChatId, cb.MessageId, verifiedHTML, &td.EditMessageTextOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           closeOnlyKeyboard(),
	})
	return nil
}

func buildForceSubAdminCard(c *td.Client, cfg store.ForceSubSettings, notice string) (string, td.ReplyMarkup) {
	statusLabel := "ᴏꜰꜰ"
	toggleBtn := "ᴛᴜʀɴ ᴏɴ"
	if cfg.Enabled {
		statusLabel = "ᴏɴ"
		toggleBtn = "ᴛᴜʀɴ ᴏꜰꜰ"
	}

	channelDisplay := "ᴜɴsᴇᴛ"
	if strings.TrimSpace(cfg.Channel) != "" {
		channelDisplay = html.EscapeString(cfg.Channel)
		if strings.TrimSpace(cfg.ChannelTitle) != "" && cfg.ChannelTitle != cfg.Channel {
			channelDisplay = fmt.Sprintf("%s (<code>%s</code>)", html.EscapeString(cfg.ChannelTitle), html.EscapeString(cfg.Channel))
		}
	} else if def := defaultForceSubTarget(); def != "" {
		channelDisplay = fmt.Sprintf("ᴅᴇꜰᴀᴜʟᴛ: <code>%s</code>", html.EscapeString(def))
	}

	idLine := "<code>ɴᴏᴛ ʀᴇsᴏʟᴠᴇᴅ</code>"
	if cfg.ChannelID < 0 {
		idLine = fmt.Sprintf("<code>%d</code>", cfg.ChannelID)
	}

	noteSection := ""
	if strings.TrimSpace(notice) != "" {
		noteSection = "\n\n" + notice
	}

	caption := fmt.Sprintf(
		"🔒 <b>ꜰᴏʀᴄᴇ-sᴜʙ sᴇᴛᴛɪɴɢs</b>\n\n"+
			"<blockquote>✦ <b>sᴛᴀᴛᴜs :-</b> <code>%s</code>\n"+
			"✦ <b>ᴄʜᴀɴɴᴇʟ :-</b> %s\n"+
			"✦ <b>ᴄʜᴀᴛ ɪᴅ :-</b> %s\n\n"+
			"• Use <code>/fsub @channel</code> to set a custom target.\n"+
			"• Use <code>/fsub off</code> to disable anytime.</blockquote>%s",
		statusLabel,
		channelDisplay,
		idLine,
		noteSection,
	)

	var rows [][]td.InlineKeyboardButton
	rows = append(rows, []td.InlineKeyboardButton{
		{
			Text: toggleBtn,
			Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_fsub_toggle")},
		},
		{
			Text: "ʀᴇꜰʀᴇsʜ",
			Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_fsub")},
		},
	})
	if strings.TrimSpace(cfg.InviteLink) != "" {
		rows = append(rows, []td.InlineKeyboardButton{
			{
				Text: "ᴏᴘᴇɴ ᴄʜᴀɴɴᴇʟ",
				Type: &td.InlineKeyboardButtonTypeUrl{Url: cfg.InviteLink},
			},
		})
	}
	rows = append(rows, []td.InlineKeyboardButton{
		{
			Text: "ʙᴀᴄᴋ",
			Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_home")},
		},
		{
			Text: "ᴄʟᴏsᴇ",
			Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
		},
	})

	return caption, &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

func forceSubCommandHandler(c *td.Client, m *td.Message) error {
	deleteCmd(c, m)
	if !isDev(c, m) {
		_, err := c.SendMessage(m.ChatId, restrictedAccessCardHTML(), &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return err
	}

	arg := strings.TrimSpace(Args(m))
	cfg := store.Instance.GetForceSubSettings()
	notice := ""

	switch strings.ToLower(arg) {
	case "":
		// Show current Force-Sub card
	case "off", "disable", "disabled", "false", "0":
		cfg.Enabled = false
		if err := store.Instance.SetForceSubSettings(cfg); err != nil {
			notice = fmt.Sprintf("⚠️ Failed to save Force-Sub state: <code>%s</code>", html.EscapeString(err.Error()))
		} else {
			notice = "✅ Force-Sub has been turned <code>ᴏꜰꜰ</code>."
		}
	case "on", "enable", "enabled", "true", "1":
		target := strings.TrimSpace(cfg.Channel)
		if target == "" {
			target = defaultForceSubTarget()
		}
		if target == "" {
			notice = "⚠️ No Force-Sub channel configured. Run <code>/fsub @channel</code> first."
		} else {
			resolved, err := resolveForceSubTarget(c, target)
			if err != nil {
				notice = fmt.Sprintf("⚠️ Could not resolve channel: <code>%s</code>", html.EscapeString(err.Error()))
			} else {
				resolved.Enabled = true
				cfg = resolved
				if err := store.Instance.SetForceSubSettings(cfg); err != nil {
					notice = fmt.Sprintf("⚠️ Failed to save Force-Sub config: <code>%s</code>", html.EscapeString(err.Error()))
				} else {
					notice = "✅ Force-Sub is now <code>ᴏɴ</code>."
				}
			}
		}
	default:
		resolved, err := resolveForceSubTarget(c, arg)
		if err != nil {
			notice = fmt.Sprintf("⚠️ %s", html.EscapeString(err.Error()))
		} else {
			resolved.Enabled = true
			cfg = resolved
			if err := store.Instance.SetForceSubSettings(cfg); err != nil {
				notice = fmt.Sprintf("⚠️ Failed to save Force-Sub channel: <code>%s</code>", html.EscapeString(err.Error()))
			} else {
				notice = "✅ Force-Sub channel updated and turned <code>ᴏɴ</code>."
			}
		}
	}

	caption, markup := buildForceSubAdminCard(c, cfg, notice)
	_, err := c.SendMessage(m.ChatId, caption, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
	return err
}
