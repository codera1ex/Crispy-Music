/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var ErrBridgeNotConfigured = errors.New("vc assistant bridge URL is not configured")

type playbackFenceKey struct{}

// WithPlaybackFence binds bridge mutations to a particular lease and playback
// generation. Lease versions are captured at acquisition and remain immutable.
func WithPlaybackFence(ctx context.Context, token string, version int64, generation uint64) context.Context {
	if token == "" {
		return ctx
	}
	return context.WithValue(ctx, playbackFenceKey{}, struct {
		token      string
		version    int64
		generation uint64
	}{token, version, generation})
}

// PlaybackFence returns the current request ownership tuple, not a new authority.
func PlaybackFence(ctx context.Context) (string, int64, uint64, bool) {
	f, ok := ctx.Value(playbackFenceKey{}).(struct {
		token      string
		version    int64
		generation uint64
	})
	return f.token, f.version, f.generation, ok
}

// PlayRequest describes a track to stream into a group's Telegram Voice Chat via an assistant.
type PlayRequest struct {
	ChatID        int64   `json:"chatId"`
	AssistantID   string  `json:"assistantId"`
	SessionString string  `json:"sessionString"`
	TrackID       string  `json:"trackId"`
	Title         string  `json:"title"`
	FilePath      string  `json:"filePath"`
	StreamURL     string  `json:"streamUrl,omitempty"`
	Duration      int32   `json:"duration"`
	PositionSec   float64 `json:"positionSec,omitempty"`
	InviteLink    string  `json:"inviteLink,omitempty"`
}

// PrepareRequest warms up an assistant session and group peer/membership ahead of playback.
type PrepareRequest struct {
	ChatID        int64  `json:"chatId"`
	AssistantID   string `json:"assistantId"`
	SessionString string `json:"sessionString"`
	InviteLink    string `json:"inviteLink,omitempty"`
}

// Preparer is an optional Driver capability for pre-joining/warming a chat while audio downloads.
type Preparer interface {
	Prepare(ctx context.Context, req PrepareRequest) error
}

// Driver abstracts the low-level Telegram Voice Chat assistant streamer (e.g. an external ntgcalls/py-tgcalls bridge).
type Driver interface {
	Play(ctx context.Context, req PlayRequest) error
	Pause(ctx context.Context, assistantID string, chatID int64) error
	Resume(ctx context.Context, assistantID string, chatID int64) error
	Unmute(ctx context.Context, assistantID string, chatID int64) error
	Seek(ctx context.Context, assistantID string, chatID int64, positionSec float64) error
	Stop(ctx context.Context, assistantID string, chatID int64) error
	Leave(ctx context.Context, assistantID string, chatID int64) error
	CheckGroupAccess(ctx context.Context, account *Account, chatID int64) error
	ParticipantCount(ctx context.Context, assistantID string, chatID int64) (int, error)
}

// BridgeDriver dispatches assistant VC operations over HTTP JSON to a configured external VC worker service.
type BridgeDriver struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

// NewBridgeDriver creates an HTTP VC bridge driver targeting baseURL.
func NewBridgeDriver(baseURL, token string) *BridgeDriver {
	return &BridgeDriver{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		httpClient: &http.Client{
			Timeout: 45 * time.Second,
		},
	}
}

func (d *BridgeDriver) Configured() bool {
	return d != nil && d.baseURL != ""
}

func (d *BridgeDriver) postJSON(ctx context.Context, path string, body any, out any) error {
	if !d.Configured() {
		return ErrBridgeNotConfigured
	}

	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if fence, ok := ctx.Value(playbackFenceKey{}).(struct {
		token      string
		version    int64
		generation uint64
	}); ok {
		req.Header.Set("X-Playback-Lease", fence.token)
		req.Header.Set("X-Playback-Version", fmt.Sprint(fence.version))
		req.Header.Set("X-Playback-Generation", fmt.Sprint(fence.generation))
	}
	if d.token != "" {
		req.Header.Set("Authorization", "Bearer "+d.token)
		req.Header.Set("X-VC-Bridge-Token", d.token)
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return readErr
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var be BridgeError
		if len(respBytes) > 0 && json.Unmarshal(respBytes, &be) == nil && (be.Message != "" || be.Code != "") {
			be.StatusCode = resp.StatusCode
			return &be
		}
		return &BridgeError{
			StatusCode: resp.StatusCode,
			Code:       fmt.Sprintf("HTTP_%d", resp.StatusCode),
			Message:    strings.TrimSpace(string(respBytes)),
		}
	}

	if out != nil {
		if len(respBytes) == 0 {
			return &BridgeError{Code: "ACK_UNCONFIRMED", Message: "empty bridge acknowledgement", StatusCode: 502}
		}
		if err := json.Unmarshal(respBytes, out); err != nil {
			return &BridgeError{Code: "ACK_UNCONFIRMED", Message: "invalid bridge acknowledgement", StatusCode: 502}
		}
	}
	return nil
}

type bridgeAck struct {
	OK          *bool   `json:"ok"`
	AssistantID string  `json:"assistantId"`
	ChatID      *int64  `json:"chatId"`
	Operation   string  `json:"operation"`
	TrackID     string  `json:"trackId"`
	Version     *int64  `json:"playbackVersion"`
	Generation  *uint64 `json:"playbackGeneration"`
}

