/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package session

import (
	"errors"
	"fmt"
	"time"
)

// EngineType identifies the single active playback engine allowed per group.
type EngineType string

const (
	EngineNone        EngineType = "none"
	EngineVCAssistant EngineType = "vc_assistant"
	EngineWebApp      EngineType = "webapp"
)

// LeaseState tracks the two-phase lock lifecycle (starting -> active).
type LeaseState string

const (
	StateIdle     LeaseState = "idle"
	StateStarting LeaseState = "starting"
	StateActive   LeaseState = "active"
)

var (
	ErrInvalidChatID     = errors.New("invalid chat id")
	ErrInvalidEngine     = errors.New("invalid playback engine")
	ErrEngineConflict    = errors.New("another playback engine holds the room lease")
	ErrVCAssistantActive = errors.New("voice chat assistant is active in this group")
	ErrWebAppActive      = errors.New("web app music session is active in this group")
	ErrVCCleanupPending  = errors.New("voice transport cleanup not confirmed")
	ErrLeaseLost         = errors.New("playback lease was lost, expired, or preempted")
)

// TrackSnapshot stores lightweight metadata about the active track for conflict UX.
type TrackSnapshot struct {
	TrackID       string `bson:"track_id,omitempty" json:"trackId,omitempty"`
	Title         string `bson:"title,omitempty" json:"title,omitempty"`
	URL           string `bson:"url,omitempty" json:"url,omitempty"`
	Duration      int32  `bson:"duration,omitempty" json:"duration,omitempty"`
	RequestedBy   string `bson:"requested_by,omitempty" json:"requestedBy,omitempty"`
	RequestedByID int64  `bson:"requested_by_id,omitempty" json:"requestedById,omitempty"`
	Thumbnail     string `bson:"thumbnail,omitempty" json:"thumbnail,omitempty"`
	Platform      string `bson:"platform,omitempty" json:"platform,omitempty"`
}

// SessionDoc represents the per-chat playback lock and engine state in MongoDB.
// No MongoDB TTL index is attached to this collection; expiry is enforced in application logic.
type SessionDoc struct {
	ChatID            int64         `bson:"_id" json:"chatId"`
	Engine            EngineType    `bson:"engine" json:"engine"`
	PendingEngine     EngineType    `bson:"pending_engine,omitempty" json:"pendingEngine,omitempty"`
	State             LeaseState    `bson:"state" json:"state"`
	OwnerBootID       string        `bson:"owner_boot_id" json:"ownerBootId"`
	LeaseToken        string        `bson:"lease_token,omitempty" json:"-"`
	AssistantID       string        `bson:"assistant_id,omitempty" json:"assistantId,omitempty"`
	VCTransportState  string        `bson:"vc_transport_state,omitempty" json:"vcTransportState,omitempty"`
	VCAttemptPending  bool          `bson:"vc_attempt_pending,omitempty" json:"vcAttemptPending,omitempty"`
	AttemptAssistant  string        `bson:"attempt_assistant,omitempty" json:"-"`
	AttemptVersion    int64         `bson:"attempt_version,omitempty" json:"-"`
	AttemptGeneration uint64        `bson:"attempt_generation,omitempty" json:"-"`
	Track             TrackSnapshot `bson:"track,omitempty" json:"track,omitempty"`
	LeaseExpiresAt    time.Time     `bson:"lease_expires_at" json:"leaseExpiresAt"`
	StartingExpiresAt time.Time     `bson:"starting_expires_at" json:"startingExpiresAt"`
	LastHeartbeatAt   time.Time     `bson:"last_heartbeat_at" json:"lastHeartbeatAt"`
	UpdatedAt         time.Time     `bson:"updated_at" json:"updatedAt"`
	Version           int64         `bson:"version" json:"version"`
}

// Physical transport ownership is independent of logical lease expiry.
const (
	VCReserved  = "reserved"
	VCPreparing = "preparing"
	VCActive    = "active"
	VCStopping  = "stopping"
	VCReleased  = "released"
)

func (d *SessionDoc) HasUnresolvedVC() bool {
	if d == nil {
		return false
	}
	if d.VCAttemptPending {
		return true
	}
	switch d.VCTransportState {
	case VCReserved, VCReleased:
		return false
	case VCPreparing, VCActive, VCStopping:
		return true
	case "":
		return d.Engine == EngineVCAssistant || d.PendingEngine == EngineVCAssistant
	default:
		return true
	}
}
func (d *SessionDoc) HasExactVC() bool {
	return d != nil && d.HasUnresolvedVC() && d.LeaseToken != "" && d.AttemptAssistant != "" && d.AttemptVersion > 0 && d.AttemptGeneration > 0
}

// EffectiveEngine returns the active/pending engine at now, returning EngineNone if expired.
func (d *SessionDoc) EffectiveEngine(now time.Time) EngineType {
	if d == nil {
		return EngineNone
	}
	if d.HasUnresolvedVC() {
		return EngineVCAssistant
	}
	if d.State == StateIdle {
		return EngineNone
	}
	if d.IsExpired(now) {
		return EngineNone
	}
	if d.State == StateStarting {
		if d.PendingEngine != "" && d.PendingEngine != EngineNone {
			return d.PendingEngine
		}
		return d.Engine
	}
	if d.Engine == "" {
		return EngineNone
	}
	return d.Engine
}

// IsExpired reports whether an active or starting lease has exceeded its application-level deadline.
func (d *SessionDoc) IsExpired(now time.Time) bool {
	if d == nil || d.State == StateIdle {
		return false
	}
	if d.State == StateStarting {
		return !d.StartingExpiresAt.IsZero() && !now.Before(d.StartingExpiresAt)
	}
	return !d.LeaseExpiresAt.IsZero() && !now.Before(d.LeaseExpiresAt)
}

// LeaseHandle identifies a caller's uncommitted or active lease ownership.
type LeaseHandle struct {
	ChatID            int64
	Engine            EngineType
	LeaseToken        string
	BootID            string
	Version           int64
	StartingExpiresAt time.Time
}

// AcquireRequest specifies parameters for acquiring a two-phase starting lock.
type AcquireRequest struct {
	ChatID                int64
	Engine                EngineType
	Track                 TrackSnapshot
	PreemptStartingWebApp bool
}

// ConflictError carries the winning session snapshot alongside a typed sentinel error.
type ConflictError struct {
	Sentinel error
	Current  *SessionDoc
}

func (e *ConflictError) Error() string {
	if e == nil {
		return ""
	}
	if e.Current != nil {
		return fmt.Sprintf("%s (engine=%s state=%s)", e.Sentinel, e.Current.Engine, e.Current.State)
	}
	return e.Sentinel.Error()
}

func (e *ConflictError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Sentinel
}
