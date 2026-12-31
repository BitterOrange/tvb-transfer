package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// installedService describes the service that runs this program.
type installedService struct {
	exe, config string
	running     bool
	user        string // systemd only
}

// updater replaces the program and puts the old one back if the new one does
// not start. Every dependency is a field so tests can break each step.
type updater struct {
	out      io.Writer
	releases *releaseClient
	current  string
	goos     string
	goarch   string
	exe      string
	config   string
	name     string
	service  *installedService // nil if no service is installed
	control  serviceController
	runNew   func(ctx context.Context, program string, args ...string) (string, error)
	healthy  func(ctx context.Context) error
}

func runUpdateCLI(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("tvb-transfer update", flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		fmt.Fprintln(out, `Usage: tvb-transfer update [options]

Downloads the latest release through the configured proxy, verifies its
signature, replaces this program and restarts the service. If the new version
does not start, the old one is put back. Configuration, accounts, certificates
and logs are not touched.

Options:`)
		flags.PrintDefaults()
	}
	checkOnly := flags.Bool("check", false, "only show whether a newer version exists")
	wanted := flags.String("version", "", "install this version, such as 1.2.3, even if it is older")
	configPath := flags.String("config", "", "config file; defaults to the one the service uses")
	name := flags.String("name", defaultServiceName, "service name")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("update: unexpected arguments %q", flags.Args())
	}
	*wanted = strings.TrimPrefix(*wanted, "v")
	if *wanted != "" && !releaseVersionPattern.MatchString(*wanted) {
		return errors.New("update: -version must look like 1.2.3")
	}
	if !serviceNamePattern.MatchString(*name) {
		return fmt.Errorf("update: invalid -name %q", *name)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	var service *installedService
	if !*checkOnly {
		if service, err = findInstalledService(*name); err != nil {
			return err
		}
	}
	if service != nil {
		if !sameFile(service.exe, exe) {
			return fmt.Errorf("service %s runs %s, not this program; run update with that one", *name, service.exe)
		}
		if *configPath == "" {
			*configPath = service.config
		}
	}
	var configArgs []string
	if *configPath != "" {
		configArgs = []string{"-config", *configPath}
	}
	cfg, _, _, err := parseConfig(configArgs)
	if err != nil {
		return err
	}
	proxyURL, err := url.Parse(cfg.proxy)
	if err != nil {
		return err
	}
	u := &updater{out: out, releases: newReleaseClient(proxyURL), current: version, goos: runtime.GOOS, goarch: runtime.GOARCH,
		exe: exe, config: cfg.configPath, name: *name, service: service, control: platformServiceController(out),
		runNew: runProgram, healthy: func(ctx context.Context) error { return checkLocalRelay(ctx, cfg) }}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	target, err := u.target(ctx, *wanted)
	if err != nil || target == "" || *checkOnly {
		return err
	}
	return u.install(ctx, target)
}

func sameFile(a, b string) bool {
	left, err := os.Stat(a)
	if err != nil {
		return false
	}
	right, err := os.Stat(b)
	return err == nil && os.SameFile(left, right)
}

