package main

import (
	"testing"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func TestWindowsRecoveryActions(t *testing.T) {
	actions := windowsRecoveryActions()
	delays := []time.Duration{5 * time.Second, 10 * time.Second, 30 * time.Second}
	if len(actions) != len(delays) {
		t.Fatalf("actions %v", actions)
	}
	for i, action := range actions {
		if action.Type != mgr.ServiceRestart || action.Delay != delays[i] {
			t.Errorf("action %d = %+v", i, action)
		}
	}
	if windowsRecoveryResetSeconds != 86400 {
		t.Errorf("reset period %d", windowsRecoveryResetSeconds)
	}
	if windowsStateName(svc.Running) != "running" || windowsStateName(svc.Stopped) != "stopped" {
		t.Error("state names")
	}
}
