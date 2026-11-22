package query

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	queryv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/query/v1"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"
)

const (
	cursorVersion  = 1
	cursorMaxLen   = 512
	cursorHMACSize = 16
)

var defaultCursorHMACKey = mustGenerateDefaultCursorKey()

func mustGenerateDefaultCursorKey() []byte {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(fmt.Sprintf("query: generate cursor hmac key: %v", err))
	}
	return key
}

// Cursor holds the verified, strongly typed keyset values decoded from a cursor token.
type Cursor struct {
	Keys []CursorKey
}

// CursorKey represents one column value inside a decoded keyset cursor.
type CursorKey struct {
	Field string
	Desc  bool
	Null  bool
	Value any
	Raw   string
}

type cursorPayload struct {
	Version int            `json:"v"`
	Keys    []cursorKeyDTO `json:"k"`
	MAC     string         `json:"m"`
}

type cursorKeyDTO struct {
	Field string `json:"f"`
	Desc  bool   `json:"d,omitempty"`
	Null  bool   `json:"n,omitempty"`
	Value string `json:"s,omitempty"`
}

// BuildWithCursorSecret compiles req using a caller-supplied HMAC secret for keyset cursors.
func BuildWithCursorSecret(req *queryv1.QueryRequest, spec EntitySpec, secret []byte) (*CompiledQuery, error) {
	if len(secret) == 0 {
		return nil, validationFieldError("cursor", "INVALID_CURSOR_SECRET", "err.query.invalid_cursor")
	}
	return buildWithSecret(req, spec, secret)
}

// EncodeCursor serializes sortSpec-aligned keyset values into an HMAC-signed base64url JSON cursor.
func EncodeCursor(sortSpec []SortClauseResolved, values ...any) (string, error) {
	return EncodeCursorWithSecret(defaultCursorHMACKey, sortSpec, values...)
}

// EncodeCursorWithSecret serializes sortSpec-aligned keyset values using an explicit HMAC secret.
func EncodeCursorWithSecret(secret []byte, sortSpec []SortClauseResolved, values ...any) (string, error) {
	if len(secret) == 0 {
		return "", fmt.Errorf("query: cursor hmac secret is required")
	}
	if len(sortSpec) == 0 {
		return "", fmt.Errorf("query: sortSpec is required to encode cursor")
	}
	if len(values) != len(sortSpec) {
		return "", fmt.Errorf("query: cursor value count (%d) does not match sortSpec (%d)", len(values), len(sortSpec))
	}

	keys := make([]cursorKeyDTO, len(sortSpec))
	for i, s := range sortSpec {
		raw, isNull, err := formatCursorValue(s.Type, values[i])
		if err != nil {
			return "", fmt.Errorf("query: encode cursor field %q: %w", s.Field, err)
		}
		keys[i] = cursorKeyDTO{
			Field: s.Field,
			Desc:  s.Desc,
			Null:  isNull,
			Value: raw,
		}
	}

	mac := computeCursorMAC(secret, cursorVersion, keys)
	payload := cursorPayload{
		Version: cursorVersion,
		Keys:    keys,
		MAC:     base64.RawURLEncoding.EncodeToString(mac),
	}

	rawJSON, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("query: marshal cursor: %w", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(rawJSON)
	if len(encoded) > cursorMaxLen {
		return "", fmt.Errorf("query: encoded cursor length %d exceeds limit %d", len(encoded), cursorMaxLen)
	}
	return encoded, nil
}

// DecodeCursor verifies integrity and decodes raw into typed values aligned with sortSpec.
func DecodeCursor(raw string, sortSpec []SortClauseResolved) (*Cursor, error) {
	return DecodeCursorWithSecret(defaultCursorHMACKey, raw, sortSpec)
}

// DecodeCursorWithSecret verifies integrity with secret and decodes raw into typed values aligned with sortSpec.
func DecodeCursorWithSecret(secret []byte, raw string, sortSpec []SortClauseResolved) (*Cursor, error) {
	return decodeCursorWithSecret(secret, raw, sortSpec)
}

func decodeCursorWithSecret(secret []byte, raw string, sortSpec []SortClauseResolved) (*Cursor, error) {
	if len(secret) == 0 || raw == "" || len(raw) > cursorMaxLen {
		return nil, validationFieldError("cursor", "INVALID_CURSOR", "err.query.invalid_cursor")
	}

	rawJSON, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, validationFieldError("cursor", "INVALID_CURSOR", "err.query.invalid_cursor")
	}

	var payload cursorPayload
	dec := json.NewDecoder(bytes.NewReader(rawJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		return nil, validationFieldError("cursor", "INVALID_CURSOR", "err.query.invalid_cursor")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, validationFieldError("cursor", "INVALID_CURSOR", "err.query.invalid_cursor")
	}

	if payload.Version != cursorVersion || payload.MAC == "" {
		return nil, validationFieldError("cursor", "INVALID_CURSOR", "err.query.invalid_cursor")
	}
	gotMAC, err := base64.RawURLEncoding.DecodeString(payload.MAC)
	if err != nil || len(gotMAC) != cursorHMACSize {
		return nil, validationFieldError("cursor", "INVALID_CURSOR", "err.query.invalid_cursor")
	}
	expectedMAC := computeCursorMAC(secret, payload.Version, payload.Keys)
	if !hmac.Equal(gotMAC, expectedMAC) {
		return nil, validationFieldError("cursor", "INVALID_CURSOR", "err.query.invalid_cursor")
	}

	if len(payload.Keys) != len(sortSpec) {
		return nil, validationFieldError("cursor", "INVALID_CURSOR", "err.query.invalid_cursor")
	}

	out := make([]CursorKey, len(sortSpec))
	for i, k := range payload.Keys {
		specCol := sortSpec[i]
		if k.Field != specCol.Field || k.Desc != specCol.Desc {
			return nil, validationFieldError("cursor", "INVALID_CURSOR", "err.query.invalid_cursor")
		}
		if k.Null {
			out[i] = CursorKey{
				Field: k.Field,
				Desc:  k.Desc,
				Null:  true,
			}
			continue
		}
		coerced, err := coerceValue(specCol.Type, k.Value)
		if err != nil {
			return nil, validationFieldError("cursor", "INVALID_CURSOR", "err.query.invalid_cursor")
		}
		out[i] = CursorKey{
			Field: k.Field,
			Desc:  k.Desc,
			Null:  false,
			Value: coerced,
			Raw:   k.Value,
		}
	}

	return &Cursor{Keys: out}, nil
}

func computeCursorMAC(secret []byte, version int, keys []cursorKeyDTO) []byte {
	mac := hmac.New(sha256.New, secret)
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(version))
	mac.Write(buf[:])
	binary.BigEndian.PutUint64(buf[:], uint64(len(keys)))
	mac.Write(buf[:])

	writeLenStr := func(s string) {
		binary.BigEndian.PutUint64(buf[:], uint64(len(s)))
		mac.Write(buf[:])
		mac.Write([]byte(s))
	}
	writeBool := func(b bool) {
		if b {
			mac.Write([]byte{1})
		} else {
			mac.Write([]byte{0})
		}
	}

	for _, k := range keys {
		writeLenStr(k.Field)
		writeBool(k.Desc)
		writeBool(k.Null)
		writeLenStr(k.Value)
	}
	return mac.Sum(nil)[:cursorHMACSize]
}

