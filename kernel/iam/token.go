package iam

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	// SessionCookieName is the HttpOnly cookie carrying the opaque session token.
	SessionCookieName = "ygg_session"
	// CSRFCookieName is the SameSite=Lax cookie carrying the double-submit CSRF token.
	CSRFCookieName = "ygg_csrf"
	// CSRFHeaderName is the request header checked against the session's CSRF hash on mutations.
	CSRFHeaderName = "X-CSRF-Token"

	// APIKeyPrefix is the required leading prefix for Yggdrasil service-account API keys.
	APIKeyPrefix = "ygg_"

	minJWTSecretLen     = 32
	defaultTokenByteLen = 32
	jwtClockSkewSeconds = 30
)

var (
	// ErrInvalidJWTSecret indicates the HMAC signing key is empty or shorter than 32 bytes.
	ErrInvalidJWTSecret = errors.New("iam: jwt secret must be at least 32 bytes")
	// ErrInvalidToken indicates a JWT or token string is malformed or has an invalid signature.
	ErrInvalidToken = errors.New("iam: invalid token")
	// ErrExpiredToken indicates a JWT has passed its expiration timestamp.
	ErrExpiredToken = errors.New("iam: token expired")
)

// JWTClaims represents the signed Yggdrasil short-lived access token claims.
type JWTClaims struct {
	Sub       string   `json:"sub"`
	Tid       string   `json:"tid,omitempty"`
	Oid       string   `json:"oid,omitempty"`
	Mid       string   `json:"mid,omitempty"`
	Sid       string   `json:"sid,omitempty"`
	Pt        string   `json:"pt"`
	Roles     []string `json:"roles,omitempty"`
	Jti       string   `json:"jti"`
	Iat       int64    `json:"iat"`
	Exp       int64    `json:"exp"`
	ImpBy     string   `json:"imp_by,omitempty"`
	ImpEmail  string   `json:"imp_email,omitempty"`
	ImpReason string   `json:"imp_reason,omitempty"`
	ImpExp    int64    `json:"imp_exp,omitempty"`
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

var encodedHS256Header = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

// SignJWT creates and signs a compact HS256 JWT with the supplied claims and secret.
func SignJWT(claims JWTClaims, secret []byte) (string, error) {
	if len(secret) < minJWTSecretLen {
		return "", ErrInvalidJWTSecret
	}
	if claims.Sub == "" || claims.Pt == "" || claims.Jti == "" || claims.Exp <= 0 {
		return "", fmt.Errorf("%w: missing required claims", ErrInvalidToken)
	}

	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("iam: marshal jwt claims: %w", err)
	}

	signingInput := encodedHS256Header + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	mac := computeHS256(signingInput, secret)
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(mac), nil
}

// VerifyJWT validates the HS256 signature, algorithm header, and expiration of token.
func VerifyJWT(token string, secret []byte, now time.Time) (JWTClaims, error) {
	if len(secret) < minJWTSecretLen {
		return JWTClaims{}, ErrInvalidJWTSecret
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return JWTClaims{}, ErrInvalidToken
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return JWTClaims{}, ErrInvalidToken
	}

	// Verify HMAC signature before unmarshaling untrusted header/payload JSON.
	expectedMAC := computeHS256(parts[0]+"."+parts[1], secret)
	if !hmac.Equal(sig, expectedMAC) {
		return JWTClaims{}, ErrInvalidToken
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return JWTClaims{}, ErrInvalidToken
	}
	var hdr jwtHeader
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return JWTClaims{}, ErrInvalidToken
	}
	if hdr.Alg != "HS256" || (hdr.Typ != "" && hdr.Typ != "JWT") {
		return JWTClaims{}, ErrInvalidToken
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return JWTClaims{}, ErrInvalidToken
	}
	var claims JWTClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return JWTClaims{}, ErrInvalidToken
	}

	if claims.Sub == "" || claims.Pt == "" || claims.Jti == "" || claims.Exp <= 0 {
		return JWTClaims{}, ErrInvalidToken
	}
	nowUnix := now.Unix()
	if claims.Iat > nowUnix+jwtClockSkewSeconds {
		return JWTClaims{}, ErrInvalidToken
	}
	if nowUnix >= claims.Exp {
		return JWTClaims{}, ErrExpiredToken
	}

	return claims, nil
}

func computeHS256(signingInput string, secret []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(signingInput))
	return mac.Sum(nil)
}

// HashToken returns the lowercase SHA-256 hex digest of a raw opaque token or API key.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// GenerateOpaqueToken generates a cryptographically random URL-safe token.
func GenerateOpaqueToken(numBytes int) (string, error) {
	if numBytes <= 0 {
		numBytes = defaultTokenByteLen
	}
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("iam: generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// NewSessionToken generates a 256-bit opaque session token for core.sessions.
func NewSessionToken() (string, error) {
	return GenerateOpaqueToken(defaultTokenByteLen)
}

// NewRefreshToken generates a 256-bit opaque refresh token for core.sessions.
func NewRefreshToken() (string, error) {
	return GenerateOpaqueToken(defaultTokenByteLen)
}

// NewCSRFToken generates a 256-bit random CSRF token for double-submit cookie validation.
func NewCSRFToken() (string, error) {
	return GenerateOpaqueToken(defaultTokenByteLen)
}

// NewAPIKey generates a prefixed service-account API key ("ygg_<env>_<random>"),
// its display prefix, and its SHA-256 hex hash for storage in core.api_keys.
func NewAPIKey(env string) (raw string, keyPrefix string, keyHash string, err error) {
	env = strings.TrimSpace(env)
	if env == "" {
		env = "live"
	}
	secretPart, err := GenerateOpaqueToken(defaultTokenByteLen)
	if err != nil {
		return "", "", "", err
	}
	raw = fmt.Sprintf("%s%s_%s", APIKeyPrefix, env, secretPart)
	prefixLen := min(len(raw), len(APIKeyPrefix)+len(env)+5)
	keyPrefix = raw[:prefixLen]
	keyHash = HashToken(raw)
	return raw, keyPrefix, keyHash, nil
}

// NewSessionCookie builds the HttpOnly, SameSite=Lax session cookie.
func NewSessionCookie(token string, maxAgeSeconds int, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAgeSeconds,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	}
}

// NewCSRFCookie builds the JS-readable SameSite=Lax CSRF cookie paired with X-CSRF-Token.
func NewCSRFCookie(token string, maxAgeSeconds int, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     CSRFCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAgeSeconds,
		HttpOnly: false,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	}
}

// SetSessionCookies writes both ygg_session and ygg_csrf Set-Cookie headers to w.
func SetSessionCookies(w http.ResponseWriter, sessionToken, csrfToken string, maxAgeSeconds int, secure bool) {
	http.SetCookie(w, NewSessionCookie(sessionToken, maxAgeSeconds, secure))
	http.SetCookie(w, NewCSRFCookie(csrfToken, maxAgeSeconds, secure))
}

// ClearSessionCookies expires both ygg_session and ygg_csrf cookies on w.
func ClearSessionCookies(w http.ResponseWriter, secure bool) {
	sCookie := NewSessionCookie("", -1, secure)
	sCookie.Expires = time.Unix(0, 0).UTC()
	cCookie := NewCSRFCookie("", -1, secure)
	cCookie.Expires = time.Unix(0, 0).UTC()
	http.SetCookie(w, sCookie)
	http.SetCookie(w, cCookie)
}
