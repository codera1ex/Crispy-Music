/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package mafia

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	groupSettingsCollection = "mafia_group_settings"

	PhaseSpeedFast    = "fast"
	PhaseSpeedNormal  = "normal"
	PhaseSpeedRelaxed = "relaxed"
)

// GroupSettings stores per-chat Mafia lobby configuration.
type GroupSettings struct {
	ChatID                int64     `bson:"chat_id" json:"chat_id"`
	BuffsEnabled          bool      `bson:"buffs_enabled" json:"buffs_enabled"`
	NightMuteEnabled      bool      `bson:"night_mute_enabled" json:"night_mute_enabled"`
	DetectiveShootEnabled bool      `bson:"detective_shoot_enabled" json:"detective_shoot_enabled"`
	PhaseSpeed            string    `bson:"phase_speed" json:"phase_speed"`
	UpdatedAt             time.Time `bson:"updated_at" json:"updated_at"`
}

// DefaultGroupSettings returns safe default settings for a chat.
func DefaultGroupSettings(chatID int64) GroupSettings {
	return GroupSettings{
		ChatID:                chatID,
		BuffsEnabled:          true,
		NightMuteEnabled:      false,
		DetectiveShootEnabled: false,
		PhaseSpeed:            PhaseSpeedNormal,
	}
}

// NormalizePhaseSpeed clamps phase_speed to a valid preset.
func NormalizePhaseSpeed(speed string) string {
	switch speed {
	case PhaseSpeedFast, PhaseSpeedRelaxed:
		return speed
	default:
		return PhaseSpeedNormal
	}
}

// NextPhaseSpeed cycles fast -> normal -> relaxed -> fast.
func NextPhaseSpeed(speed string) string {
	switch NormalizePhaseSpeed(speed) {
	case PhaseSpeedNormal:
		return PhaseSpeedRelaxed
	case PhaseSpeedRelaxed:
		return PhaseSpeedFast
	default:
		return PhaseSpeedNormal
	}
}

// ApplyToConfig returns a copy of cfg with this GroupSettings applied.
func (s GroupSettings) ApplyToConfig(cfg Config) Config {
	cfg.BuffsEnabled = s.BuffsEnabled
	cfg.DetectiveShootEnabled = s.DetectiveShootEnabled
	switch NormalizePhaseSpeed(s.PhaseSpeed) {
	case PhaseSpeedFast:
		cfg.NightDuration = 35 * time.Second
		cfg.DayDuration = 60 * time.Second
		cfg.VoteDuration = 20 * time.Second
		cfg.DefenseDuration = 15 * time.Second
		cfg.JudgementDuration = 20 * time.Second
		cfg.KamikazeDuration = 15 * time.Second
	case PhaseSpeedRelaxed:
		cfg.NightDuration = 90 * time.Second
		cfg.DayDuration = 180 * time.Second
		cfg.VoteDuration = 45 * time.Second
		cfg.DefenseDuration = 40 * time.Second
		cfg.JudgementDuration = 40 * time.Second
		cfg.KamikazeDuration = 25 * time.Second
	default:
		def := DefaultConfig()
		cfg.NightDuration = def.NightDuration
		cfg.DayDuration = def.DayDuration
		cfg.VoteDuration = def.VoteDuration
		cfg.DefenseDuration = def.DefenseDuration
		cfg.JudgementDuration = def.JudgementDuration
		cfg.KamikazeDuration = def.KamikazeDuration
	}
	return cfg
}

// GroupSettingsStore abstracts per-group Mafia settings persistence.
type GroupSettingsStore interface {
	EnsureIndexes(ctx context.Context) error
	GetGroupSettings(ctx context.Context, chatID int64) (GroupSettings, error)
	SaveGroupSettings(ctx context.Context, s GroupSettings) error
}

// MongoGroupSettingsStore implements GroupSettingsStore using MongoDB (with in-memory fallback when db == nil).
type MongoGroupSettingsStore struct {
	db   *mongo.Database
	coll *mongo.Collection

	memMu sync.RWMutex
	mem   map[int64]GroupSettings
}

// NewGroupSettingsStore creates a MongoGroupSettingsStore (or in-memory store when db is nil).
func NewGroupSettingsStore(db *mongo.Database) *MongoGroupSettingsStore {
	s := &MongoGroupSettingsStore{
		db:  db,
		mem: make(map[int64]GroupSettings),
	}
	if db != nil {
		s.coll = db.Collection(groupSettingsCollection)
	}
	return s
}

// EnsureIndexes creates the unique chat_id index on mafia_group_settings.
func (s *MongoGroupSettingsStore) EnsureIndexes(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	idx := mongo.IndexModel{
		Keys:    bson.D{{Key: "chat_id", Value: 1}},
		Options: options.Index().SetUnique(true),
	}
	if _, err := s.coll.Indexes().CreateOne(ctx, idx); err != nil {
		return fmt.Errorf("mafia_group_settings index: %w", err)
	}
	return nil
}

// GetGroupSettings loads settings for chatID, returning DefaultGroupSettings if none exist.
func (s *MongoGroupSettingsStore) GetGroupSettings(ctx context.Context, chatID int64) (GroupSettings, error) {
	def := DefaultGroupSettings(chatID)
	if s == nil {
		return def, nil
	}
	if s.db == nil {
		s.memMu.RLock()
		cur, ok := s.mem[chatID]
		s.memMu.RUnlock()
		if !ok {
			return def, nil
		}
		cur.PhaseSpeed = NormalizePhaseSpeed(cur.PhaseSpeed)
		return cur, nil
	}
	var out GroupSettings
	err := s.coll.FindOne(ctx, bson.M{"chat_id": chatID}).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return def, nil
	}
	if err != nil {
		return def, err
	}
	out.PhaseSpeed = NormalizePhaseSpeed(out.PhaseSpeed)
	return out, nil
}

// SaveGroupSettings persists settings for s.ChatID.
func (s *MongoGroupSettingsStore) SaveGroupSettings(ctx context.Context, gs GroupSettings) error {
	if s == nil {
		return ErrStoreNil
	}
	gs.PhaseSpeed = NormalizePhaseSpeed(gs.PhaseSpeed)
	gs.UpdatedAt = time.Now().UTC()
	if s.db == nil {
		s.memMu.Lock()
		s.mem[gs.ChatID] = gs
		s.memMu.Unlock()
		return nil
	}
	_, err := s.coll.UpdateOne(
		ctx,
		bson.M{"chat_id": gs.ChatID},
		bson.M{"$set": gs},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}
