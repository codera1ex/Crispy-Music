/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	AuditStatusOK     = "ok"
	AuditStatusFailed = "failed"
	AuditStatusDenied = "denied"

	defaultAuditLimit = 50
	maxAuditLimit     = 100
)

// AdminAuditLog represents a persisted admin control action in admin_audit_logs.
type AdminAuditLog struct {
	ID            string         `bson:"_id" json:"id"`
	TS            time.Time      `bson:"ts" json:"ts"`
	ActorID       int64          `bson:"actor_id" json:"actorId"`
	ActorUsername string         `bson:"actor_username" json:"actorUsername"`
	Action        string         `bson:"action" json:"action"`
	Target        string         `bson:"target" json:"target"`
	Params        map[string]any `bson:"params,omitempty" json:"params,omitempty"`
	Status        string         `bson:"status" json:"status"`
	Error         string         `bson:"error,omitempty" json:"error,omitempty"`
	RequestID     string         `bson:"request_id,omitempty" json:"requestId,omitempty"`
}

// AuditLogFilter controls pagination and filtering for ListAuditLogs.
type AuditLogFilter struct {
	Limit   int
	Action  string
	Status  string
	ActorID int64
	Query   string
	Before  *time.Time
}

var auditSensitiveFragments = []string{
	"token",
	"secret",
	"password",
	"passwd",
	"api_key",
	"apikey",
	"mongo_uri",
	"mongouri",
	"session",
	"cookie",
	"authorization",
	"init_data",
	"initdata",
	"bearer",
	"private_key",
}

func isAuditSensitiveKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	for _, frag := range auditSensitiveFragments {
		if strings.Contains(lower, frag) {
			return true
		}
	}
	return false
}

// SanitizeAuditParams returns a deep-sanitized copy of params with secrets redacted.
func SanitizeAuditParams(params map[string]any) map[string]any {
	if len(params) == 0 {
		return nil
	}
	out := make(map[string]any, len(params))
	for k, v := range params {
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		if isAuditSensitiveKey(key) {
			out[key] = "[REDACTED]"
			continue
		}
		switch tv := v.(type) {
		case string:
			if len(tv) > 300 {
				tv = tv[:300] + "..."
			}
			out[key] = tv
		case map[string]any:
			out[key] = SanitizeAuditParams(tv)
		default:
			out[key] = v
		}
	}
	return out
}

func newAuditID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("aud_%d", time.Now().UTC().UnixNano())
	}
	return "aud_" + hex.EncodeToString(b[:])
}

func normalizeAuditEntry(entry AdminAuditLog) AdminAuditLog {
	if entry.ID == "" {
		entry.ID = newAuditID()
	}
	if entry.TS.IsZero() {
		entry.TS = time.Now().UTC()
	} else {
		entry.TS = entry.TS.UTC()
	}
	entry.ActorUsername = strings.TrimSpace(entry.ActorUsername)
	entry.Action = strings.TrimSpace(entry.Action)
	entry.Target = strings.TrimSpace(entry.Target)
	entry.RequestID = strings.TrimSpace(entry.RequestID)
	entry.Params = SanitizeAuditParams(entry.Params)
	if len(entry.Error) > 500 {
		entry.Error = entry.Error[:500] + "..."
	}
	switch entry.Status {
	case AuditStatusOK, AuditStatusFailed, AuditStatusDenied:
	default:
		if entry.Error != "" {
			entry.Status = AuditStatusFailed
		} else {
			entry.Status = AuditStatusOK
		}
	}
	return entry
}

// ClampAuditLimit normalizes limit to [1, 100] with default 50.
func ClampAuditLimit(limit int) int {
	if limit <= 0 {
		return defaultAuditLimit
	}
	if limit > maxAuditLimit {
		return maxAuditLimit
	}
	return limit
}

// RecordAudit writes an audit log entry to MongoDB with a bounded 3s timeout.
// Logging failures are logged as warnings and returned so callers never crash.
func RecordAudit(ctx context.Context, entry AdminAuditLog) error {
	if Instance == nil {
		return errors.New("database store is not initialized")
	}
	return Instance.RecordAudit(ctx, entry)
}

// RecordAudit writes an audit log entry to admin_audit_logs with a bounded 3s timeout.
func (db *Database) RecordAudit(ctx context.Context, entry AdminAuditLog) error {
	if db == nil || db.auditDB == nil {
		return errors.New("audit collection is not initialized")
	}
	normalized := normalizeAuditEntry(entry)

	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	writeCtx, cancel := context.WithTimeout(base, 3*time.Second)
	defer cancel()

	if _, err := db.auditDB.InsertOne(writeCtx, normalized); err != nil {
		slog.Warn("[AdminAudit] Failed to record audit entry",
			"action", normalized.Action,
			"actor_id", normalized.ActorID,
			"status", normalized.Status,
			"error", err,
		)
		return err
	}
	return nil
}

// ListAuditLogs queries admin_audit_logs ordered newest-first with optional filters and cursor.
func (db *Database) ListAuditLogs(ctx context.Context, f AuditLogFilter) ([]AdminAuditLog, string, error) {
	if db == nil || db.auditDB == nil {
		return []AdminAuditLog{}, "", nil
	}
	limit := ClampAuditLimit(f.Limit)
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = db.ctx()
		defer cancel()
	}

	filter := bson.M{}
	if act := strings.TrimSpace(f.Action); act != "" {
		filter["action"] = act
	}
	if st := strings.TrimSpace(f.Status); st != "" {
		filter["status"] = st
	}
	if f.ActorID > 0 {
		filter["actor_id"] = f.ActorID
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		if len(q) > 120 {
			q = q[:120]
		}
		escaped := regexp.QuoteMeta(q)
		re := bson.M{"$regex": escaped, "$options": "i"}
		filter["$or"] = bson.A{
			bson.M{"action": re},
			bson.M{"target": re},
			bson.M{"request_id": re},
		}
	}
	if f.Before != nil && !f.Before.IsZero() {
		filter["ts"] = bson.M{"$lt": f.Before.UTC()}
	}

	opts := options.Find().
		SetSort(bson.D{{Key: "ts", Value: -1}, {Key: "_id", Value: -1}}).
		SetLimit(int64(limit))

	cursor, err := db.auditDB.Find(ctx, filter, opts)
	if err != nil {
		return nil, "", err
	}
	defer func(c *mongo.Cursor, parent context.Context) {
		cCtx, cCancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
		defer cCancel()
		if closeErr := c.Close(cCtx); closeErr != nil {
			slog.Warn("[AdminAudit] Failed closing audit cursor", "error", closeErr)
		}
	}(cursor, ctx)

	var items []AdminAuditLog
	if err := cursor.All(ctx, &items); err != nil {
		return nil, "", err
	}
	if items == nil {
		items = []AdminAuditLog{}
	}

	nextBefore := ""
	if len(items) == limit {
		nextBefore = items[len(items)-1].TS.UTC().Format(time.RFC3339Nano)
	}
	return items, nextBefore, nil
}

// CacheIndexCount returns the total number of indexed entries in the VPS file cache index.
func (db *Database) CacheIndexCount() int {
	if db == nil || db.cacheIndex == nil {
		return 0
	}
	db.cacheIndex.mu.RLock()
	defer db.cacheIndex.mu.RUnlock()
	return len(db.cacheIndex.byKey)
}