func formatCursorValue(colType ColumnType, v any) (string, bool, error) {
	if v == nil {
		return "", true, nil
	}

	switch val := v.(type) {
	case *uuid.UUID:
		if val == nil {
			return "", true, nil
		}
		v = *val
	case *string:
		if val == nil {
			return "", true, nil
		}
		v = *val
	case *int64:
		if val == nil {
			return "", true, nil
		}
		v = *val
	case *int32:
		if val == nil {
			return "", true, nil
		}
		v = *val
	case *int:
		if val == nil {
			return "", true, nil
		}
		v = *val
	case *bool:
		if val == nil {
			return "", true, nil
		}
		v = *val
	case *time.Time:
		if val == nil {
			return "", true, nil
		}
		v = *val
	case *decimal.Decimal:
		if val == nil {
			return "", true, nil
		}
		v = *val
	}

	var raw string
	switch val := v.(type) {
	case uuid.NullUUID:
		if !val.Valid {
			return "", true, nil
		}
		raw = val.UUID.String()
	case pgtype.UUID:
		if !val.Valid {
			return "", true, nil
		}
		raw = uuid.UUID(val.Bytes).String()
	case pgtype.Text:
		if !val.Valid {
			return "", true, nil
		}
		raw = val.String
	case pgtype.Int8:
		if !val.Valid {
			return "", true, nil
		}
		raw = strconv.FormatInt(val.Int64, 10)
	case pgtype.Int4:
		if !val.Valid {
			return "", true, nil
		}
		raw = strconv.FormatInt(int64(val.Int32), 10)
	case pgtype.Bool:
		if !val.Valid {
			return "", true, nil
		}
		raw = strconv.FormatBool(val.Bool)
	case pgtype.Timestamptz:
		if !val.Valid {
			return "", true, nil
		}
		raw = val.Time.UTC().Format(time.RFC3339Nano)
	case pgtype.Timestamp:
		if !val.Valid {
			return "", true, nil
		}
		raw = val.Time.UTC().Format(time.RFC3339Nano)
	case pgtype.Numeric:
		if !val.Valid {
			return "", true, nil
		}
		if val.InfinityModifier != pgtype.Finite || val.Int == nil {
			return "", false, fmt.Errorf("non-finite numeric value")
		}
		raw = decimal.NewFromBigInt(val.Int, val.Exp).String()
	case uuid.UUID:
		raw = val.String()
	case time.Time:
		raw = val.UTC().Format(time.RFC3339Nano)
	case decimal.Decimal:
		raw = val.String()
	case int:
		raw = strconv.Itoa(val)
	case int32:
		raw = strconv.FormatInt(int64(val), 10)
	case int64:
		raw = strconv.FormatInt(val, 10)
	case bool:
		raw = strconv.FormatBool(val)
	case string:
		raw = val
	default:
		return "", false, fmt.Errorf("unsupported value type %T", v)
	}

	// Ensure formatted value round-trips through strict type validation before signing.
	if _, err := coerceValue(colType, raw); err != nil {
		return "", false, err
	}
	if colType == TypeText && strings.ContainsRune(raw, '\x00') {
		return "", false, fmt.Errorf("null byte in text cursor value")
	}
	return raw, false, nil
}
