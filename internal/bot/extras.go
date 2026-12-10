/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/config"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/AshokShau/gotdbot"
)

func Args(m *gotdbot.Message) string {
	Messages := strings.Split(m.Text(), " ")
	if len(Messages) < 2 {
		return ""
	}
	return strings.TrimSpace(strings.Join(Messages[1:], " "))
}

func firstName(c *gotdbot.Client, m *gotdbot.Message) string {
	if m.SenderId == nil {
		return "Unknown"
	}

	if u, ok := m.SenderId.(*gotdbot.MessageSenderUser); ok {
		user, err := c.GetUser(u.UserId)
		if err != nil {
			return "Unknown"
		}
		return user.FirstName
	}

	if ch, ok := m.SenderId.(*gotdbot.MessageSenderChat); ok {
		chat, err := c.GetChat(ch.ChatId)
		if err != nil {
			return "Unknown"
		}
		return chat.Title
	}

	return "Unknown"
}

var replyOpts = &gotdbot.SendMessageOpts{
	ParseMode:             "HTML",
	DisableWebPagePreview: true,
}

// isDev checks if the user is the bot owner or a configured/persistent sudo developer.
func isDev(_ *gotdbot.Client, m *gotdbot.Message) bool {
	if m == nil {
		return false
	}
	return isDevUserID(m.SenderID())
}

func SenderID(sender gotdbot.MessageSender) int64 {
	switch s := sender.(type) {
	case *gotdbot.MessageSenderUser:
		return s.UserId
	case *gotdbot.MessageSenderChat:
		return s.ChatId
	default:
		return 0
	}
}

func resolveUserDisplayName(c *gotdbot.Client, userID int64) string {
	if c != nil && userID > 0 {
		if user, err := c.GetUser(userID); err == nil && user != nil {
			if name := strings.TrimSpace(user.FirstName); name != "" {
				return name
			}
		}
	}
	return "Listener"
}

// resolveTargetUser resolves a target user ID and display name from:
// 1) replied message, 2) text mention entity, 3) numeric user ID, or 4) @username.
func resolveTargetUser(c *gotdbot.Client, m *gotdbot.Message) (int64, string, error) {
	return resolveTargetUserWithSelf(c, m, false)
}

// resolveTargetUserAllowSelf resolves a target user without rejecting self-targeted inputs.
func resolveTargetUserAllowSelf(c *gotdbot.Client, m *gotdbot.Message) (int64, string, error) {
	return resolveTargetUserWithSelf(c, m, true)
}

func resolveTargetUserWithSelf(c *gotdbot.Client, m *gotdbot.Message, allowSelf bool) (int64, string, error) {
	if m == nil {
		return 0, "", errors.New("missing message")
	}

	var userID int64
	if m.ReplyToMessageID() != 0 {
		id, err := resolveFromReply(c, m)
		if err != nil {
			return 0, "", err
		}
		userID = id
	} else {
		for _, entity := range m.GetEntities() {
			if ent, ok := entity.Type.(*gotdbot.TextEntityTypeMentionName); ok && ent != nil && ent.UserId > 0 {
				userID = ent.UserId
				break
			}
		}

		if userID == 0 {
			args := strings.Fields(Args(m))
			if len(args) == 0 {
				return 0, "", errors.New("no target specified: reply to a message or provide a mention, user ID, or @username")
			}

			id, err := resolveFromArg(c, args[0])
			if err != nil {
				return 0, "", err
			}
			userID = id
		}
	}

	if userID <= 0 {
		return 0, "", errors.New("target must be a Telegram user")
	}

	if !allowSelf && m.SenderID() == userID {
		return 0, "", errors.New("cannot perform action on yourself")
	}

	return userID, resolveUserDisplayName(c, userID), nil
}

// getTargetUserID resolves a target user ID from a reply, mention entity, numeric ID, or @username.
func getTargetUserID(c *gotdbot.Client, m *gotdbot.Message) (int64, error) {
	id, _, err := resolveTargetUser(c, m)
	return id, err
}

// resolveFromReply extracts the sender user ID from the replied-to message.
func resolveFromReply(c *gotdbot.Client, m *gotdbot.Message) (int64, error) {
	replyMsg, err := getRepliedMessage(c, m)
	if err != nil {
		return 0, fmt.Errorf("failed to fetch replied message: %w", err)
	}

	if u, ok := replyMsg.SenderId.(*gotdbot.MessageSenderUser); ok && u != nil && u.UserId > 0 {
		return u.UserId, nil
	}

	userID := replyMsg.SenderID()
	if userID <= 0 {
		return 0, errors.New("replied message has no identifiable user sender")
	}

	return userID, nil
}

// resolveFromArg parses a user ID or @username from a raw argument string.
func resolveFromArg(c *gotdbot.Client, arg string) (int64, error) {
	if id, err := strconv.ParseInt(arg, 10, 64); err == nil {
		if id <= 0 {
			return 0, fmt.Errorf("invalid user ID: %d", id)
		}
		return id, nil
	}

	return resolveUsername(c, arg)
}

// resolveUsername looks up a Telegram username and returns its chat ID.
func resolveUsername(c *gotdbot.Client, username string) (int64, error) {
	username = strings.TrimPrefix(username, "@")
	if username == "" {
		return 0, errors.New("username cannot be empty")
	}

	chat, err := c.SearchPublicChat(username)
	if err != nil {
		return 0, fmt.Errorf("username lookup failed for %q: %w", username, err)
	}
	if chat == nil {
		return 0, fmt.Errorf("no user found for username %q", username)
	}

	return chat.Id, nil
}

// plural returns the unit with correct singular/plural form.
func plural(n int, unit string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, unit)
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// getFormattedDuration returns a human-readable string for the given duration.
func getFormattedDuration(diff time.Duration) string {
	totalSeconds := int(diff.Seconds())

	months := totalSeconds / (30 * 24 * 3600)
	remaining := totalSeconds % (30 * 24 * 3600)

	weeks := remaining / (7 * 24 * 3600)
	remaining = remaining % (7 * 24 * 3600)

	days := remaining / (24 * 3600)
	remaining = remaining % (24 * 3600)

	hours := remaining / 3600
	remaining = remaining % 3600

	minutes := remaining / 60
	seconds := remaining % 60

	var parts []string

	if months > 0 {
		parts = append(parts, plural(months, "month"))
	}
	if weeks > 0 {
		parts = append(parts, plural(weeks, "week"))
	}
	if days > 0 {
		parts = append(parts, plural(days, "day"))
	}
	if hours > 0 {
		parts = append(parts, plural(hours, "hour"))
	}
	if minutes > 0 {
		parts = append(parts, plural(minutes, "minute"))
	}
	if seconds > 0 || len(parts) == 0 {
		parts = append(parts, plural(seconds, "second"))
	}

	return strings.Join(parts, " ")
}