func (d *BridgeDriver) postAck(ctx context.Context, path, operation string, body any, aid string, chatID int64, track string, fenced bool) error {
	var ack bridgeAck
	if err := d.postJSON(ctx, path, body, &ack); err != nil {
		return err
	}
	if ack.OK == nil || !*ack.OK || ack.ChatID == nil || *ack.ChatID != chatID || ack.AssistantID != aid || ack.Operation != operation || (track != "" && ack.TrackID != track) {
		return &BridgeError{Code: "ACK_UNCONFIRMED", Message: "bridge did not confirm requested operation and identity", StatusCode: 502}
	}
	if _, version, gen, ok := PlaybackFence(ctx); ok && fenced {
		if ack.Version == nil || ack.Generation == nil || *ack.Version != version || *ack.Generation != gen {
			return &BridgeError{Code: "ACK_UNCONFIRMED", Message: "bridge did not confirm requested generation", StatusCode: 502}
		}
	}
	return nil
}
func (d *BridgeDriver) Play(ctx context.Context, req PlayRequest) error {
	return d.postAck(ctx, "/vc/play", "play", req, req.AssistantID, req.ChatID, req.TrackID, true)
}
func (d *BridgeDriver) Prepare(ctx context.Context, req PrepareRequest) error {
	return d.postAck(ctx, "/vc/prepare", "prepare", req, req.AssistantID, req.ChatID, "", false)
}
func (d *BridgeDriver) Pause(ctx context.Context, aid string, id int64) error {
	return d.postAck(ctx, "/vc/pause", "pause", map[string]any{"assistantId": aid, "chatId": id}, aid, id, "", true)
}
func (d *BridgeDriver) Resume(ctx context.Context, aid string, id int64) error {
	return d.postAck(ctx, "/vc/resume", "resume", map[string]any{"assistantId": aid, "chatId": id}, aid, id, "", true)
}
func (d *BridgeDriver) Unmute(ctx context.Context, aid string, id int64) error {
	return d.postAck(ctx, "/vc/unmute", "unmute", map[string]any{"assistantId": aid, "chatId": id}, aid, id, "", true)
}
func (d *BridgeDriver) Seek(ctx context.Context, aid string, id int64, pos float64) error {
	return d.postAck(ctx, "/vc/seek", "seek", map[string]any{"assistantId": aid, "chatId": id, "positionSec": pos}, aid, id, "", true)
}
func (d *BridgeDriver) Stop(ctx context.Context, aid string, id int64) error {
	return d.postAck(ctx, "/vc/stop", "stop", map[string]any{"assistantId": aid, "chatId": id}, aid, id, "", true)
}
func (d *BridgeDriver) Leave(ctx context.Context, aid string, id int64) error {
	return d.postAck(ctx, "/vc/leave", "leave", map[string]any{"assistantId": aid, "chatId": id}, aid, id, "", true)
}
func (d *BridgeDriver) CheckGroupAccess(ctx context.Context, account *Account, id int64) error {
	if account == nil {
		return errors.New("nil assistant account")
	}
	return d.postAck(ctx, "/vc/check", "check", map[string]any{"assistantId": account.ID, "sessionString": account.SessionString, "chatId": id}, account.ID, id, "", false)
}
func (d *BridgeDriver) ParticipantCount(ctx context.Context, aid string, id int64) (int, error) {
	var resp struct {
		Count       *int   `json:"count"`
		AssistantID string `json:"assistantId"`
		ChatID      *int64 `json:"chatId"`
	}
	err := d.postJSON(ctx, "/vc/participants", map[string]any{"assistantId": aid, "chatId": id}, &resp)
	if err != nil {
		return 0, err
	}
	if resp.Count == nil || *resp.Count < 0 || resp.AssistantID != aid || resp.ChatID == nil || *resp.ChatID != id {
		return 0, &BridgeError{Code: "PARTICIPANTS_UNAVAILABLE", Message: "participant observation not confirmed", StatusCode: 502}
	}
	return *resp.Count, nil
}

// BridgeSessionInfo describes an assistant session's live Telegram profile reported by vc-bridge.
type BridgeSessionInfo struct {
	ID       string `json:"id"`
	UserID   int64  `json:"userId"`
	Username string `json:"username"`
	Name     string `json:"name"`
	Started  bool   `json:"started"`
}

// BridgeHealthInfo describes the overall health response from vc-bridge /health.
type BridgeHealthInfo struct {
	OK         bool                `json:"ok"`
	Assistants int                 `json:"assistants"`
	Started    int                 `json:"started"`
	Sessions   []BridgeSessionInfo `json:"sessions"`
}

// FetchHealth queries vc-bridge /health with configured auth headers.
func (d *BridgeDriver) FetchHealth(ctx context.Context) (*BridgeHealthInfo, error) {
	if !d.Configured() {
		return nil, ErrBridgeNotConfigured
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.baseURL+"/health", nil)
	if err != nil {
		return nil, err
	}
	if d.token != "" {
		req.Header.Set("Authorization", "Bearer "+d.token)
		req.Header.Set("X-VC-Bridge-Token", d.token)
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("bridge health returned HTTP %d", resp.StatusCode)
	}
	var payload BridgeHealthInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	return &payload, nil
}

// FetchSessionProfiles queries vc-bridge /health to resolve assistant UserIDs, usernames, and display names.
func (d *BridgeDriver) FetchSessionProfiles(ctx context.Context) ([]BridgeSessionInfo, error) {
	health, err := d.FetchHealth(ctx)
	if err != nil {
		return nil, err
	}
	return health.Sessions, nil
}
