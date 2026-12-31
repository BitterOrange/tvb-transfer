//go:build !linux && !windows

package main

import (
	"context"
	"errors"
)

type unsupportedSetup struct{}

func platformSetupSystem() setupSystem { return unsupportedSetup{} }

func (unsupportedSetup) Privileged() error {
	return errors.New("setup: only Windows and Linux are supported")
}
func (unsupportedSetup) FindService(string) (*installedService, error) { return nil, nil }
func (unsupportedSetup) PortUser(int) string                           { return "" }
func (unsupportedSetup) OtherServices() []string                       { return nil }
func (unsupportedSetup) Accounts() accountSystem                       { return nil }
func (unsupportedSetup) Check(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (unsupportedSetup) OpenFirewall(string, int, bool) (string, error) { return "", nil }
func (unsupportedSetup) OldRenewal() func() error                       { return nil }
func (unsupportedSetup) LogHint(string) string                          { return "" }
