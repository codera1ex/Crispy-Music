/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package store

import (
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// GetLoggerStatus retrieves the logger status for a given bot.
func (db *Database) GetLoggerStatus() bool {
	if db == nil {
		return false
	}
	if db.loggerCache != nil {
		if cached, ok := db.loggerCache.Get("logger"); ok {
			return cached
		}
	}
	if db.cacheDB == nil {
		return false
	}

	ctx, cancel := db.ctx()
	defer cancel()

	var doc struct {
		Status bool `bson:"status"`
	}
	err := db.cacheDB.FindOne(ctx, bson.M{"_id": "logger"}).Decode(&doc)
	if err != nil {
		return false
	}
	if db.loggerCache != nil {
		db.loggerCache.Set("logger", doc.Status)
	}
	return doc.Status
}

// SetLoggerStatus enables or disables the logger for a bot.
func (db *Database) SetLoggerStatus(status bool) error {
	if db == nil || db.cacheDB == nil {
		return nil
	}
	ctx, cancel := db.ctx()
	defer cancel()
	_, err := db.cacheDB.UpdateOne(ctx,
		bson.M{"_id": "logger"},
		bson.M{"$set": bson.M{"status": status}},
		options.UpdateOne().SetUpsert(true),
	)
	if err == nil && db.loggerCache != nil {
		db.loggerCache.Set("logger", status)
	}
	return err
}
