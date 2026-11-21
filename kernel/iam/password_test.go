package iam

import (
	"errors"
	"strings"
	"testing"
)

func TestHashAndVerifyPassword(t *testing.T) {
	t.Parallel()

	hash1, err := HashPassword("correct-horse-battery-staple!")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	hash2, err := HashPassword("correct-horse-battery-staple!")
	if err != nil {
		t.Fatalf("HashPassword second call failed: %v", err)
	}

	if !strings.HasPrefix(hash1, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("unexpected PHC format: %q", hash1)
	}
	if hash1 == hash2 {
		t.Fatal("expected distinct random salts across calls")
	}

	ok, err := VerifyPassword("correct-horse-battery-staple!", hash1)
	if err != nil {
		t.Fatalf("VerifyPassword failed: %v", err)
	}
	if !ok {
		t.Fatal("expected VerifyPassword to return true for matching password")
	}

	ok, err = VerifyPassword("wrong-password", hash1)
	if err != nil {
		t.Fatalf("VerifyPassword returned unexpected error on mismatch: %v", err)
	}
	if ok {
		t.Fatal("expected VerifyPassword to return false for mismatched password")
	}

	ok, err = VerifyPassword("", hash1)
	if err != nil {
		t.Fatalf("VerifyPassword returned unexpected error for empty password: %v", err)
	}
	if ok {
		t.Fatal("expected VerifyPassword to return false for empty password")
	}
}

func TestPasswordEdgeCases(t *testing.T) {
	t.Parallel()

	if _, err := HashPassword(""); !errors.Is(err, ErrEmptyPassword) {
		t.Fatalf("expected ErrEmptyPassword, got %v", err)
	}

	malformed := []string{
		"",
		"$argon2i$v=19$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=18$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=65536,t=3,p=2extra$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=0,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=99999999,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=65536,t=3,p=2$not!base64$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=65536,t=3,p=2$AAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	}

	for _, raw := range malformed {
		ok, err := VerifyPassword("secret", raw)
		if !errors.Is(err, ErrInvalidPasswordHash) {
			t.Fatalf("VerifyPassword(%q) error = %v, want ErrInvalidPasswordHash", raw, err)
		}
		if ok {
			t.Fatalf("VerifyPassword(%q) must return false", raw)
		}
	}
}
