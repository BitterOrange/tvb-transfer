package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeAccountFixture(t *testing.T, path string, users ...authUser) {
	t.Helper()
	if users == nil {
		users = []authUser{}
	}
	body, err := json.Marshal(userDatabase{Version: 1, Users: users})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestUserDatabaseValidation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "users.json")
	user := authUser{Username: "alice", PasswordHash: accountTestHash(t), Disabled: true}
	writeAccountFixture(t, file, user)
	got, err := loadUserDatabase(file)
	if err != nil || got["alice"] != user {
		t.Fatalf("valid account rejected: %v %v", got, err)
	}
	good, _ := os.ReadFile(file)
	for name, body := range map[string][]byte{
		"empty":            nil,
		"null":             []byte("null"),
		"version":          bytes.Replace(good, []byte(`"version":1`), []byte(`"version":2`), 1),
		"username":         bytes.Replace(good, []byte(`"alice"`), []byte(`"alice:secret"`), 1),
		"bad hash":         bytes.Replace(good, []byte(user.PasswordHash), []byte("plaintext"), 1),
		"extra object":     append(append([]byte{}, good...), []byte("{}")...),
		"unknown member":   bytes.Replace(good, []byte(`"version":1`), []byte(`"version":1,"password":"not-allowed"`), 1),
		"duplicate member": bytes.Replace(good, []byte(`"username":"alice"`), []byte(`"username":"other","username":"alice"`), 1),
		"case variant":     bytes.Replace(good, []byte(`"username":"alice"`), []byte(`"Username":"alice"`), 1),
		"invalid utf8":     bytes.Replace(good, []byte(`"alice"`), []byte{'"', 'a', 0xff, '"'}, 1),
		"null member":      bytes.Replace(good, []byte(`"disabled":true`), []byte(`"disabled":null`), 1),
		"null users":       []byte(`{"version":1,"users":null}`),
		"missing users":    []byte(`{"version":1}`),
		"oversized":        []byte(strings.Repeat(" ", maxUserDatabaseBytes+1)),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(file, body, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadUserDatabase(file); err == nil {
				t.Fatal("invalid account database accepted")
			}
		})
	}
	writeAccountFixture(t, file, user, user)
	if _, err := loadUserDatabase(file); err == nil {
		t.Fatal("duplicate user accepted")
	}
	writeAccountFixture(t, file)
	if users, err := loadUserDatabase(file); err != nil || len(users) != 0 {
		t.Fatalf("empty database: %v %v", users, err)
	}
}

func TestUserDatabaseUpdatesPreserveOldFileOnFailureAndLock(t *testing.T) {
	file := filepath.Join(t.TempDir(), "private", "users.json")
	user := authUser{Username: "alice", PasswordHash: accountTestHash(t)}
	if err := updateUserDatabase(file, true, func(users map[string]authUser) error { users[user.Username] = user; return nil }); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(file)
	if err := updateUserDatabase(file, false, func(users map[string]authUser) error { delete(users, "alice"); return errors.New("abort") }); err == nil {
		t.Fatal("failed update returned nil")
	}
	after, _ := os.ReadFile(file)
	if !bytes.Equal(before, after) {
		t.Fatal("failed update modified original file")
	}
	if err := os.WriteFile(file+".lock", []byte("held"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := updateUserDatabase(file, false, func(map[string]authUser) error { t.Fatal("writer entered locked database"); return nil }); err == nil {
		t.Fatal("concurrent writer did not reject held lock")
	}
	if err := os.Remove(file + ".lock"); err != nil {
		t.Fatal(err)
	}
	if err := updateUserDatabase(file, false, func(users map[string]authUser) error {
		other := user
		other.Username = "bob"
		users["bob"] = other
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	users, err := loadUserDatabase(file)
	if err != nil || len(users) != 2 || users["alice"] != user {
		t.Fatalf("account update lost existing user: %v %v", users, err)
	}
	if runtime.GOOS != "windows" {
		info, _ := os.Stat(file)
		if info.Mode().Perm() != 0600 {
			t.Fatalf("database permissions=%o", info.Mode().Perm())
		}
	}
	entries, err := os.ReadDir(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "users.json" {
		t.Fatalf("update left lock/temp files: %v", entries)
	}
}

func TestUserDatabaseUpdateDoesNotOverwriteInvalidExistingFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "users.json")
	broken := []byte("not valid JSON")
	if err := os.WriteFile(file, broken, 0600); err != nil {
		t.Fatal(err)
	}
	if err := updateUserDatabase(file, true, func(map[string]authUser) error { t.Fatal("invalid database reached mutator"); return nil }); err == nil {
		t.Fatal("invalid database overwritten")
	}
	body, _ := os.ReadFile(file)
	if !bytes.Equal(body, broken) {
		t.Fatal("invalid existing database was overwritten")
	}
}
