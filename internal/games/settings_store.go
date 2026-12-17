/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	chatSettingsCollectionName = "wordgrid_chat_settings"
	MinEnabledCategories       = 3
)

const (
	DifficultyEasy   = "easy"
	DifficultyNormal = "normal"
	DifficultyHard   = "hard"

	BoardThemeAuto  = "auto"
	BoardThemeDark  = "dark"
	BoardThemeLight = "light"
)

// ChatSettings holds per-group Word Grid configuration. Changes apply to the next round.
type ChatSettings struct {
	ChatID               int64     `bson:"chat_id" json:"chat_id"`
	RoundDurationMinutes int       `bson:"round_duration_minutes" json:"round_duration_minutes"`
	Difficulty           string    `bson:"difficulty" json:"difficulty"`
	QuietInvalid         bool      `bson:"quiet_invalid" json:"quiet_invalid"`
	BoardTheme           string    `bson:"board_theme,omitempty" json:"board_theme,omitempty"`
	DisabledCategories   []string  `bson:"disabled_categories,omitempty" json:"disabled_categories,omitempty"`
	UpdatedAt            time.Time `bson:"updated_at" json:"updated_at"`
}

// DefaultChatSettings returns safe baseline settings for a group chat.
func DefaultChatSettings(chatID int64) ChatSettings {
	return ChatSettings{
		ChatID:               chatID,
		RoundDurationMinutes: 15,
		Difficulty:           DifficultyNormal,
		QuietInvalid:         false,
		BoardTheme:           BoardThemeAuto,
	}
}

func normalizeChatSettings(s ChatSettings) ChatSettings {
	switch s.RoundDurationMinutes {
	case 5, 10, 15:
	default:
		if s.RoundDurationMinutes < 5 {
			s.RoundDurationMinutes = 15
		} else if s.RoundDurationMinutes < 10 {
			s.RoundDurationMinutes = 5
		} else if s.RoundDurationMinutes < 15 {
			s.RoundDurationMinutes = 10
		} else {
			s.RoundDurationMinutes = 15
		}
	}
	switch s.Difficulty {
	case DifficultyEasy, DifficultyNormal, DifficultyHard:
	default:
		s.Difficulty = DifficultyNormal
	}
	switch s.BoardTheme {
	case BoardThemeAuto, BoardThemeDark, BoardThemeLight:
	default:
		s.BoardTheme = BoardThemeAuto
	}
	// Ensure at least MinEnabledCategories remain enabled.
	validCats := make(map[string]struct{}, len(WordCategories))
	for _, cat := range WordCategories {
		validCats[cat.Name] = struct{}{}
	}
	var filtered []string
	seen := make(map[string]struct{}, len(s.DisabledCategories))
	for _, name := range s.DisabledCategories {
		if _, ok := validCats[name]; !ok {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		if len(WordCategories)-len(filtered)-1 < MinEnabledCategories {
			break
		}
		seen[name] = struct{}{}
		filtered = append(filtered, name)
	}
	s.DisabledCategories = filtered
	return s
}

// IsCategoryDisabled reports whether catName is disabled in s.
func (s ChatSettings) IsCategoryDisabled(catName string) bool {
	for _, d := range s.DisabledCategories {
		if d == catName {
			return true
		}
	}
	return false
}

// EnabledCategoryNames returns all enabled category names for s.
func (s ChatSettings) EnabledCategoryNames() []string {
	out := make([]string, 0, len(WordCategories))
	for _, cat := range WordCategories {
		if !s.IsCategoryDisabled(cat.Name) {
			out = append(out, cat.Name)
		}
	}
	return out
}

// ChatSettingsStore manages per-group Word Grid settings with write-through caching.
type ChatSettingsStore struct {
	db   *mongo.Database
	coll *mongo.Collection

	mu    sync.RWMutex
	cache map[int64]ChatSettings
}

// NewChatSettingsStore creates a ChatSettingsStore backed by db (or in-memory if db == nil).
func NewChatSettingsStore(db *mongo.Database) *ChatSettingsStore {
	s := &ChatSettingsStore{
		db:    db,
		cache: make(map[int64]ChatSettings),
	}
	if db != nil {
		s.coll = db.Collection(chatSettingsCollectionName)
	}
	return s
}

// EnsureIndexes creates the unique chat_id index on wordgrid_chat_settings.
func (s *ChatSettingsStore) EnsureIndexes(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	_, err := s.coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "chat_id", Value: 1}},
		Options: options.Index().SetUnique(true),
	})
	return err
}

// GetSettings returns normalized settings for chatID, reading from cache then MongoDB,
// degrading gracefully to defaults when db is nil or unreachable.
func (s *ChatSettingsStore) GetSettings(ctx context.Context, chatID int64) ChatSettings {
	settings, _ := s.GetSettingsWithError(ctx, chatID)
	return settings
}

// GetSettingsWithError returns normalized settings for chatID along with any MongoDB lookup error
// (ErrNoDocuments is treated as non-error default settings).
func (s *ChatSettingsStore) GetSettingsWithError(ctx context.Context, chatID int64) (ChatSettings, error) {
	def := DefaultChatSettings(chatID)
	if s == nil || chatID == 0 {
		return def, nil
	}

	s.mu.RLock()
	cached, ok := s.cache[chatID]
	s.mu.RUnlock()
	if ok {
		return cached, nil
	}

	if s.db == nil {
		return def, nil
	}

	var doc ChatSettings
	err := s.coll.FindOne(ctx, bson.M{"chat_id": chatID}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return def, nil
		}
		slog.Warn("[WordGrid][Settings] FindOne failed; using defaults", "chat_id", chatID, "error", err)
		return def, err
	}
	doc = normalizeChatSettings(doc)
	s.mu.Lock()
	s.cache[chatID] = doc
	s.mu.Unlock()
	return doc, nil
}

// SaveSettings updates the write-through cache and persists settings to MongoDB (if configured).
// If MongoDB fails, it logs a warning and keeps the in-memory cache updated.
func (s *ChatSettingsStore) SaveSettings(ctx context.Context, settings ChatSettings) ChatSettings {
	settings = normalizeChatSettings(settings)
	settings.UpdatedAt = time.Now().UTC()
	if s == nil || settings.ChatID == 0 {
		return settings
	}

	s.mu.Lock()
	s.cache[settings.ChatID] = settings
	s.mu.Unlock()

	if s.db == nil {
		return settings
	}

	_, err := s.coll.ReplaceOne(
		ctx,
		bson.M{"chat_id": settings.ChatID},
		settings,
		options.Replace().SetUpsert(true),
	)
	if err != nil {
		slog.Warn("[WordGrid][Settings] SaveSettings failed; kept in-memory cache", "chat_id", settings.ChatID, "error", err)
	}
	return settings
}
