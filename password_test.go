package main

import (
	"strings"
	"sync"
	"testing"
)

var accountFixtureHash struct {
	sync.Once
	value string
	err   error
}

func accountTestHash(t *testing.T) string {
	t.Helper()
	accountFixtureHash.Do(func() {
		accountFixtureHash.value, accountFixtureHash.err = hashPassword([]byte("test-only-password-123"))
	})
	if accountFixtureHash.err != nil {
		t.Fatal(accountFixtureHash.err)
	}
	return accountFixtureHash.value
}

func TestPasswordHashRandomSaltAndVerification(t *testing.T) {
	password := []byte("test-only-password-123")
	first := accountTestHash(t)
	second, err := hashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("same password must receive independent random salts")
	}
	if !strings.HasPrefix(first, "$argon2id$v=19$m=32768,t=2,p=1$") {
		t.Fatalf("unexpected Argon2id profile: %q", first)
	}
	if !verifyPassword(first, password) || !verifyPassword(second, password) {
		t.Fatal("correct password rejected")
	}
	if verifyPassword(first, []byte("different-test-password")) {
		t.Fatal("wrong password accepted")
	}
}

func TestPasswordHashRejectsMalformedAndUnboundedProfiles(t *testing.T) {
	valid := accountTestHash(t)
	for _, bad := range []string{
		"", "plain-password", valid + "$extra", strings.Replace(valid, "argon2id", "argon2i", 1),
		strings.Replace(valid, "v=19", "v=16", 1), strings.Replace(valid, "m=32768", "m=4294967295", 1),
		strings.Replace(valid, "m=32768", "m=19455", 1), strings.Replace(valid, "m=32768", "m=032768", 1),
		strings.Replace(valid, "t=2", "t=0", 1), strings.Replace(valid, "t=2", "t=5", 1),
		strings.Replace(valid, "p=1", "p=0", 1), strings.Replace(valid, "p=1", "p=256", 1),
		strings.Replace(valid, "m=32768,t=2,p=1", "t=2,m=32768,p=1", 1), strings.Replace(valid, "p=1", "p=1junk", 1),
		valid + "=", valid + "\n", strings.Repeat("x", 257),
	} {
		if _, err := parsePasswordHash(bad); err == nil {
			t.Errorf("accepted malformed hash %q", bad)
		}
		if verifyPassword(bad, []byte("test-only-password-123")) {
			t.Error("invalid hash verified")
		}
	}
	parts := strings.Split(valid, "$")
	parts[4] = "AA"
	if _, err := parsePasswordHash(strings.Join(parts, "$")); err == nil {
		t.Fatal("short salt accepted")
	}
	parts = strings.Split(valid, "$")
	parts[5] = "AA"
	if _, err := parsePasswordHash(strings.Join(parts, "$")); err == nil {
		t.Fatal("short digest accepted")
	}
}

func TestPasswordInputValidation(t *testing.T) {
	for _, password := range [][]byte{nil, []byte("short"), []byte(strings.Repeat("x", 1025)), []byte("abcdefghijkl\n"), []byte("abcdefghijkl\x00"), append([]byte("abcdefghijkl"), 0xff)} {
		if _, err := hashPassword(password); err == nil {
			t.Error("invalid password accepted")
		}
	}
	if err := validateNewPassword([]byte("long:unicode-密码-123")); err != nil {
		t.Fatal(err)
	}
	if verifyPassword(accountTestHash(t), []byte(strings.Repeat("x", 1025))) {
		t.Fatal("oversized password verified")
	}
}
