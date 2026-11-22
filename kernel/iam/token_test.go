package iam

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var testJWTSecret = []byte("yggdrasil-test-jwt-secret-32-bytes!!")

func TestJWT_SignVerifyAndRejectTamper(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_760_000_000, 0).UTC()
	claims := JWTClaims{
		Sub:   "01930000-0000-7000-8000-000000000001",
		Tid:   "01930000-0000-7000-8000-000000000002",
		Oid:   "01930000-0000-7000-8000-000000000003",
		Mid:   "01930000-0000-7000-8000-000000000004",
		Sid:   "01930000-0000-7000-8000-000000000005",
		Pt:    "User",
		Roles: []string{"operator", "branch_approver"},
		Jti:   "01930000-0000-7000-8000-000000000006",
		Iat:   now.Unix(),
		Exp:   now.Add(15 * time.Minute).Unix(),
	}

	tok, err := SignJWT(claims, testJWTSecret)
	if err != nil {
		t.Fatalf("SignJWT failed: %v", err)
	}

	got, err := VerifyJWT(tok, testJWTSecret, now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("VerifyJWT failed: %v", err)
	}
	if got.Sub != claims.Sub || got.Tid != claims.Tid || got.Oid != claims.Oid || got.Mid != claims.Mid || got.Pt != "User" {
		t.Fatalf("unexpected verified claims: %+v", got)
	}
	if len(got.Roles) != 2 || got.Roles[0] != "operator" {
		t.Fatalf("unexpected roles: %+v", got.Roles)
	}

	// Expired token must fail with ErrExpiredToken.
	if _, err := VerifyJWT(tok, testJWTSecret, now.Add(15*time.Minute)); !errors.Is(err, ErrExpiredToken) {
		t.Fatalf("expected ErrExpiredToken at exact exp, got %v", err)
	}

	// Wrong secret must fail.
	if _, err := VerifyJWT(tok, []byte("different-secret-key-32-bytes-long!"), now); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for wrong secret, got %v", err)
	}

	// Tampered payload must fail.
	parts := strings.Split(tok, ".")
	tamperedPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"hacker","pt":"System","jti":"1","exp":9999999999}`))
	if _, err := VerifyJWT(parts[0]+"."+tamperedPayload+"."+parts[2], testJWTSecret, now); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for tampered payload, got %v", err)
	}

	// "alg":"none" header signed or unsigned must fail.
	noneHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	noneInput := noneHeader + "." + parts[1]
	noneMAC := base64.RawURLEncoding.EncodeToString(computeHS256(noneInput, testJWTSecret))
	if _, err := VerifyJWT(noneInput+"."+noneMAC, testJWTSecret, now); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for alg=none, got %v", err)
	}

	// Short secrets must be rejected.
	if _, err := SignJWT(claims, []byte("short")); !errors.Is(err, ErrInvalidJWTSecret) {
		t.Fatalf("expected ErrInvalidJWTSecret, got %v", err)
	}
}

func TestOpaqueTokensAndCookies(t *testing.T) {
	t.Parallel()

	s1, err := NewSessionToken()
	if err != nil {
		t.Fatalf("NewSessionToken failed: %v", err)
	}
	s2, err := NewSessionToken()
	if err != nil {
		t.Fatalf("NewSessionToken second failed: %v", err)
	}
	if s1 == "" || s1 == s2 {
		t.Fatalf("expected non-empty distinct session tokens, got %q and %q", s1, s2)
	}

	r1, err := NewRefreshToken()
	if err != nil {
		t.Fatalf("NewRefreshToken failed: %v", err)
	}
	c1, err := NewCSRFToken()
	if err != nil {
		t.Fatalf("NewCSRFToken failed: %v", err)
	}
	if HashToken(r1) != HashToken(r1) || len(HashToken(r1)) != 64 || HashToken(r1) == HashToken(c1) {
		t.Fatal("unexpected HashToken output")
	}

	rawKey, keyPrefix, keyHash, err := NewAPIKey("live")
	if err != nil {
		t.Fatalf("NewAPIKey failed: %v", err)
	}
	if !strings.HasPrefix(rawKey, "ygg_live_") || !strings.HasPrefix(rawKey, keyPrefix) || HashToken(rawKey) != keyHash {
		t.Fatalf("unexpected API key parts: raw=%q prefix=%q hash=%q", rawKey, keyPrefix, keyHash)
	}

	rec := httptest.NewRecorder()
	SetSessionCookies(rec, s1, c1, 3600, true)
	cookies := rec.Result().Cookies()
	if len(cookies) != 2 {
		t.Fatalf("expected 2 cookies, got %d", len(cookies))
	}

	byName := map[string]*http.Cookie{}
	for _, c := range cookies {
		byName[c.Name] = c
	}
	sessCookie := byName[SessionCookieName]
	csrfCookie := byName[CSRFCookieName]
	if sessCookie == nil || !sessCookie.HttpOnly || !sessCookie.Secure || sessCookie.SameSite != http.SameSiteLaxMode || sessCookie.Value != s1 {
		t.Fatalf("invalid ygg_session cookie attributes: %+v", sessCookie)
	}
	if csrfCookie == nil || csrfCookie.HttpOnly || !csrfCookie.Secure || csrfCookie.SameSite != http.SameSiteLaxMode || csrfCookie.Value != c1 {
		t.Fatalf("invalid ygg_csrf cookie attributes: %+v", csrfCookie)
	}

	recClear := httptest.NewRecorder()
	ClearSessionCookies(recClear, false)
	for _, c := range recClear.Result().Cookies() {
		if c.MaxAge >= 0 || c.Value != "" {
			t.Fatalf("expected cleared cookie %s, got %+v", c.Name, c)
		}
	}
}
