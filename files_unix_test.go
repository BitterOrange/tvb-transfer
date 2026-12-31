//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// "sudo tvb-transfer setup" must not take files away from the service.
func TestRootReplacesFilesWithoutChangingOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	directory := t.TempDir()
	users, key := filepath.Join(directory, "users.json"), filepath.Join(directory, "key.pem")
	chain := filepath.Join(directory, "chain.pem")
	if err := os.WriteFile(chain, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeCertificate(chain, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(chain); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("chain: %v %v", info, err)
	}
	writeAccountFixture(t, users, authUser{Username: "viewer", PasswordHash: accountTestHash(t)})
	if err := os.WriteFile(key, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{users, key} {
		if err := os.Chown(path, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := updateUserDatabase(users, false, func(map[string]authUser) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(key, []byte("new")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{users, key} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if owner := info.Sys().(*syscall.Stat_t).Uid; owner != 65534 || info.Mode().Perm() != 0o640 {
			t.Fatalf("%s: owner %d mode %v", path, owner, info.Mode())
		}
	}
}
