package main

import "io"

func platformServiceController(out io.Writer) serviceController {
	return newSystemdController(out)
}

// runPlatformService reports false: under systemd the process runs as a
// normal console program and stops on SIGTERM.
func runPlatformService([]string) (bool, error) {
	return false, nil
}
