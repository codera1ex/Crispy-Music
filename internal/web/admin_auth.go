/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"golang.org/x/time/rate"
)

const (
	adminInitDataHeader = "X-Telegram-Init-Data"
	adminMaxAuthAge     = 3600 * time.Second
	adminMaxClockSkew   = 60 * time.Second
)

// AdminRole represents the resolved authorization level of an admin Mini App user.
type AdminRole string

const (
	AdminRoleOwner AdminRole = "owner"
	AdminRoleSudo  AdminRole = "sudo"
)

// AdminUser represents the verified Telegram user extracted from initData.
type AdminUser struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name,omitempty"`
	Username  string `json:"username,omitempty"`
}

// AdminPrincipal is the authenticated admin identity and role for a request.
type AdminPrincipal struct {
	User     AdminUser `json:"user"`
	Role     AdminRole `json:"role"`
	AuthDate time.Time `json:"authDate"`
}

var (
	errAdminMissingInitData = errors.New("missing X-Telegram-Init-Data")
	errAdminMalformedData   = errors.New("malformed initData")
	errAdminMissingBotToken = errors.New("bot token is not configured")
	errAdminInvalidAuthDate = errors.New("invalid auth_date")
	errAdminExpiredAuthDate = errors.New("expired auth_date")
	errAdminFutureAuthDate  = errors.New("future auth_date exceeds clock skew")
	errAdminHashMismatch    = errors.New("initData signature mismatch")
	errAdminInvalidUser     = errors.New("missing or invalid user in initData")
	errAdminForbidden       = errors.New("admin access required")
)

// ValidateAdminInitData parses, verifies HMAC-SHA256, checks 1h replay window,
// and resolves the admin role strictly from verified initData.
func ValidateAdminInitData(initDataRaw, botToken string, now time.Time) (*AdminPrincipal, int, error) {
	initDataRaw = strings.TrimSpace(initDataRaw)
	if initDataRaw == "" {
		return nil, http.StatusUnauthorized, errAdminMissingInitData
	}
	if strings.TrimSpace(botToken) == "" {
		return nil, http.StatusUnauthorized, errAdminMissingBotToken
	}

	values, err := url.ParseQuery(initDataRaw)
	if err != nil {
		return nil, http.StatusUnauthorized, errAdminMalformedData
	}

	hashHex := strings.TrimSpace(values.Get("hash"))
	if hashHex == "" {
		return nil, http.StatusUnauthorized, errAdminHashMismatch
	}
	providedHash, err := hex.DecodeString(hashHex)
	if err != nil || len(providedHash) != sha256.Size {
		return nil, http.StatusUnauthorized, errAdminHashMismatch
	}

	authDateRaw := strings.TrimSpace(values.Get("auth_date"))
	authUnix, err := strconv.ParseInt(authDateRaw, 10, 64)
	if err != nil || authUnix <= 0 {
		return nil, http.StatusUnauthorized, errAdminInvalidAuthDate
	}
	authTime := time.Unix(authUnix, 0).UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	age := now.Sub(authTime)
	if age > adminMaxAuthAge {
		return nil, http.StatusUnauthorized, errAdminExpiredAuthDate
	}
	if age < -adminMaxClockSkew {
		return nil, http.StatusUnauthorized, errAdminFutureAuthDate
	}

	var pairs []string
	for k, vals := range values {
		if k == "hash" {
			continue
		}
		val := ""
		if len(vals) > 0 {
			val = vals[0]
		}
		pairs = append(pairs, k+"="+val)
	}
	sort.Strings(pairs)
	dataCheckString := strings.Join(pairs, "\n")

	secretMAC := hmac.New(sha256.New, []byte("WebAppData"))
	_, _ = secretMAC.Write([]byte(botToken))
	secretKey := secretMAC.Sum(nil)

	checkMAC := hmac.New(sha256.New, secretKey)
	_, _ = checkMAC.Write([]byte(dataCheckString))
	expectedHash := checkMAC.Sum(nil)

	if !hmac.Equal(providedHash, expectedHash) {
		return nil, http.StatusUnauthorized, errAdminHashMismatch
	}

	userRaw := strings.TrimSpace(values.Get("user"))
	if userRaw == "" {
		return nil, http.StatusUnauthorized, errAdminInvalidUser
	}
	var user AdminUser
	if err := json.Unmarshal([]byte(userRaw), &user); err != nil || user.ID <= 0 {
		return nil, http.StatusUnauthorized, errAdminInvalidUser
	}

	role, ok := ResolveAdminRole(user.ID)
	if !ok {
		return nil, http.StatusForbidden, errAdminForbidden
	}

	return &AdminPrincipal{
		User:     user,
		Role:     role,
		AuthDate: authTime,
	}, http.StatusOK, nil
}

