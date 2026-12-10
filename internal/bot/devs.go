/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"strings"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/store"

	td "github.com/AshokShau/gotdbot"
)

func activeVcHandler(c *td.Client, m *td.Message) error {
	deleteCmd(c, m)
	if !isDev(c, m) {
		_, err := c.SendMessage(m.ChatId, restrictedAccessCardHTML(), &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return err
	}

	text, _ := buildActiveRoomsHTML(c)
	_, err := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           sudoPanelBackKeyboard(),
	})
	return err
}

func buildLoggerStatusHTML(loggerOn bool, heading string) string {
	statusLabel := "ᴏꜰꜰ"
	if config.LoggerId == 0 {
		statusLabel = "ᴜɴsᴇᴛ"
	} else if loggerOn {
		statusLabel = "ᴏɴ"
	}

	chatLine := "<code>Not configured (LOGGER_ID unset)</code>"
	if config.LoggerId != 0 {
		chatLine = fmt.Sprintf("<code>%d</code>", config.LoggerId)
	}

	return fmt.Sprintf(
		"%s\n\n"+
			"<blockquote>✦ <b>sᴛᴀᴛᴇ :-</b> <code>%s</code>\n"+
			"✦ <b>ʟᴏɢɢᴇʀ ᴄʜᴀᴛ :-</b> %s\n\n"+
			"• <code>/logger on</code> · Enable event logging\n"+
			"• <code>/logger off</code> · Disable event logging</blockquote>",
		heading,
		statusLabel,
		chatLine,
	)
}

// Handles the /logger command to toggle logger status
func loggerHandler(c *td.Client, m *td.Message) error {
	deleteCmd(c, m)
	if !isDev(c, m) {
		_, err := c.SendMessage(m.ChatId, restrictedAccessCardHTML(), &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return err
	}

	if config.LoggerId == 0 {
		text := "📝 <b>ʟᴏɢɢᴇʀ ɴᴏᴛ ᴄᴏɴꜰɪɢᴜʀᴇᴅ</b>\n\n" +
			"<blockquote>Set <code>LOGGER_ID</code> in your environment configuration to enable bot event logging.</blockquote>"
		_, err := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           sudoPanelBackKeyboard(),
		})
		return err
	}

	loggerStatus := store.Instance.GetLoggerStatus()
	args := strings.ToLower(strings.TrimSpace(Args(m)))
	if args == "" {
		text := buildLoggerStatusHTML(loggerStatus, "📝 <b>ᴇᴠᴇɴᴛ ʟᴏɢɢᴇʀ</b>")
		_, err := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           sudoPanelBackKeyboard(),
		})
		return err
	}

	switch args {
	case "enable", "on":
		_ = store.Instance.SetLoggerStatus(true)
		text := buildLoggerStatusHTML(true, "✅ <b>ʟᴏɢɢᴇʀ ᴇɴᴀʙʟᴇᴅ</b>")
		_, err := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           sudoPanelBackKeyboard(),
		})
		return err

	case "disable", "off":
		_ = store.Instance.SetLoggerStatus(false)
		text := buildLoggerStatusHTML(false, "🛑 <b>ʟᴏɢɢᴇʀ ᴅɪsᴀʙʟᴇᴅ</b>")
		_, err := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           sudoPanelBackKeyboard(),
		})
		return err

	default:
		text := buildLoggerStatusHTML(loggerStatus, "⚠️ <b>ɪɴᴠᴀʟɪᴅ ʟᴏɢɢᴇʀ ᴏᴘᴛɪᴏɴ</b>")
		_, err := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           sudoPanelBackKeyboard(),
		})
		return err
	}
}
