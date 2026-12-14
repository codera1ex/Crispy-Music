package bot

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"

	td "github.com/AshokShau/gotdbot"
)

var seenTrackedEntities = room.NewCache[bool](30 * time.Minute)

type telegramChatInstanceBinder interface {
	BindTelegramChatInstance(chatID int64, instance string) error
}

func trackChatAndUser(botID, chatID, userID int64) {
	if store.Instance == nil {
		return
	}
	if chatID < 0 && chatID != botID {
		key := fmt.Sprintf("c:%d", chatID)
		if _, ok := seenTrackedEntities.Get(key); !ok {
			seenTrackedEntities.Set(key, true)
			go func(id int64) { _ = store.Instance.AddChat(id) }(chatID)
		}
	}
	if userID > 0 && userID != botID {
		key := fmt.Sprintf("u:%d", userID)
		if _, ok := seenTrackedEntities.Get(key); !ok {
			seenTrackedEntities.Set(key, true)
			go func(id int64) { _ = store.Instance.AddUser(id) }(userID)
		}
	}
}

func rememberTelegramChatContext(cb *td.UpdateNewCallbackQuery, binder telegramChatInstanceBinder) error {
	if cb == nil || cb.ChatId >= 0 || cb.ChatInstance == 0 {
		return nil
	}
	if binder == nil {
		return errors.New("chat_binding_unavailable")
	}

	return binder.BindTelegramChatInstance(cb.ChatId, strconv.FormatInt(cb.ChatInstance, 10))
}

func recordTelegramChatContext(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	if cb != nil {
		var botID int64
		if c != nil && c.Me() != nil {
			botID = c.Me().Id
		}
		trackChatAndUser(botID, cb.ChatId, cb.SenderUserId)
	}

	if err := rememberTelegramChatContext(cb, store.Instance); err != nil {
		c.Logger.Warn("Unable to save Telegram chat context", "chat_id", cb.ChatId, "reason", "chat_binding_failed")
	}

	return td.ContinueGroups
}

func recordIncomingMessageActivity(c *td.Client, update *td.UpdateNewMessage) error {
	if update == nil || update.Message == nil {
		return td.ContinueGroups
	}
	m := update.Message
	if m.IsOutgoing {
		return td.ContinueGroups
	}
	var botID int64
	if c != nil && c.Me() != nil {
		botID = c.Me().Id
	}
	trackChatAndUser(botID, m.ChatId, m.SenderID())
	return td.ContinueGroups
}
