package iam

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	argonMemory  uint32 = 65536
	argonTime    uint32 = 3
	argonThreads uint8  = 2
	argonSaltLen        = 16
	argonKeyLen  uint32 = 32

	maxParsedMemory  uint64 = 1024 * 1024
	maxParsedTime    uint64 = 32
	maxParsedThreads uint64 = 64
	minSaltLen              = 8
	maxSaltLen              = 64
	minHashLen              = 16
	maxHashLen              = 128
)

var (
	// ErrEmptyPassword indicates HashPassword received an empty password.
	ErrEmptyPassword = errors.New("iam: password must not be empty")
	// ErrInvalidPasswordHash indicates an encoded PHC password hash is malformed or unsupported.
	ErrInvalidPasswordHash = errors.New("iam: invalid password hash format")
)

// HashPassword hashes password using Argon2id (m=65536, t=3, p=2, 16-byte salt, 32-byte key)
// and returns a PHC-formatted string.
func HashPassword(password string) (string, error) {
	if password == "" {
		return "", ErrEmptyPassword
	}

	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("iam: generate password salt: %w", err)
	}

	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	defer clear(key)

	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Key := base64.RawStdEncoding.EncodeToString(key)

	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads, b64Salt, b64Key), nil
}

// VerifyPassword compares password against a PHC-formatted Argon2id hash in constant time.
func VerifyPassword(password, encodedHash string) (bool, error) {
	params, salt, expectedHash, err := parsePHCHash(encodedHash)
	if err != nil {
		return false, err
	}
	if password == "" {
		return false, nil
	}

	derived := argon2.IDKey(
		[]byte(password),
		salt,
		params.time,
		params.memory,
		params.threads,
		uint32(len(expectedHash)),
	)
	defer clear(derived)

	return subtle.ConstantTimeCompare(derived, expectedHash) == 1, nil
}

type argonParams struct {
	memory  uint32
	time    uint32
	threads uint8
}

func parsePHCHash(encoded string) (argonParams, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return argonParams{}, nil, nil, ErrInvalidPasswordHash
	}

	if !strings.HasPrefix(parts[2], "v=") {
		return argonParams{}, nil, nil, ErrInvalidPasswordHash
	}
	version, err := strconv.Atoi(strings.TrimPrefix(parts[2], "v="))
	if err != nil || version != argon2.Version {
		return argonParams{}, nil, nil, ErrInvalidPasswordHash
	}

	params, err := parseArgonParams(parts[3])
	if err != nil {
		return argonParams{}, nil, nil, err
	}

	salt, err := base64.RawStdEncoding.Strict().DecodeString(parts[4])
	if err != nil || len(salt) < minSaltLen || len(salt) > maxSaltLen {
		return argonParams{}, nil, nil, ErrInvalidPasswordHash
	}

	hash, err := base64.RawStdEncoding.Strict().DecodeString(parts[5])
	if err != nil || len(hash) < minHashLen || len(hash) > maxHashLen {
		return argonParams{}, nil, nil, ErrInvalidPasswordHash
	}

	return params, salt, hash, nil
}

func parseArgonParams(raw string) (argonParams, error) {
	fields := strings.Split(raw, ",")
	if len(fields) != 3 {
		return argonParams{}, ErrInvalidPasswordHash
	}

	if !strings.HasPrefix(fields[0], "m=") || !strings.HasPrefix(fields[1], "t=") || !strings.HasPrefix(fields[2], "p=") {
		return argonParams{}, ErrInvalidPasswordHash
	}

	mem, err := strconv.ParseUint(strings.TrimPrefix(fields[0], "m="), 10, 32)
	if err != nil || mem == 0 || mem > maxParsedMemory {
		return argonParams{}, ErrInvalidPasswordHash
	}
	iters, err := strconv.ParseUint(strings.TrimPrefix(fields[1], "t="), 10, 32)
	if err != nil || iters == 0 || iters > maxParsedTime {
		return argonParams{}, ErrInvalidPasswordHash
	}
	threads, err := strconv.ParseUint(strings.TrimPrefix(fields[2], "p="), 10, 8)
	if err != nil || threads == 0 || threads > maxParsedThreads {
		return argonParams{}, ErrInvalidPasswordHash
	}

	return argonParams{
		memory:  uint32(mem),
		time:    uint32(iters),
		threads: uint8(threads),
	}, nil
}
