package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func passwordReader(values ...string) func(string) ([]byte, error) {
	return func(string) ([]byte, error) {
		if len(values) == 0 {
			return nil, errors.New("unexpected password prompt")
		}
		value := values[0]
		values = values[1:]
		return []byte(value), nil
	}
}

func TestUserCommandLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	var output bytes.Buffer
	password := "local-test-password-123"
	if err := runUserCommandWithReader([]string{"add", "alice"}, path, &output, passwordReader(password, password)); err != nil {
		t.Fatal(err)
	}
	users, err := loadUserDatabase(path)
	if err != nil || !verifyPassword(users["alice"].PasswordHash, []byte(password)) {
		t.Fatalf("added account cannot authenticate: %v", err)
	}
	if strings.Contains(output.String(), password) || strings.Contains(output.String(), "$argon2id$") {
		t.Fatal("command printed a credential")
	}
	if err := runUserCommandWithReader([]string{"add", "alice"}, path, &output, passwordReader()); err == nil {
		t.Fatal("duplicate account accepted")
	}
	for _, command := range []string{"disable", "enable", "disable"} {
		if err := runUserCommandWithReader([]string{command, "alice"}, path, &output, passwordReader()); err != nil {
			t.Fatal(err)
		}
		users, err = loadUserDatabase(path)
		if err != nil || users["alice"].Disabled != (command == "disable") {
			t.Fatalf("%s did not update account: %v", command, err)
		}
	}
	newPassword := "updated-test-password-456"
	if err := runUserCommandWithReader([]string{"passwd", "alice"}, path, &output, passwordReader(newPassword, newPassword)); err != nil {
		t.Fatal(err)
	}
	users, err = loadUserDatabase(path)
	if err != nil || !users["alice"].Disabled || !verifyPassword(users["alice"].PasswordHash, []byte(newPassword)) || verifyPassword(users["alice"].PasswordHash, []byte(password)) {
		t.Fatalf("password change did not preserve account state: %v", err)
	}
	output.Reset()
	if err := runUserCommandWithReader([]string{"list"}, path, &output, passwordReader()); err != nil {
		t.Fatal(err)
	}
	if output.String() != "alice\tdisabled\n" {
		t.Fatalf("unexpected list output: %q", output.String())
	}
}

func TestUserCommandFailedPasswordEntryDoesNotCreateDatabase(t *testing.T) {
	for name, values := range map[string][]string{
		"short":    {"short"},
		"mismatch": {"test-password-123", "different-password-456"},
		"read":     {"test-password-123"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "users.json")
			var output bytes.Buffer
			if err := runUserCommandWithReader([]string{"add", "alice"}, path, &output, passwordReader(values...)); err == nil {
				t.Fatal("bad password input accepted")
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed command touched account database: %v", err)
			}
		})
	}
}

func TestUserCommandRequiresTerminalAndRejectsPasswordArguments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer writer.Close()
	var output bytes.Buffer
	if err := runUserCommand([]string{"add", "alice"}, path, input, &output); err == nil || !strings.Contains(err.Error(), "interactive terminal") {
		t.Fatalf("non-terminal accepted: %v", err)
	}
	for _, args := range [][]string{
		nil,
		{"add", "bad:name"},
		{"add", "alice", "secret-password-123"},
		{"add", "alice", "-password", "secret-password-123"},
		{"list", "extra"},
		{"unknown", "alice"},
		{"disable", "alice"},
	} {
		if err := runUserCommandWithReader(args, path, &output, passwordReader()); err == nil {
			t.Fatalf("invalid arguments accepted: %q", args)
		} else if strings.Contains(err.Error(), "secret-password-123") {
			t.Fatal("argument error echoed a secret")
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed command touched account database: %v", err)
	}
}

func TestUserCommandPasswordChangePreservesConcurrentDisable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	writeAccountFixture(t, path, authUser{Username: "alice", PasswordHash: accountTestHash(t)})
	password := "new-test-password-456"
	prompts := 0
	read := func(string) ([]byte, error) {
		prompts++
		if prompts == 1 {
			if err := updateUserDatabase(path, false, func(users map[string]authUser) error {
				user := users["alice"]
				user.Disabled = true
				users["alice"] = user
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		return []byte(password), nil
	}
	var output bytes.Buffer
	if err := runUserCommandWithReader([]string{"passwd", "alice"}, path, &output, read); err != nil {
		t.Fatal(err)
	}
	users, err := loadUserDatabase(path)
	if err != nil || !users["alice"].Disabled || !verifyPassword(users["alice"].PasswordHash, []byte(password)) {
		t.Fatalf("concurrent change was lost: %v", err)
	}
}
