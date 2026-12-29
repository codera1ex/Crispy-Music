/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/codera1ex/crispy-music/internal/utils"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Chats represents a chat document in the database.
type Chats struct {
	ID                 int64  `bson:"_id"`
	AdminPlay          bool   `bson:"admin_play"`
	AdminMode          string `bson:"admin_mode"`
	CmdDelete          bool   `bson:"cmd_delete"`
	AutoDelete         bool   `bson:"auto_delete"`
	AutoDeleteMinutes  int    `bson:"auto_delete_minutes"`
	ChatEnabled        bool   `bson:"chat_enabled"`
	ChatCooldown       int    `bson:"chat_cooldown"`
	WebAppChatInstance string `bson:"webapp_chat_instance,omitempty"`
}

// getChat retrieves a chat's data from the cache or database.
func (db *Database) getChat(chatID int64) (*Chats, error) {
	if db == nil {
		return nil, nil
	}
	key := toKey(chatID)
	if cached, ok := db.chatCache.Get(key); ok {
		return cached, nil
	}
	if db.chatDB == nil {
		return nil, nil
	}

	var chat Chats
	var err error

	ctx, cancel := db.ctx()
	defer cancel()

	for range 3 {
		err = db.chatDB.FindOne(ctx, bson.M{"_id": chatID}).Decode(&chat)
		if err == nil {
			break
		}
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}

		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		time.Sleep(100 * time.Millisecond)
	}

	if err != nil {
		slog.Info("[DB] An error occurred while getting the chat", "error", err)
		return nil, err
	}

	db.chatCache.Set(key, &chat)
	return &chat, nil
}

// AddChat adds a new group chat to the database if it does not already exist.
func (db *Database) AddChat(chatID int64) error {
	if db == nil || db.chatDB == nil || chatID >= 0 {
		return fmt.Errorf("group directory unavailable or invalid ID")
	}
	chat, _ := db.getChat(chatID)
	if chat != nil {
		return nil // Chat already exists.
	}

	ctx, cancel := db.ctx()
	defer cancel()

	_, err := db.chatDB.UpdateOne(ctx, bson.M{"_id": chatID}, bson.M{"$setOnInsert": bson.M{}}, options.UpdateOne().SetUpsert(true))
	if err == nil {
		if db.chatCache != nil {
			db.chatCache.Set(toKey(chatID), &Chats{ID: chatID})
		}
		slog.Info("[DB] A new chat has been added", "id", chatID)
	}
	return err
}

// DeleteChat removes a group chat from both the database and cache.
func (db *Database) DeleteChat(chatID int64) error {
	if db == nil {
		return nil
	}
	if db.chatDB != nil {
		ctx, cancel := db.ctx()
		defer cancel()
		if _, err := db.chatDB.DeleteOne(ctx, bson.M{"_id": chatID}); err != nil {
			return err
		}
	}
	if db.chatCache != nil {
		db.chatCache.Delete(toKey(chatID))
	}
	return nil
}

func (db *Database) GetChatEnabled(chatID int64) bool {
	chat, _ := db.getChat(chatID)
	if chat == nil {
		return false
	}
	return chat.ChatEnabled
}

func (db *Database) SetChatEnabled(chatID int64, enabled bool) error {
	ctx, cancel := db.ctx()
	defer cancel()

	_, err := db.chatDB.UpdateOne(ctx, bson.M{"_id": chatID}, bson.M{"$set": bson.M{"chat_enabled": enabled}}, options.UpdateOne().SetUpsert(true))
	if err == nil {
		db.chatCache.Delete(toKey(chatID))
	}
	return err
}

func (db *Database) GetChatCooldown(chatID int64) int {
	chat, _ := db.getChat(chatID)
	if chat == nil {
		return 0
	}
	return min(60, max(0, chat.ChatCooldown))
}

func (db *Database) SetChatCooldown(chatID int64, cooldown int) error {
	ctx, cancel := db.ctx()
	defer cancel()

	_, err := db.chatDB.UpdateOne(ctx, bson.M{"_id": chatID}, bson.M{"$set": bson.M{"chat_cooldown": cooldown}}, options.UpdateOne().SetUpsert(true))
	if err == nil {
		db.chatCache.Delete(toKey(chatID))
	}
	return err
}

func (db *Database) GetPlayMode(chatID int64) bool {
	chat, _ := db.getChat(chatID)
	if chat == nil {
		return false
	}
	return chat.AdminPlay
}

func (db *Database) SetPlayMode(chatID int64, adminPlay bool) error {
	ctx, cancel := db.ctx()
	defer cancel()

	_, err := db.chatDB.UpdateOne(ctx, bson.M{"_id": chatID}, bson.M{"$set": bson.M{"admin_play": adminPlay}}, options.UpdateOne().SetUpsert(true))
	if err == nil {
		db.chatCache.Delete(toKey(chatID))
	}
	return err
}

func (db *Database) GetAdminMode(chatID int64) string {
	chat, _ := db.getChat(chatID)
	if chat == nil || chat.AdminMode == "" {
		return utils.Everyone
	}
	return chat.AdminMode
}

