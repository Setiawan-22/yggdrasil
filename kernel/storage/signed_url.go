package storage

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
)

const (
	minSignerSecretBytes = 16
	defaultSignedURLTTL  = 5 * time.Minute

	// Variant constants for signed file downloads.
	VariantOriginal  = "original"
	VariantThumbnail = "thumbnail"
)

var signedSystemActorID = uuid.MustParse("00000000-0000-0000-0000-000000000001")

// SignedClaims represents verified payload fields inside an HMAC signed download token.
type SignedClaims struct {
	TenantID  uuid.UUID
	FileID    uuid.UUID
	Variant   string
	ExpiresAt time.Time
}

// URLSigner generates and verifies HMAC-SHA256 signed download tokens bound
// strictly to (tenant_id, file_id, variant, exp).
type URLSigner struct {
	secret []byte
	nowFn  func() time.Time
}

// NewURLSigner constructs a URLSigner from secret (minimum 16 bytes).
func NewURLSigner(secret []byte, now func() time.Time) (*URLSigner, error) {
	if len(secret) < minSignerSecretBytes {
		return nil, fmt.Errorf("storage: signer secret must be at least %d bytes", minSignerSecretBytes)
	}
	copied := append([]byte(nil), secret...)
	nowFn := now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &URLSigner{
		secret: copied,
		nowFn:  nowFn,
	}, nil
}

// Sign builds an HMAC-SHA256 token scoped strictly to tenantID and fileID with TTL.
func (s *URLSigner) Sign(tenantID, fileID uuid.UUID, variant string, ttl time.Duration) (string, error) {
	if s == nil || len(s.secret) < minSignerSecretBytes {
		return "", errors.New("storage: url signer is not initialized")
	}
	if tenantID == uuid.Nil {
		return "", errors.New("storage: tenant_id is required")
	}
	if fileID == uuid.Nil {
		return "", errors.New("storage: file_id is required")
	}
	normVariant := strings.TrimSpace(variant)
	if normVariant == "" {
		normVariant = VariantOriginal
	}
	if normVariant != VariantOriginal && normVariant != VariantThumbnail {
		return "", fmt.Errorf("storage: invalid signed url variant %q", variant)
	}
	if ttl <= 0 {
		ttl = defaultSignedURLTTL
	}

	expUnix := s.nowFn().UTC().Add(ttl).Unix()
	payloadStr := fmt.Sprintf("%s|%s|%s|%d", tenantID.String(), fileID.String(), normVariant, expUnix)
	payloadB64 := base64.RawURLEncoding.EncodeToString([]byte(payloadStr))

	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(payloadB64))
	sigB64 := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payloadB64 + "." + sigB64, nil
}

// SignURL appends signed query parameters to basePath.
func (s *URLSigner) SignURL(basePath string, tenantID, fileID uuid.UUID, variant string, ttl time.Duration) (string, error) {
	token, err := s.Sign(tenantID, fileID, variant, ttl)
	if err != nil {
		return "", err
	}
	sep := "?"
	if strings.Contains(basePath, "?") {
		sep = "&"
	}
	return fmt.Sprintf("%s%stoken=%s&tenant_id=%s", basePath, sep, url.QueryEscape(token), url.QueryEscape(tenantID.String())), nil
}

// Verify checks token signature, expiry, and strict tenant_id match against expectedTenantID.
func (s *URLSigner) Verify(token string, expectedTenantID uuid.UUID) (SignedClaims, error) {
	if s == nil || len(s.secret) < minSignerSecretBytes {
		return SignedClaims{}, errors.New("storage: url signer is not initialized")
	}
	if expectedTenantID == uuid.Nil {
		return SignedClaims{}, errcontract.PermissionDenied("err.iam.tenant_access_denied")
	}

	payloadB64, sigB64, ok := strings.Cut(strings.TrimSpace(token), ".")
	if !ok || payloadB64 == "" || sigB64 == "" {
		return SignedClaims{}, errcontract.PermissionDenied("err.file.invalid_signed_url")
	}

	gotSig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return SignedClaims{}, errcontract.PermissionDenied("err.file.invalid_signed_url")
	}

	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(payloadB64))
	expectedSig := mac.Sum(nil)
	if !hmac.Equal(gotSig, expectedSig) {
		return SignedClaims{}, errcontract.PermissionDenied("err.file.invalid_signed_url")
	}

	rawPayload, err := base64.RawURLEncoding.DecodeString(payloadB64)
	if err != nil {
		return SignedClaims{}, errcontract.PermissionDenied("err.file.invalid_signed_url")
	}

	parts := strings.Split(string(rawPayload), "|")
	if len(parts) != 4 {
		return SignedClaims{}, errcontract.PermissionDenied("err.file.invalid_signed_url")
	}

	tenantID, err := uuid.Parse(parts[0])
	if err != nil || tenantID == uuid.Nil {
		return SignedClaims{}, errcontract.PermissionDenied("err.file.invalid_signed_url")
	}
	if tenantID != expectedTenantID {
		return SignedClaims{}, errcontract.PermissionDenied("err.iam.tenant_access_denied")
	}

	fileID, err := uuid.Parse(parts[1])
	if err != nil || fileID == uuid.Nil {
		return SignedClaims{}, errcontract.PermissionDenied("err.file.invalid_signed_url")
	}
	variant := parts[2]
	if variant != VariantOriginal && variant != VariantThumbnail {
		return SignedClaims{}, errcontract.PermissionDenied("err.file.invalid_signed_url")
	}
	expUnix, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil {
		return SignedClaims{}, errcontract.PermissionDenied("err.file.invalid_signed_url")
	}
	expTime := time.Unix(expUnix, 0).UTC()
	if s.nowFn().UTC().After(expTime) {
		return SignedClaims{}, errcontract.PermissionDenied("err.file.signed_url_expired")
	}

	return SignedClaims{
		TenantID:  tenantID,
		FileID:    fileID,
		Variant:   variant,
		ExpiresAt: expTime,
	}, nil
}

