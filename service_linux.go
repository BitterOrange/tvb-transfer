package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
)

func platformServiceController(out io.Writer) serviceController {
	return newSystemdController(out)
}

// runPlatformService reports false: under systemd the process runs as a
// normal console program and stops on SIGTERM.
func runPlatformService([]string) (bool, error) {
	return false, nil
}

// findInstalledService returns nil if systemd does not know the service.
func findInstalledService(name string) (*installedService, error) {
	output, err := exec.Command("systemctl", "show", "--no-pager", "-p", "LoadState,ActiveState,ExecStart", name).Output()
	if err != nil {
		return nil, nil // no systemd on this system
	}
	service, err := parseSystemdShow(string(output))
	if service != nil && os.Geteuid() != 0 {
		return nil, errors.New("update: replacing the service program requires root; rerun with sudo")
	}
	return service, err
}
