// Package webhook implements #14 outbound event webhooks with envelope-encrypted
// signing secrets, HMAC-SHA256 payload signatures, circuit breakers, exponential
// backoff retries, and dead-letter replay.
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
)

const (
	// SigningSecretPrefix prefixes generated HMAC webhook signing secrets.
	SigningSecretPrefix = "whsec_"
	signingSecretBytes  = 32

	// Header constants stamped on outbound webhook HTTP requests.
	HeaderSignature      = "X-Ygg-Signature"
	HeaderTimestamp      = "X-Ygg-Timestamp"
	HeaderDeliveryID     = "X-Ygg-Delivery-Id"
	HeaderEventTopic     = "X-Ygg-Event"
	HeaderIdempotencyKey = "X-Ygg-Idempotency-Key"
)

// GenerateSigningSecret generates a cryptographically random "whsec_<hex>" signing secret.
func GenerateSigningSecret() (string, error) {
	buf := make([]byte, signingSecretBytes)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", fmt.Errorf("webhook: generate signing secret: %w", err)
	}
	defer clear(buf)
	return SigningSecretPrefix + hex.EncodeToString(buf), nil
}

// SignPayload builds the X-Ygg-Signature header value ("t=<unix>,v1=<hex>") using
// HMAC-SHA256 over "<unix>.<payload>".
func SignPayload(secret []byte, timestamp int64, payload []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = fmt.Fprintf(mac, "%d.", timestamp)
	_, _ = mac.Write(payload)
	sig := hex.EncodeToString(mac.Sum(nil))
	return fmt.Sprintf("t=%d,v1=%s", timestamp, sig)
}

// VerifySignature validates X-Ygg-Signature using constant-time HMAC-SHA256
// verification and optional timestamp replay skew enforcement.
func VerifySignature(secret []byte, header string, payload []byte, now time.Time, maxSkew time.Duration) error {
	if len(secret) == 0 {
		return errors.New("webhook: signing secret is empty")
	}
	var (
		hasTS bool
		ts    int64
		sigs  [][]byte
	)
	for part := range strings.SplitSeq(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "t":
			parsed, err := strconv.ParseInt(v, 10, 64)
			if err != nil || parsed <= 0 {
				return errors.New("webhook: invalid signature timestamp")
			}
			ts = parsed
			hasTS = true
		case "v1":
			decoded, err := hex.DecodeString(v)
			if err != nil || len(decoded) != sha256.Size {
				continue
			}
			sigs = append(sigs, decoded)
		}
	}
	if !hasTS {
		return errors.New("webhook: signature missing timestamp")
	}
	if len(sigs) == 0 {
		return errors.New("webhook: signature missing v1 digest")
	}

	if maxSkew > 0 {
		diff := now.UTC().Sub(time.Unix(ts, 0).UTC())
		if diff < 0 {
			diff = -diff
		}
		if diff > maxSkew {
			return fmt.Errorf("webhook: signature timestamp outside %s skew window", maxSkew)
		}
	}

	mac := hmac.New(sha256.New, secret)
	_, _ = fmt.Fprintf(mac, "%d.", ts)
	_, _ = mac.Write(payload)
	expected := mac.Sum(nil)

	for _, candidate := range sigs {
		if hmac.Equal(expected, candidate) {
			return nil
		}
	}
	return errors.New("webhook: invalid signature")
}

// MatchTopic checks whether topic matches any subscribed pattern in patterns.
// Supports exact matches, global wildcard "*", and prefix wildcards "prefix.*".
func MatchTopic(patterns []string, topic string) bool {
	normTopic := strings.TrimSpace(topic)
	if normTopic == "" || len(patterns) == 0 {
		return false
	}
	for _, rawPattern := range patterns {
		pattern := strings.TrimSpace(rawPattern)
		if pattern == "" {
			continue
		}
		if pattern == "*" || pattern == normTopic {
			return true
		}
		if strings.HasSuffix(pattern, ".*") {
			prefix := strings.TrimSuffix(pattern, "*")
			if strings.HasPrefix(normTopic, prefix) {
				return true
			}
		}
	}
	return false
}

// ValidateTargetURL validates that rawURL is an http/https URL and, unless
// allowPrivate is true, rejects loopback, link-local, unspecified, or private hosts.
func ValidateTargetURL(rawURL string, allowPrivate bool) error {
	trimmed := strings.TrimSpace(rawURL)
	parsed, err := url.ParseRequestURI(trimmed)
	if err != nil {
		return invalidTargetURLErr()
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return invalidTargetURLErr()
	}
	host := strings.TrimSpace(parsed.Hostname())
	if host == "" {
		return invalidTargetURLErr()
	}
	if allowPrivate {
		return nil
	}

	lowerHost := strings.ToLower(host)
	if lowerHost == "localhost" ||
		strings.HasSuffix(lowerHost, ".localhost") ||
		strings.HasSuffix(lowerHost, ".local") ||
		strings.HasSuffix(lowerHost, ".internal") {
		return invalidTargetURLErr()
	}

	if addr, err := netip.ParseAddr(host); err == nil {
		if isDisallowedAddr(addr) {
			return invalidTargetURLErr()
		}
	}

	return nil
}

func isDisallowedAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified()
}

// SafeHTTPClient constructs an *http.Client that blocks redirects and, when
// allowPrivate is false, validates resolved IPs at dial time to prevent DNS
// rebinding and SSRF against loopback, private, or link-local addresses.
func SafeHTTPClient(timeout time.Duration, allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if allowPrivate {
				return dialer.DialContext(ctx, network, address)
			}
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if isDisallowedAddr(ip) {
					return nil, fmt.Errorf("webhook: resolved target address %s is disallowed", ip.String())
				}
			}
			if len(ips) == 0 {
				return nil, errors.New("webhook: no resolved target addresses")
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].Unmap().String(), port))
		},
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func invalidTargetURLErr() error {
	return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
		Field:   "target_url",
		Code:    "INVALID_TARGET_URL",
		I18NKey: "err.webhook.invalid_target_url",
	})
}