// target returns the version to install, or "" if there is nothing to do.
func (u *updater) target(ctx context.Context, wanted string) (string, error) {
	if wanted != "" {
		return wanted, nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	latest, err := u.releases.latestVersion(ctx)
	if err != nil {
		return "", fmt.Errorf("look for a new version through the configured proxy: %w", err)
	}
	fmt.Fprintf(u.out, "installed: %s, latest: %s\n", u.current, latest)
	if order, ok := compareVersions(u.current, latest); ok && order >= 0 {
		fmt.Fprintln(u.out, "Nothing to update.")
		return "", nil
	}
	return latest, nil
}

// install changes nothing until the new program was verified and accepted the
// existing configuration.
func (u *updater) install(ctx context.Context, target string) error {
	fmt.Fprintf(u.out, "Downloading version %s...\n", target)
	program, err := u.releases.program(ctx, target, u.goos, u.goarch)
	if err != nil {
		return err
	}
	fmt.Fprintln(u.out, "Signature and checksum are valid.")

	directory := filepath.Dir(u.exe)
	staging, err := os.MkdirTemp(directory, ".update-*")
	if err != nil {
		return fmt.Errorf("prepare the update: %w", err)
	}
	defer os.RemoveAll(staging)
	// Same directory level and file system as the program, so that the final
	// step is a rename.
	fresh := filepath.Join(staging, filepath.Base(u.exe))
	if err := os.WriteFile(fresh, program, 0o700); err != nil {
		return fmt.Errorf("prepare the update: %w", err)
	}
	// The signed list does not name its version. Asking the program prevents
	// an old release from being offered under a new number.
	reported, err := u.runNew(ctx, fresh, "version")
	if err != nil {
		return fmt.Errorf("the new program does not run on this computer; nothing was changed: %w", err)
	}
	if strings.TrimSpace(reported) != target {
		return fmt.Errorf("the download contains version %q instead of %s; nothing was changed", strings.TrimSpace(reported), target)
	}
	broken := false
	if u.config != "" {
		output, err := u.runNew(ctx, fresh, "check", "-config", u.config)
		if err != nil {
			// A relay that was already down, for example with an expired
			// certificate, may need exactly this update. A working one does not.
			if _, oldErr := u.runNew(ctx, u.exe, "check", "-config", u.config); oldErr == nil || u.service != nil && u.service.running && u.healthy(ctx) == nil {
				return fmt.Errorf("the new version does not accept the current configuration, certificate or accounts; nothing was changed: %w\n%s", err, output)
			}
			broken = true
			fmt.Fprintf(u.out, "The relay is already not working, so this update continues without a way back:\n%s\n", strings.TrimSpace(output))
		} else {
			fmt.Fprintln(u.out, "The new version accepts the current configuration.")
		}
	}
	if err := copyOwner(u.exe, fresh); err != nil {
		return fmt.Errorf("prepare the update: %w", err)
	}
	old := previousProgram(u.exe)
	if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the program kept from the last update: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return errors.New("cancelled; nothing was changed")
	}

	// From here on an interrupted terminal must not leave a half-done update.
	defer holdSignals()()
	ctx = context.WithoutCancel(ctx)

	options := serviceOptions{name: u.name}
	restart := u.service != nil && u.service.running
	if restart {
		fmt.Fprintln(u.out, "Restarting the service. This can take two minutes; do not close this window.")
		if err := u.control.Stop(options); err != nil {
			startErr := u.control.Start(options)
			return errors.Join(fmt.Errorf("nothing was changed: %w", err), startErr)
		}
	}
	if err := swapProgram(u.exe, fresh, old); err != nil {
		if restart {
			err = errors.Join(err, u.control.Start(options))
		}
		return fmt.Errorf("replace the program: %w", err)
	}
	if !restart {
		fmt.Fprintf(u.out, "Installed version %s. The previous program is kept as %s.\n", target, filepath.Base(old))
		fmt.Fprintln(u.out, "The relay was not running as a service; start or restart it yourself.")
		return nil
	}
	err = u.control.Start(options)
	if broken {
		if err != nil {
			return fmt.Errorf("version %s is installed, but the service still does not start: %w", target, err)
		}
		fmt.Fprintf(u.out, "Version %s is installed. Fix the problem above; for the certificate, run \"tvb-transfer cert renew\".\n", target)
		return nil
	}
	if err == nil {
		err = u.healthy(ctx)
	}
	if err == nil {
		fmt.Fprintf(u.out, "Version %s is running. The previous program is kept as %s.\n", target, filepath.Base(old))
		return nil
	}
	fmt.Fprintf(u.out, "Version %s did not start correctly: %v\nPutting the old version back...\n", target, err)
	if rollbackErr := u.rollback(ctx, staging, old, options); rollbackErr != nil {
		if _, statErr := os.Stat(old); errors.Is(statErr, os.ErrNotExist) {
			return fmt.Errorf("version %s failed (%w); the old program is back in place, but the service does not run correctly: %w; check the log, then run \"tvb-transfer service start\"", target, err, rollbackErr)
		}
		return fmt.Errorf("version %s failed (%w) and the old version could not be restored: %w; stop the service, rename %s to %s and start it", target, err, rollbackErr, old, u.exe)
	}
	return fmt.Errorf("version %s did not start correctly; the old version is running again: %w", target, err)
}

func (u *updater) rollback(ctx context.Context, staging, old string, options serviceOptions) error {
	// The result of stopping a crashed service does not matter.
	_ = u.control.Stop(options)
	if err := swapProgram(u.exe, old, filepath.Join(staging, "failed-"+filepath.Base(u.exe))); err != nil {
		return err
	}
	// The service manager may have restarted the failed program meanwhile.
	_ = u.control.Stop(options)
	if resetter, ok := u.control.(interface{ ResetFailed(serviceOptions) }); ok {
		resetter.ResetFailed(options)
	}
	if err := u.control.Start(options); err != nil {
		return err
	}
	return u.healthy(ctx)
}

// previousProgram names the kept copy: tvb-transfer.old or tvb-transfer.old.exe.
func previousProgram(exe string) string {
	extension := ""
	if strings.EqualFold(filepath.Ext(exe), ".exe") {
		extension = filepath.Ext(exe)
	}
	return strings.TrimSuffix(exe, extension) + ".old" + extension
}

// swapProgram moves exe to keep and fresh to exe. Windows allows renaming a
// program while it runs, but not overwriting it.
func swapProgram(exe, fresh, keep string) error {
	if err := renameRetry(exe, keep); err != nil {
		return err
	}
	if err := renameRetry(fresh, exe); err != nil {
		return errors.Join(err, renameRetry(keep, exe))
	}
	return nil
}

func runProgram(ctx context.Context, program string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, program, args...).CombinedOutput()
	return string(output), err
}

// checkLocalRelay waits until the relay has answered for several seconds, so
// that a program that starts and then crashes is noticed.
func checkLocalRelay(ctx context.Context, cfg config) error {
	address, err := localAddress(cfg.listen)
	if err != nil {
		return err
	}
	scheme := "http"
	transport := &http.Transport{DisableKeepAlives: true}
	if cfg.tls.enabled {
		scheme = "https"
		// No credentials are sent. The question is only whether it answers.
		transport.TLSClientConfig = &tls.Config{ServerName: cfg.tls.serverName, InsecureSkipVerify: true}
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	probe := func() error {
		response, err := client.Get(scheme + "://" + address + "/healthz")
		if err != nil {
			return err
		}
		response.Body.Close()
		if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusUnauthorized {
			return fmt.Errorf("the relay answers with HTTP %d", response.StatusCode)
		}
		return nil
	}
	deadline := time.Now().Add(45 * time.Second)
	for good := 0; good < 6; {
		if err := probe(); err == nil {
			good++
		} else if good = 0; time.Now().After(deadline) {
			return fmt.Errorf("the relay does not answer on %s: %w", cfg.listen, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil
}

// localAddress returns the address under which this computer reaches listen.
func localAddress(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", err
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
		if ip != nil && ip.To4() == nil {
			host = "::1"
		}
	}
	return net.JoinHostPort(host, port), nil
}
