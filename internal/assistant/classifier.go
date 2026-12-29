/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package assistant

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ErrorKind classifies failures from assistant / Voice Chat operations.
type ErrorKind string

const (
	ErrKindNone                ErrorKind = "none"
	ErrKindTransient           ErrorKind = "transient"
	ErrKindVerifiedRestriction ErrorKind = "verified_restriction"
	ErrKindAmbiguous           ErrorKind = "ambiguous"
)

// ClassifiedError carries structured classification metadata.
type ClassifiedError struct {
	Kind       ErrorKind
	Code       string
	Reason     string
	RetryAfter time.Duration
	Err        error
}

func (e *ClassifiedError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("%s: %s", e.Kind, e.Reason)
}

func (e *ClassifiedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// BridgeError represents an explicit structured error returned by a VC driver or TDLib layer.
type BridgeError struct {
	Code            string `json:"code,omitempty"`
	Message         string `json:"error,omitempty"`
	StatusCode      int    `json:"statusCode,omitempty"`
	RetryAfterSec   int    `json:"retryAfter,omitempty"`
	GroupRestricted bool   `json:"groupRestricted,omitempty"`
}

func (e *BridgeError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" && e.Message != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

var floodWaitRegex = regexp.MustCompile(`(?i)(?:flood_wait|floodwait|retry[_\s-]?after)[:_\s]+(\d+)`)

// ClassifyError strictly separates transient / ambiguous errors from verified group-specific restrictions.
// Network timeouts, flood waits, HTTP 5xx, and generic/ambiguous failures NEVER produce ErrKindVerifiedRestriction.
func ClassifyError(err error) ClassifiedError {
	if err == nil {
		return ClassifiedError{Kind: ErrKindNone}
	}

	var preClassified *ClassifiedError
	if errors.As(err, &preClassified) && preClassified != nil {
		return *preClassified
	}

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return ClassifiedError{
			Kind:   ErrKindTransient,
			Code:   "TIMEOUT",
			Reason: "request timed out or was canceled",
			Err:    err,
		}
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		return ClassifiedError{
			Kind:   ErrKindTransient,
			Code:   "NETWORK_ERROR",
			Reason: netErr.Error(),
			Err:    err,
		}
	}

	var bridgeErr *BridgeError
	if errors.As(err, &bridgeErr) && bridgeErr != nil {
		upperCode := strings.ToUpper(strings.TrimSpace(bridgeErr.Code))
		msg := bridgeErr.Message + " " + bridgeErr.Code
		retry := extractRetryAfter(msg, bridgeErr.RetryAfterSec)
		if retry > 0 || bridgeErr.StatusCode == 429 || bridgeErr.StatusCode >= 500 {
			return ClassifiedError{
				Kind:       ErrKindTransient,
				Code:       coalesceCode(upperCode, "TRANSIENT_BRIDGE"),
				Reason:     bridgeErr.Error(),
				RetryAfter: retry,
				Err:        err,
			}
		}
		if isTransientText(msg) {
			return ClassifiedError{
				Kind:       ErrKindTransient,
				Code:       coalesceCode(upperCode, "TRANSIENT"),
				Reason:     bridgeErr.Error(),
				RetryAfter: retry,
				Err:        err,
			}
		}
		if isVerifiedRestrictionCode(upperCode) || (bridgeErr.GroupRestricted && !isAmbiguousCode(upperCode)) {
			return ClassifiedError{
				Kind:   ErrKindVerifiedRestriction,
				Code:   coalesceCode(upperCode, "GROUP_RESTRICTED"),
				Reason: bridgeErr.Error(),
				Err:    err,
			}
		}
		return ClassifiedError{
			Kind:   ErrKindAmbiguous,
			Code:   coalesceCode(upperCode, "AMBIGUOUS"),
			Reason: bridgeErr.Error(),
			Err:    err,
		}
	}

	msg := err.Error()
	if retry := extractRetryAfter(msg, 0); retry > 0 || isTransientText(msg) {
		code := "TRANSIENT"
		if retry > 0 {
			code = "FLOOD_WAIT"
		}
		return ClassifiedError{
			Kind:       ErrKindTransient,
			Code:       code,
			Reason:     msg,
			RetryAfter: retry,
			Err:        err,
		}
	}

	if code := matchVerifiedRestrictionText(msg); code != "" {
		return ClassifiedError{
			Kind:   ErrKindVerifiedRestriction,
			Code:   code,
			Reason: msg,
			Err:    err,
		}
	}

	return ClassifiedError{
		Kind:   ErrKindAmbiguous,
		Code:   "AMBIGUOUS",
		Reason: msg,
		Err:    err,
	}
}

func coalesceCode(primary, fallback string) string {
	if primary != "" {
		return primary
	}
	return fallback
}

func extractRetryAfter(msg string, explicitSec int) time.Duration {
	if explicitSec > 0 {
		return time.Duration(explicitSec) * time.Second
	}
	if m := floodWaitRegex.FindStringSubmatch(msg); len(m) == 2 {
		if sec, err := strconv.Atoi(m[1]); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return 0
}

func isTransientText(msg string) bool {
	upper := strings.ToUpper(msg)
	transientTokens := []string{
		"FLOOD_WAIT",
		"FLOODWAIT",
		"TOO MANY REQUESTS",
		"SLOWMODE_WAIT",
		"TIMEOUT",
		"TIMED OUT",
		"DEADLINE EXCEEDED",
		"CONNECTION RESET",
		"CONNECTION REFUSED",
		"TEMPORARILY UNAVAILABLE",
		"TRY AGAIN LATER",
		"EOF",
		"BROKEN PIPE",
		"SERVICE UNAVAILABLE",
		"BAD GATEWAY",
		"GATEWAY TIMEOUT",
		"RPC_CALL_FAIL",
		"INTERNAL_SERVER_ERROR",
		"TELEGRAMSERVERERROR",
		"TELEGRAM_SERVER_ERROR",
		"HTTP 429",
		"HTTP 500",
		"HTTP 502",
		"HTTP 503",
		"HTTP 504",
	}
	for _, token := range transientTokens {
		if strings.Contains(upper, token) {
			return true
		}
	}
	return false
}

var verifiedRestrictionTokens = []string{
	"USER_BANNED_IN_CHAT",
	"USER_BANNED_IN_CHANNEL",
	"PARTICIPANT_BANNED",
	"KICKED_FROM_CHAT",
	"USER_KICKED",
	"CHANNEL_PRIVATE",
	"CHAT_WRITE_FORBIDDEN",
	"CHAT_SEND_MEDIA_FORBIDDEN",
	"GROUPCALL_FORBIDDEN",
	"VOICECHAT_FORBIDDEN",
	"INVITE_FORBIDDEN_FOR_ASSISTANT",
	"ASSISTANT_BANNED",
}

func isVerifiedRestrictionCode(upperCode string) bool {
	if upperCode == "" {
		return false
	}
	for _, token := range verifiedRestrictionTokens {
		if upperCode == token {
			return true
		}
	}
	return false
}

func isAmbiguousCode(upperCode string) bool {
	return upperCode == "" || upperCode == "UNKNOWN" || upperCode == "AMBIGUOUS" || upperCode == "FAILED"
}

func matchVerifiedRestrictionText(msg string) string {
	upper := strings.ToUpper(msg)
	for _, token := range verifiedRestrictionTokens {
		if strings.Contains(upper, token) {
			return token
		}
	}
	return ""
}

// ClassifyVCFailure classifies a VC failure into high-level categories:
// "banned", "kicked", "offline", or "vc_unavailable".
func ClassifyVCFailure(err error) string {
	if err == nil {
		return ""
	}
	c := ClassifyError(err)
	upper := strings.ToUpper(c.Code + " " + c.Reason + " " + err.Error())
	switch {
	case strings.Contains(upper, "INVITE_HASH_EXPIRED"), strings.Contains(upper, "INVITE_HASH_INVALID"), strings.Contains(upper, "INVITEHASHEXPIRED"), strings.Contains(upper, "INVITEHASHINVALID"):
		return "invite_invalid"
	case strings.Contains(upper, "USER_BANNED_IN_CHAT"),
		strings.Contains(upper, "USER_BANNED_IN_CHANNEL"),
		strings.Contains(upper, "PARTICIPANT_BANNED"),
		strings.Contains(upper, "ASSISTANT_BANNED"):
		return "banned"
	case strings.Contains(upper, "KICKED_FROM_CHAT"),
		strings.Contains(upper, "USER_KICKED"):
		return "kicked"
	case strings.Contains(upper, "CHAT_WRITE_FORBIDDEN"), strings.Contains(upper, "VOICE_MESSAGES_FORBIDDEN"):
		return "permission_denied"
	case strings.Contains(upper, "TELEGRAMSERVERERROR"),
		strings.Contains(upper, "TELEGRAM_SERVER_ERROR"):
		return "telegram_server_error"
	case c.Kind == ErrKindTransient,
		strings.Contains(upper, "ASSISTANT_NOT_FOUND"),
		strings.Contains(upper, "BRIDGE_UNAVAILABLE"),
		strings.Contains(upper, "CONNECTION REFUSED"),
		strings.Contains(upper, "TIMEOUT"),
		strings.Contains(upper, "FLOOD_WAIT"):
		return "offline"
	default:
		return "vc_unavailable"
	}
}