func (db *Database) SetAdminMode(chatID int64, adminMode string) error {
	ctx, cancel := db.ctx()
	defer cancel()

	_, err := db.chatDB.UpdateOne(ctx, bson.M{"_id": chatID}, bson.M{"$set": bson.M{"admin_mode": adminMode}}, options.UpdateOne().SetUpsert(true))
	if err == nil {
		db.chatCache.Delete(toKey(chatID))
	}
	return err
}

func (db *Database) GetCmdDelete(chatID int64) bool {
	chat, _ := db.getChat(chatID)
	if chat == nil {
		return false
	}
	return chat.CmdDelete
}

func (db *Database) SetCmdDelete(chatID int64, cmdDelete bool) error {
	ctx, cancel := db.ctx()
	defer cancel()

	_, err := db.chatDB.UpdateOne(ctx, bson.M{"_id": chatID}, bson.M{"$set": bson.M{"cmd_delete": cmdDelete}}, options.UpdateOne().SetUpsert(true))
	if err == nil {
		db.chatCache.Delete(toKey(chatID))
	}
	return err
}

func parseNumericID(v any) int64 {
	switch val := v.(type) {
	case int64:
		return val
	case int32:
		return int64(val)
	case int:
		return int64(val)
	case float64:
		if val == float64(int64(val)) {
			return int64(val)
		}
	case string:
		if id, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
			return id
		}
	}
	return 0
}

func extractEntityID(primary any, legacy int64) int64 {
	if id := parseNumericID(primary); id != 0 {
		return id
	}
	return legacy
}

func filterUniqueIDs(ids []int64, keep func(int64) bool, exclude ...int64) []int64 {
	if len(ids) == 0 {
		return nil
	}
	excluded := make(map[int64]struct{}, len(exclude))
	for _, id := range exclude {
		if id != 0 {
			excluded[id] = struct{}{}
		}
	}
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id == 0 || !keep(id) {
			continue
		}
		if _, skip := excluded[id]; skip {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// FilterUniqueGroupIDs returns sorted, deduplicated negative Telegram group/supergroup IDs.
func FilterUniqueGroupIDs(ids []int64, exclude ...int64) []int64 {
	return filterUniqueIDs(ids, func(id int64) bool { return id < 0 }, exclude...)
}

// FilterUniqueUserIDs returns sorted, deduplicated positive Telegram user IDs.
func FilterUniqueUserIDs(ids []int64, exclude ...int64) []int64 {
	return filterUniqueIDs(ids, func(id int64) bool { return id > 0 }, exclude...)
}

func (db *Database) GetAllChats() ([]int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return db.directoryChats(ctx, true)
}
func (db *Database) directoryChats(ctx context.Context, refresh bool) ([]int64, error) {
	if db == nil || db.chatDB == nil {
		return nil, nil
	}

	cursor, err := db.chatDB.Find(ctx, bson.M{})
	if err != nil {
		return nil, err
	}
	defer func(cursor *mongo.Cursor, parent context.Context) {
		cCtx, cCancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
		defer cCancel()
		if err := cursor.Close(cCtx); err != nil {
			slog.Warn("[DB] Failed closing chats cursor", "error", err)
		}
	}(cursor, ctx)

	// The old removal path deleted departed chat records. Keep the historical
	// record now, but preserve its previous exclusion from directory consumers.
	// This can only remove confirmed inactive IDs from the existing list.
	var membership map[int64]directoryMembershipRecord
	if refresh {
		membership, err = db.membershipStates(ctx)
		if err != nil {
			return nil, err
		}
	}
	seen := make(map[int64]struct{})
	var chats []int64
	for cursor.Next(ctx) {
		var raw struct {
			RawID              any    `bson:"_id"`
			LegacyChatID       int64  `bson:"chat_id"`
			AdminPlay          bool   `bson:"admin_play"`
			AdminMode          string `bson:"admin_mode"`
			CmdDelete          bool   `bson:"cmd_delete"`
			AutoDelete         bool   `bson:"auto_delete"`
			AutoDeleteMinutes  int    `bson:"auto_delete_minutes"`
			ChatEnabled        bool   `bson:"chat_enabled"`
			ChatCooldown       int    `bson:"chat_cooldown"`
			WebAppChatInstance string `bson:"webapp_chat_instance,omitempty"`
		}
		if err := cursor.Decode(&raw); err != nil {
			return nil, fmt.Errorf("invalid chat directory record: %w", err)
		}
		chatID := extractEntityID(raw.RawID, raw.LegacyChatID)
		if chatID >= 0 || (refresh && membership[chatID].State == DirectoryInactive) {
			continue
		}
		if _, dup := seen[chatID]; dup {
			continue
		}
		seen[chatID] = struct{}{}
		chats = append(chats, chatID)
		if refresh && db.chatCache != nil {
			doc := Chats{
				ID:                 chatID,
				AdminPlay:          raw.AdminPlay,
				AdminMode:          raw.AdminMode,
				CmdDelete:          raw.CmdDelete,
				AutoDelete:         raw.AutoDelete,
				AutoDeleteMinutes:  raw.AutoDeleteMinutes,
				ChatEnabled:        raw.ChatEnabled,
				ChatCooldown:       raw.ChatCooldown,
				WebAppChatInstance: raw.WebAppChatInstance,
			}
			db.chatCache.Set(toKey(chatID), &doc)
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	slices.Sort(chats)
	return chats, nil
}
