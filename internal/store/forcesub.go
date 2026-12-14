/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package store

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const forceSubDocID = "force_sub"

// ForceSubSettings stores global bot-wide Force-Sub configuration.
// Enabled strictly defaults to false when unconfigured.
type ForceSubSettings struct {
	Enabled      bool   `bson:"enabled" json:"enabled"`
	Channel      string `bson:"channel,omitempty" json:"channel,omitempty"`
	ChannelID    int64  `bson:"channel_id,omitempty" json:"channelId,omitempty"`
	ChannelTitle string `bson:"channel_title,omitempty" json:"channelTitle,omitempty"`
	InviteLink   string `bson:"invite_link,omitempty" json:"inviteLink,omitempty"`
}

var (
	fallbackForceSubMu  sync.RWMutex
	fallbackForceSubCfg = ForceSubSettings{Enabled: false}
)

// NormalizeForceSubTarget validates and normalizes a Force-Sub target channel
// from @username, https://t.me/username, https://t.me/+invite, or numeric chat ID.
func NormalizeForceSubTarget(raw string) (canonical, username string, chatID int64, inviteURL string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", 0, "", errors.New("channel username, link, or chat ID is required")
	}

	if id, parseErr := strconv.ParseInt(trimmed, 10, 64); parseErr == nil {
		if id >= 0 {
			return "", "", 0, "", errors.New("channel or group ID must be negative (e.g. -1001234567890)")
		}
		return strconv.FormatInt(id, 10), "", id, "", nil
	}

	if strings.HasPrefix(trimmed, "@") {
		name := strings.TrimPrefix(trimmed, "@")
		if !isValidTelegramUsername(name) {
			return "", "", 0, "", errors.New("invalid channel username format")
		}
		return "@" + name, name, 0, "https://t.me/" + name, nil
	}

	candidate := trimmed
	if strings.HasPrefix(strings.ToLower(candidate), "t.me/") || strings.HasPrefix(strings.ToLower(candidate), "telegram.me/") {
		candidate = "https://" + candidate
	}
	if strings.HasPrefix(strings.ToLower(candidate), "https://") || strings.HasPrefix(strings.ToLower(candidate), "http://") {
		parsed, parseErr := url.Parse(candidate)
		if parseErr != nil {
			return "", "", 0, "", errors.New("invalid Telegram channel link")
		}
		host := strings.ToLower(parsed.Hostname())
		if host != "t.me" && host != "www.t.me" && host != "telegram.me" && host != "www.telegram.me" {
			return "", "", 0, "", errors.New("only t.me links or @usernames are supported")
		}
		pathPart := strings.Trim(parsed.Path, "/")
		if pathPart == "" {
			return "", "", 0, "", errors.New("incomplete Telegram link")
		}
		if strings.HasPrefix(pathPart, "+") || strings.HasPrefix(strings.ToLower(pathPart), "joinchat/") {
			return "", "", 0, "", errors.New("use a public @username or numeric -100 channel ID where the bot is admin")
		}
		seg := strings.Split(pathPart, "/")[0]
		if !isValidTelegramUsername(seg) {
			return "", "", 0, "", errors.New("invalid Telegram channel username in link")
		}
		return "@" + seg, seg, 0, "https://t.me/" + seg, nil
	}

	if isValidTelegramUsername(trimmed) {
		return "@" + trimmed, trimmed, 0, "https://t.me/" + trimmed, nil
	}

	return "", "", 0, "", errors.New("provide a valid @channel, t.me link, or -100 channel ID")
}

func isValidTelegramUsername(name string) bool {
	if len(name) < 4 || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		ch := name[i]
		isAlphaNum := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
		if !isAlphaNum && ch != '_' {
			return false
		}
	}
	return true
}

// GetForceSubSettings returns the persisted Force-Sub configuration.
// Always defaults to Enabled=false when not configured.
func (db *Database) GetForceSubSettings() ForceSubSettings {
	if db == nil {
		fallbackForceSubMu.RLock()
		cfg := fallbackForceSubCfg
		fallbackForceSubMu.RUnlock()
		return cfg
	}

	if db.forceSubCache != nil {
		if cached, ok := db.forceSubCache.Get(forceSubDocID); ok && cached != nil {
			return *cached
		}
	}

	if db.cacheDB == nil {
		fallbackForceSubMu.RLock()
		cfg := fallbackForceSubCfg
		fallbackForceSubMu.RUnlock()
		return cfg
	}

	ctx, cancel := db.ctx()
	defer cancel()

	var doc ForceSubSettings
	err := db.cacheDB.FindOne(ctx, bson.M{"_id": forceSubDocID}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			def := ForceSubSettings{Enabled: false}
			if db.forceSubCache != nil {
				copyVal := def
				db.forceSubCache.Set(forceSubDocID, &copyVal)
			}
		}
		return ForceSubSettings{Enabled: false}
	}

	if db.forceSubCache != nil {
		copyVal := doc
		db.forceSubCache.Set(forceSubDocID, &copyVal)
	}
	return doc
}

// SetForceSubSettings persists the Force-Sub configuration and refreshes the cache.
func (db *Database) SetForceSubSettings(cfg ForceSubSettings) error {
	if db == nil || db.cacheDB == nil {
		fallbackForceSubMu.Lock()
		fallbackForceSubCfg = cfg
		fallbackForceSubMu.Unlock()
		if db != nil && db.forceSubCache != nil {
			copyVal := cfg
			db.forceSubCache.Set(forceSubDocID, &copyVal)
		}
		return nil
	}

	ctx, cancel := db.ctx()
	defer cancel()

	_, err := db.cacheDB.UpdateOne(
		ctx,
		bson.M{"_id": forceSubDocID},
		bson.M{"$set": bson.M{
			"enabled":       cfg.Enabled,
			"channel":       cfg.Channel,
			"channel_id":    cfg.ChannelID,
			"channel_title": cfg.ChannelTitle,
			"invite_link":   cfg.InviteLink,
		}},
		options.UpdateOne().SetUpsert(true),
	)
	if err == nil && db.forceSubCache != nil {
		copyVal := cfg
		db.forceSubCache.Set(forceSubDocID, &copyVal)
	}
	return err
}