// ResolveAdminRole resolves whether userID is owner or sudo.
func ResolveAdminRole(userID int64) (AdminRole, bool) {
	if userID <= 0 {
		return "", false
	}
	if config.OwnerId != 0 && userID == config.OwnerId {
		return AdminRoleOwner, true
	}
	if slices.Contains(config.DEVS, userID) {
		return AdminRoleSudo, true
	}
	return "", false
}

type adminRateBucket struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

type adminRateLimiter struct {
	mu      sync.Mutex
	buckets map[int64]*adminRateBucket
	limit   rate.Limit
	burst   int
}

func newAdminRateLimiter(r rate.Limit, burst int) *adminRateLimiter {
	return &adminRateLimiter{
		buckets: make(map[int64]*adminRateBucket),
		limit:   r,
		burst:   burst,
	}
}

func (l *adminRateLimiter) Allow(userID int64, now time.Time) bool {
	if userID <= 0 {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.buckets) > 1000 {
		cutoff := now.Add(-15 * time.Minute)
		for id, b := range l.buckets {
			if b.lastSeen.Before(cutoff) {
				delete(l.buckets, id)
			}
		}
	}

	b, ok := l.buckets[userID]
	if !ok {
		b = &adminRateBucket{
			limiter: rate.NewLimiter(l.limit, l.burst),
		}
		l.buckets[userID] = b
	}
	b.lastSeen = now
	return b.limiter.AllowN(now, 1)
}

var defaultAdminLimiter = newAdminRateLimiter(rate.Every(500*time.Millisecond), 20)

func requireAdminAuth(next func(http.ResponseWriter, *http.Request, *AdminPrincipal)) http.HandlerFunc {
	return requireAdminAuthWithOptions(http.MethodGet, false, next)
}

func requireAdminWriteAuth(next func(http.ResponseWriter, *http.Request, *AdminPrincipal)) http.HandlerFunc {
	return requireAdminAuthWithOptions(http.MethodPost, true, next)
}

func requireAdminAuthWithOptions(method string, ownerOnly bool, next func(http.ResponseWriter, *http.Request, *AdminPrincipal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			writeAdminJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}

		principal, status, err := ValidateAdminInitData(r.Header.Get(adminInitDataHeader), config.Token, time.Now())
		if err != nil {
			code := "unauthorized"
			if status == http.StatusForbidden {
				code = "forbidden"
			}
			writeAdminJSONError(w, status, code, err.Error())
			return
		}

		if ownerOnly && principal.Role != AdminRoleOwner {
			writeAdminJSONError(w, http.StatusForbidden, "owner_required", "owner role is required for control actions")
			return
		}

		if !defaultAdminLimiter.Allow(principal.User.ID, time.Now()) {
			writeAdminJSONError(w, http.StatusTooManyRequests, "rate_limited", "too many admin requests, please slow down")
			return
		}

		next(w, r, principal)
	}
}

func writeAdminJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeAdminJSONError(w http.ResponseWriter, status int, code, message string) {
	writeAdminJSON(w, status, map[string]any{
		"ok":      false,
		"code":    code,
		"error":   message,
		"message": message,
	})
}
