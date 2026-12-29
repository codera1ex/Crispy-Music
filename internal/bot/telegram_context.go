package bot

import (
	"context"
	"errors"
	"fmt"
	"github.com/codera1ex/crispy-music/internal/web"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/stream"

	td "github.com/AshokShau/gotdbot"
)

var seenTrackedEntities = room.NewCache[bool](30 * time.Minute)

type telegramChatInstanceBinder interface {
	BindTelegramChatInstance(chatID int64, instance string) error
}

var trackingInFlight sync.Map

func persistTrackedEntity(key string, write func() error) {
	if _, ok := seenTrackedEntities.Get(key); ok {
		return
	}
	if _, busy := trackingInFlight.LoadOrStore(key, true); busy {
		return
	}
	defer trackingInFlight.Delete(key)
	if _, ok := seenTrackedEntities.Get(key); ok {
		return
	}
	if err := write(); err != nil {
		slog.Warn("[Directory] entity persistence unavailable")
		return
	}
	seenTrackedEntities.Set(key, true)
}
func trackChatAndUser(botID, chatID, userID int64) {
	db := store.Instance
	if db == nil {
		return
	}
	if chatID < 0 && chatID != botID {
		go persistTrackedEntity(fmt.Sprintf("c:%d", chatID), func() error { return db.AddChat(chatID) })
	}
	if userID > 0 && userID != botID {
		go persistTrackedEntity(fmt.Sprintf("u:%d", userID), func() error { return db.AddUser(userID) })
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
	if update != nil && update.Message != nil && update.Message.ChatId < 0 && update.Message.Content != nil {
		if strings.Contains(fmt.Sprintf("%T", update.Message.Content), "VideoChatEnded") {
			go web.StopPlayback(c, update.Message.ChatId)
		}
	}
	if update == nil || update.Message == nil {
		return td.ContinueGroups
	}
	m := update.Message
	if config.CacheChannelID != 0 && m.ChatId == config.CacheChannelID {
		stream.SyncChannelAudioMessage(context.Background(), m, config.CacheChannelID)
		return td.ContinueGroups
	}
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

func syncUpdatedCacheChannelMessage(_ *td.Client, u *td.UpdateMessageContent) error {
	if u == nil || config.CacheChannelID == 0 || u.ChatId != config.CacheChannelID {
		return td.ContinueGroups
	}
	stream.SyncChannelAudioContent(context.Background(), u.ChatId, u.MessageId, u.NewContent)
	return td.ContinueGroups
}
