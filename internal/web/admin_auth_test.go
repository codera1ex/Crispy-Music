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
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
)

func buildSignedInitData(t *testing.T, botToken string, userID int64, authDate time.Time) string {
	t.Helper()
	userJSON := fmt.Sprintf(`{"id":%d,"first_name":"Admin","username":"admin_user"}`, userID)
	params := map[string]string{
		"auth_date": strconv.FormatInt(authDate.Unix(), 10),
		"query_id":  "AAHdF6IQAAAAAN0XohDhrOrc",
		"user":      userJSON,
	}
	var pairs []string
	for k, v := range params {
		pairs = append(pairs, k+"="+v)
	}
	sort.Strings(pairs)
	dataCheckString := strings.Join(pairs, "\n")

	secretMAC := hmac.New(sha256.New, []byte("WebAppData"))
	_, _ = secretMAC.Write([]byte(botToken))
	secretKey := secretMAC.Sum(nil)

	checkMAC := hmac.New(sha256.New, secretKey)
	_, _ = checkMAC.Write([]byte(dataCheckString))
	hashHex := hex.EncodeToString(checkMAC.Sum(nil))

	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	q.Set("hash", hashHex)
	return q.Encode()
}

func TestValidateAdminInitDataAndRoles(t *testing.T) {
	prevToken := config.Token
	prevOwner := config.OwnerId
	prevDevs := append([]int64(nil), config.DEVS...)
	t.Cleanup(func() {
		config.Token = prevToken
		config.OwnerId = prevOwner
		config.DEVS = prevDevs
	})

	const botToken = "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11"
	config.Token = botToken
	config.OwnerId = 1001
	config.DEVS = []int64{1001, 2002}

	now := time.Unix(1760000000, 0).UTC()

	t.Run("valid owner", func(t *testing.T) {
		raw := buildSignedInitData(t, botToken, 1001, now.Add(-5*time.Minute))
		p, status, err := ValidateAdminInitData(raw, botToken, now)
		if err != nil || status != http.StatusOK || p == nil {
			t.Fatalf("expected valid owner, got status=%d err=%v", status, err)
		}
		if p.Role != AdminRoleOwner || p.User.ID != 1001 {
			t.Fatalf("unexpected principal: %+v", p)
		}
	})

	t.Run("valid sudo", func(t *testing.T) {
		raw := buildSignedInitData(t, botToken, 2002, now.Add(-10*time.Minute))
		p, status, err := ValidateAdminInitData(raw, botToken, now)
		if err != nil || status != http.StatusOK || p == nil {
			t.Fatalf("expected valid sudo, got status=%d err=%v", status, err)
		}
		if p.Role != AdminRoleSudo || p.User.ID != 2002 {
			t.Fatalf("unexpected principal: %+v", p)
		}
	})

	t.Run("unauthorized user returns 403", func(t *testing.T) {
		raw := buildSignedInitData(t, botToken, 9999, now.Add(-1*time.Minute))
		_, status, err := ValidateAdminInitData(raw, botToken, now)
		if err == nil || status != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin user, got status=%d err=%v", status, err)
		}
	})

	t.Run("expired auth_date > 1h returns 401", func(t *testing.T) {
		raw := buildSignedInitData(t, botToken, 1001, now.Add(-3601*time.Second))
		_, status, err := ValidateAdminInitData(raw, botToken, now)
		if err == nil || status != http.StatusUnauthorized {
			t.Fatalf("expected 401 for expired auth_date, got status=%d err=%v", status, err)
		}
	})

	t.Run("future auth_date > 60s returns 401", func(t *testing.T) {
		raw := buildSignedInitData(t, botToken, 1001, now.Add(61*time.Second))
		_, status, err := ValidateAdminInitData(raw, botToken, now)
		if err == nil || status != http.StatusUnauthorized {
			t.Fatalf("expected 401 for future auth_date, got status=%d err=%v", status, err)
		}
	})

	t.Run("tampered hash returns 401", func(t *testing.T) {
		raw := buildSignedInitData(t, botToken, 1001, now)
		raw = strings.Replace(raw, "query_id=AAHdF6IQAAAAAN0XohDhrOrc", "query_id=tampered", 1)
		_, status, err := ValidateAdminInitData(raw, botToken, now)
		if err == nil || status != http.StatusUnauthorized {
			t.Fatalf("expected 401 for tampered initData, got status=%d err=%v", status, err)
		}
	})
}

func TestAdminRateLimiterAndCORS(t *testing.T) {
	limiter := newAdminRateLimiter(1, 2)
	now := time.Now()
	if !limiter.Allow(1001, now) || !limiter.Allow(1001, now) {
		t.Fatal("expected initial burst of 2 requests to succeed")
	}
	if limiter.Allow(1001, now) {
		t.Fatal("expected 3rd immediate request to be rate-limited")
	}

	prevOrigins := append([]string(nil), config.AdminAllowedOrigins...)
	prevAdminURL := config.AdminWebAppURL
	t.Cleanup(func() {
		config.AdminAllowedOrigins = prevOrigins
		config.AdminWebAppURL = prevAdminURL
	})
	config.AdminAllowedOrigins = []string{"https://admin.example.com"}
	config.AdminWebAppURL = ""

	h := corsMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Allowed preflight
	reqAllowed := httptest.NewRequest(http.MethodOptions, "/api/admin/overview", nil)
	reqAllowed.Header.Set("Origin", "https://admin.example.com")
	recAllowed := httptest.NewRecorder()
	h.ServeHTTP(recAllowed, reqAllowed)
	if recAllowed.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for allowed preflight, got %d", recAllowed.Code)
	}
	if got := recAllowed.Header().Get("Access-Control-Allow-Origin"); got != "https://admin.example.com" {
		t.Fatalf("unexpected ACAO header: %q", got)
	}

	// Disallowed preflight
	reqBlocked := httptest.NewRequest(http.MethodOptions, "/api/admin/overview", nil)
	reqBlocked.Header.Set("Origin", "https://evil.example.com")
	recBlocked := httptest.NewRecorder()
	h.ServeHTTP(recBlocked, reqBlocked)
	if recBlocked.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed preflight, got %d", recBlocked.Code)
	}
}