// ServeSignedDownloadHTTP returns an HTTP handler serving signed file/thumbnail
// downloads while enforcing tenant verification, TTL, RLS isolation, and quarantine blocks.
func ServeSignedDownloadHTTP(fileSvc *FileService, signer *URLSigner, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if fileSvc == nil || signer == nil {
			writeSignedHTTPError(r.Context(), w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "err.storage.unavailable")
			return
		}

		token := strings.TrimSpace(r.URL.Query().Get("token"))
		if token == "" {
			writeSignedHTTPError(r.Context(), w, http.StatusForbidden, "PERMISSION_DENIED", "err.file.invalid_signed_url")
			return
		}

		// When called inside an authenticated session/JWT/APIKey context, always bind
		// expectedTenantID strictly to the verified Principal rather than query params.
		var expectedTenantID uuid.UUID
		if p := iam.PrincipalFromContext(r.Context()); p.Authenticated && p.TenantID != uuid.Nil {
			expectedTenantID = p.TenantID
		} else {
			parsed, err := uuid.Parse(strings.TrimSpace(r.URL.Query().Get("tenant_id")))
			if err != nil || parsed == uuid.Nil {
				writeSignedHTTPError(r.Context(), w, http.StatusForbidden, "PERMISSION_DENIED", "err.iam.tenant_access_denied")
				return
			}
			expectedTenantID = parsed
		}

		claims, err := signer.Verify(token, expectedTenantID)
		if err != nil {
			var ce *errcontract.Error
			if errors.As(err, &ce) {
				writeSignedHTTPError(r.Context(), w, http.StatusForbidden, ce.Code, ce.I18nKey)
				return
			}
			writeSignedHTTPError(r.Context(), w, http.StatusForbidden, "PERMISSION_DENIED", "err.file.invalid_signed_url")
			return
		}

		traceID := obs.ResolveTraceID(obs.TraceIDFromContext(r.Context()), "")
		tc := txmanager.TxContext{
			TenantID:      claims.TenantID,
			UserID:        signedSystemActorID,
			TraceID:       traceID,
			PrincipalType: txmanager.PrincipalSystem,
		}

		meta, rc, dErr := fileSvc.DownloadVariant(r.Context(), tc, claims.FileID, claims.Variant)
		if dErr != nil {
			var ce *errcontract.Error
			if errors.As(dErr, &ce) {
				status := http.StatusForbidden
				if ce.Code == "NOT_FOUND" {
					status = http.StatusNotFound
				}
				writeSignedHTTPError(r.Context(), w, status, ce.Code, ce.I18nKey)
				return
			}
			logger.ErrorContext(r.Context(), "signed download failed", "file_id", claims.FileID.String(), "error", dErr)
			writeSignedHTTPError(r.Context(), w, http.StatusInternalServerError, "INTERNAL", "err.system.internal")
			return
		}
		defer func() { _ = rc.Close() }()

		contentType := meta.MimeType
		if claims.Variant == VariantThumbnail {
			contentType = thumbnailMIMEFromKey(meta.ThumbnailObjectKey.String, meta.MimeType)
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=60")
		if !isSafeInlineMIME(contentType) {
			safeName := sanitizeDownloadFilename(meta.Filename)
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", safeName))
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, rc)
	})
}

func isSafeInlineMIME(mime string) bool {
	base := strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]))
	switch base {
	case "image/png", "image/jpeg", "image/webp", "image/gif", "application/pdf", "text/plain":
		return true
	default:
		return false
	}
}

func sanitizeDownloadFilename(name string) string {
	clean := strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r == '/' || r == '\r' || r == '\n' || r < 32 {
			return '_'
		}
		return r
	}, strings.TrimSpace(name))
	if clean == "" {
		return "download"
	}
	return clean
}

func thumbnailMIMEFromKey(key, fallback string) string {
	lower := strings.ToLower(key)
	if strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg") {
		return "image/jpeg"
	}
	if strings.HasSuffix(lower, ".png") {
		return "image/png"
	}
	return fallback
}

func writeSignedHTTPError(ctx context.Context, w http.ResponseWriter, status int, code, i18nKey string) {
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"code":     code,
		"i18n_key": i18nKey,
		"trace_id": traceID,
	})
}
