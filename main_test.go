package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOnlyRelayInstallsSignalHandlers(t *testing.T) {
	calls := 0
	original := notifyContext
	notifyContext = func(parent context.Context, signals ...os.Signal) (context.Context, context.CancelFunc) {
		calls++
		return context.WithCancel(parent)
	}
	t.Cleanup(func() { notifyContext = original })

	missing := filepath.Join(t.TempDir(), "missing.json")
	for _, args := range [][]string{
		{"users", "-config", missing, "list"},
		{"tls-check"},
		{"service", "bogus"},
	} {
		_ = run(args)
		if calls != 0 {
			t.Fatalf("%q installed signal handlers; Ctrl+C would no longer abort it", args)
		}
	}
	if err := run([]string{"-config", missing}); err == nil {
		t.Fatal("relay started with a missing config")
	}
	if calls != 1 {
		t.Fatalf("relay installed signal handlers %d times, want 1", calls)
	}
}
