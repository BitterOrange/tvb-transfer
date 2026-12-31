//go:build !linux && !windows

package main

import (
	"errors"
	"io"
	"runtime"
)

type unsupportedServiceController struct{}

func platformServiceController(io.Writer) serviceController {
	return unsupportedServiceController{}
}

func runPlatformService([]string) (bool, error) {
	return false, nil
}

func (unsupportedServiceController) err() error {
	return errors.New("service: not supported on " + runtime.GOOS + "; supported on Windows (SCM) and Linux (systemd)")
}

func (c unsupportedServiceController) Install(serviceOptions) error   { return c.err() }
func (c unsupportedServiceController) Uninstall(serviceOptions) error { return c.err() }
func (c unsupportedServiceController) Start(serviceOptions) error     { return c.err() }
func (c unsupportedServiceController) Stop(serviceOptions) error      { return c.err() }
func (c unsupportedServiceController) Restart(serviceOptions) error   { return c.err() }
func (c unsupportedServiceController) Status(serviceOptions) error    { return c.err() }

func findInstalledService(string) (*installedService, error) { return nil, nil }
