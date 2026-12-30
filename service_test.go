package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakeController struct {
	calls   []string
	options serviceOptions
}

func (f *fakeController) record(action string, options serviceOptions) error {
	f.calls = append(f.calls, action)
	f.options = options
	return nil
}

func (f *fakeController) Install(o serviceOptions) error   { return f.record("install", o) }
func (f *fakeController) Uninstall(o serviceOptions) error { return f.record("uninstall", o) }
func (f *fakeController) Start(o serviceOptions) error     { return f.record("start", o) }
func (f *fakeController) Stop(o serviceOptions) error      { return f.record("stop", o) }
func (f *fakeController) Restart(o serviceOptions) error   { return f.record("restart", o) }
func (f *fakeController) Status(o serviceOptions) error    { return f.record("status", o) }

type commandLog struct {
	commands [][]string
	fail     string
}

func (l *commandLog) run(name string, args ...string) error {
	l.commands = append(l.commands, append([]string{name}, args...))
	if l.fail != "" && strings.Join(args, " ") == l.fail {
		return errors.New("simulated failure")
	}
	return nil
}

func testSystemd(t *testing.T, euid int, sudoUser string) (*systemdController, *commandLog, *bytes.Buffer) {
	t.Helper()
	log := &commandLog{}
	out := &bytes.Buffer{}
	return &systemdController{
		out:         out,
		run:         log.run,
		unitDir:     filepath.Join(t.TempDir(), "systemd"),
		geteuid:     func() int { return euid },
		getenv:      func(key string) string { return map[string]string{"SUDO_USER": sudoUser}[key] },
		lookupUser:  func(name string) error { return map[string]error{"ghost": errors.New("unknown user")}[name] },
		currentUser: func() (string, error) { return "me", nil },
	}, log, out
}

// writeServiceInstall creates <dir>/tvb-transfer and <dir>/config.json.
func writeServiceInstall(t *testing.T) (dir, exe, config string) {
	t.Helper()
	dir = t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	exe = filepath.Join(dir, "tvb-transfer")
	config = filepath.Join(dir, "config.json")
	if err := os.WriteFile(exe, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(`{"listen_port": 18443}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, exe, config
}

func testServiceCLI(exe, cwd string, controller *fakeController, systemd *systemdController, out io.Writer) serviceCLI {
	return serviceCLI{
		out:        out,
		executable: func() (string, error) { return exe, nil },
		getwd:      func() (string, error) { return cwd, nil },
		controller: func(io.Writer) serviceController { return controller },
		systemd:    func(io.Writer) *systemdController { return systemd },
	}
}

func TestServiceCLIInstallResolvesAbsolutePaths(t *testing.T) {
	dir, exe, config := writeServiceInstall(t)
	controller := &fakeController{}
	cli := testServiceCLI(exe, "/elsewhere", controller, nil, io.Discard)
	if err := cli.run([]string{"install"}); err != nil {
		t.Fatal(err)
	}
	want := serviceOptions{name: "tvb-transfer", exePath: exe, configPath: config}
	if !reflect.DeepEqual(controller.calls, []string{"install"}) || controller.options != want {
		t.Fatalf("calls=%v options=%+v", controller.calls, controller.options)
	}

	other := filepath.Join(dir, "sub", "prod.json")
	if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cli = testServiceCLI(exe, dir, controller, nil, io.Discard)
	if err := cli.run([]string{"install", "-config", "sub/prod.json", "-name", "tvb-2", "-user", "svc", "-no-start"}); err != nil {
		t.Fatal(err)
	}
	want = serviceOptions{name: "tvb-2", exePath: exe, configPath: other, user: "svc", userSet: true, noStart: true}
	if controller.options != want {
		t.Fatalf("options=%+v, want %+v", controller.options, want)
	}
}

func TestServiceCLIRejectsBadInput(t *testing.T) {
	dir, exe, _ := writeServiceInstall(t)
	controller := &fakeController{}
	cli := testServiceCLI(exe, dir, controller, nil, io.Discard)
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte(`{"listen_port": "x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		"missing action":  {},
		"unknown action":  {"explode"},
		"bad name":        {"status", "-name", "../x"},
		"positional":      {"start", "extra"},
		"missing config":  {"install", "-config", "nope.json"},
		"directory":       {"install", "-config", dir},
		"invalid config":  {"install", "-config", "bad.json"},
		"flag before act": {"-name", "x", "start"},
	}
	for name, args := range cases {
		if err := cli.run(args); err == nil {
			t.Errorf("%s: expected error for %q", name, args)
		}
	}
	if len(controller.calls) != 0 {
		t.Fatalf("controller called: %v", controller.calls)
	}
}

func TestServiceCLIControlActionsSkipConfig(t *testing.T) {
	controller := &fakeController{}
	cli := testServiceCLI("/missing/tvb-transfer", "/", controller, nil, io.Discard)
	for _, action := range []string{"uninstall", "start", "stop", "restart", "status"} {
		if err := cli.run([]string{action, "-name", "tvb-x"}); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	if !reflect.DeepEqual(controller.calls, []string{"uninstall", "start", "stop", "restart", "status"}) || controller.options.name != "tvb-x" {
		t.Fatalf("calls=%v options=%+v", controller.calls, controller.options)
	}
	var help bytes.Buffer
	cli.out = &help
	if err := cli.run([]string{"help"}); err != nil || !strings.Contains(help.String(), "print-unit") {
		t.Fatalf("help err=%v output=%q", err, help.String())
	}
}

func TestServiceCLIPrintUnit(t *testing.T) {
	dir, exe, config := writeServiceInstall(t)
	systemd, commands, _ := testSystemd(t, 1000, "")
	var out bytes.Buffer
	cli := testServiceCLI(exe, dir, &fakeController{}, systemd, &out)
	if err := cli.run([]string{"print-unit"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"User=me\n", "ExecStart=" + exe + " -config " + config + "\n", "WorkingDirectory=" + dir + "\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("unit missing %q:\n%s", want, out.String())
		}
	}
	if len(commands.commands) != 0 {
		t.Fatalf("print-unit ran commands: %v", commands.commands)
	}
}

func TestRenderSystemdUnitHardening(t *testing.T) {
	options := serviceOptions{name: "tvb-transfer", exePath: "/opt/tvb/bin/tvb-transfer", configPath: "/opt/tvb/config.json"}
	unit, err := renderSystemdUnit(options, "tvb")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"User=tvb\n", "WorkingDirectory=/opt/tvb\n",
		"ExecStart=/opt/tvb/bin/tvb-transfer -config /opt/tvb/config.json\n",
		"Restart=on-failure\n", "RestartSec=5\n", "NoNewPrivileges=true\n", "ProtectSystem=strict\n",
		"ReadWritePaths=/opt/tvb\n", "ProtectHome=true\n", "PrivateTmp=true\n",
		"AmbientCapabilities=CAP_NET_BIND_SERVICE\n", "WantedBy=multi-user.target\n",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing %q", want)
		}
	}
	split := serviceOptions{exePath: "/usr/local/bin/tvb-transfer", configPath: "/etc/tvb-transfer/config.json"}
	unit, err = renderSystemdUnit(split, "tvb")
	if err != nil || !strings.Contains(unit, "ReadWritePaths=/etc/tvb-transfer\n") || strings.Contains(unit, "/usr/local/bin ") {
		t.Fatalf("binary directory must stay read-only; err=%v unit:\n%s", err, unit)
	}
	homeExe := serviceOptions{exePath: "/home/tvb/bin/tvb-transfer", configPath: "/opt/tvb/config.json"}
	unit, err = renderSystemdUnit(homeExe, "tvb")
	if err != nil || !strings.Contains(unit, "ProtectHome=read-only\n") || !strings.Contains(unit, "ReadWritePaths=/opt/tvb\n") {
		t.Fatalf("exe under /home must stay readable; err=%v unit:\n%s", err, unit)
	}
	home := serviceOptions{exePath: "/home/tvb/app/tvb-transfer", configPath: "/home/tvb/app/config.json"}
	unit, err = renderSystemdUnit(home, "tvb")
	if err != nil || !strings.Contains(unit, "ProtectHome=read-only\n") || !strings.Contains(unit, "ReadWritePaths=/home/tvb/app\n") {
		t.Fatalf("home install err=%v unit:\n%s", err, unit)
	}
	for _, bad := range []string{"/opt/my app/config.json", "/opt/%h/config.json", "/opt/$X/config.json", `/opt/a"b/config.json`, "relative/config.json", "/opt/a\nExecStartPre=/bin/sh"} {
		if _, err := renderSystemdUnit(serviceOptions{exePath: "/opt/tvb/tvb-transfer", configPath: bad}, "tvb"); err == nil {
			t.Errorf("accepted unsafe path %q", bad)
		}
	}
}

func TestSystemdResolveUser(t *testing.T) {
	cases := []struct {
		name         string
		sudoUser     string
		options      serviceOptions
		allowCurrent bool
		want         string
	}{
		{"sudo user", "alice", serviceOptions{}, false, "alice"},
		{"explicit wins", "alice", serviceOptions{user: "tvb", userSet: true}, false, "tvb"},
		{"explicit root", "", serviceOptions{user: "root", userSet: true}, false, "root"},
		{"current for print-unit", "", serviceOptions{}, true, "me"},
		{"no user", "", serviceOptions{}, false, ""},
		{"implicit root", "root", serviceOptions{}, false, ""},
		{"unknown", "", serviceOptions{user: "ghost", userSet: true}, false, ""},
		{"injection", "", serviceOptions{user: "a\nUser=root", userSet: true}, false, ""},
	}
	for _, tc := range cases {
		c, _, _ := testSystemd(t, 0, tc.sudoUser)
		got, err := c.resolveUser(tc.options, tc.allowCurrent)
		if tc.want == "" {
			if err == nil {
				t.Errorf("%s: expected error, got %q", tc.name, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

func TestSystemdInstallAndUninstallSequence(t *testing.T) {
	options := serviceOptions{name: "tvb-transfer", exePath: "/opt/tvb/tvb-transfer", configPath: "/opt/tvb/config.json"}
	c, commands, _ := testSystemd(t, 0, "alice")
	if err := c.Install(options); err != nil {
		t.Fatal(err)
	}
	unit, err := os.ReadFile(filepath.Join(c.unitDir, "tvb-transfer.service"))
	if err != nil || !strings.Contains(string(unit), "User=alice\n") {
		t.Fatalf("unit err=%v:\n%s", err, unit)
	}
	want := [][]string{{"systemctl", "daemon-reload"}, {"systemctl", "enable", "--now", "tvb-transfer"}}
	if !reflect.DeepEqual(commands.commands, want) {
		t.Fatalf("fresh install commands %v", commands.commands)
	}

	commands.commands = nil
	if err := c.Install(options); err != nil {
		t.Fatal(err)
	}
	want = [][]string{{"systemctl", "daemon-reload"}, {"systemctl", "enable", "tvb-transfer"}, {"systemctl", "restart", "tvb-transfer"}}
	if !reflect.DeepEqual(commands.commands, want) {
		t.Fatalf("reinstall commands %v", commands.commands)
	}

	commands.commands = nil
	options.noStart = true
	if err := c.Install(options); err != nil {
		t.Fatal(err)
	}
	want = [][]string{{"systemctl", "daemon-reload"}, {"systemctl", "enable", "tvb-transfer"}}
	if !reflect.DeepEqual(commands.commands, want) {
		t.Fatalf("no-start commands %v", commands.commands)
	}

	commands.commands = nil
	if err := c.Uninstall(options); err != nil {
		t.Fatal(err)
	}
	want = [][]string{{"systemctl", "disable", "--now", "tvb-transfer"}, {"systemctl", "daemon-reload"}}
	if !reflect.DeepEqual(commands.commands, want) {
		t.Fatalf("uninstall commands %v", commands.commands)
	}
	if _, err := os.Stat(filepath.Join(c.unitDir, "tvb-transfer.service")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unit not removed: %v", err)
	}
	if err := c.Uninstall(options); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("second uninstall: %v", err)
	}
}

func TestSystemdInstallFailures(t *testing.T) {
	options := serviceOptions{name: "tvb-transfer", exePath: "/opt/tvb/tvb-transfer", configPath: "/opt/tvb/config.json"}
	c, commands, _ := testSystemd(t, 1000, "alice")
	if err := c.Install(options); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("non-root install: %v", err)
	}
	if err := c.Uninstall(options); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("non-root uninstall: %v", err)
	}
	if len(commands.commands) != 0 {
		t.Fatalf("commands ran without root: %v", commands.commands)
	}
	c, commands, _ = testSystemd(t, 0, "")
	if err := c.Install(options); err == nil {
		t.Fatal("root install without -user should be refused")
	}
	c, commands, _ = testSystemd(t, 0, "alice")
	commands.fail = "enable --now tvb-transfer"
	if err := c.Install(options); err == nil {
		t.Fatal("systemctl failure not reported")
	}
}

func TestSystemdControlCommands(t *testing.T) {
	c, commands, _ := testSystemd(t, 1000, "")
	options := serviceOptions{name: "tvb-x"}
	for _, action := range []func(serviceOptions) error{c.Start, c.Stop, c.Restart, c.Status} {
		if err := action(options); err != nil {
			t.Fatal(err)
		}
	}
	want := [][]string{
		{"systemctl", "start", "tvb-x"}, {"systemctl", "stop", "tvb-x"},
		{"systemctl", "restart", "tvb-x"}, {"systemctl", "status", "--no-pager", "tvb-x"},
	}
	if !reflect.DeepEqual(commands.commands, want) {
		t.Fatalf("commands %v", commands.commands)
	}
}

type fakeExitError int

func (e fakeExitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e fakeExitError) ExitCode() int { return int(e) }

func TestSystemdStatusTreatsInactiveAsResult(t *testing.T) {
	c, _, _ := testSystemd(t, 1000, "")
	options := serviceOptions{name: "tvb-x"}
	for code, wantErr := range map[int]bool{1: false, 3: false, 4: false, 5: true} {
		c.run = func(name string, args ...string) error {
			return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), fakeExitError(code))
		}
		if err := c.Status(options); (err != nil) != wantErr {
			t.Errorf("exit %d: err=%v, want error=%t", code, err, wantErr)
		}
	}
	c.run = func(string, ...string) error { return errors.New("systemctl not found") }
	if err := c.Status(options); err == nil {
		t.Error("missing systemctl not reported")
	}
}

func TestRotatingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "logs", "svc.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old-"), 0o640); err != nil {
		t.Fatal(err)
	}
	r, err := openRotatingFile(path, 10, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"aaaa", "bbbbbbbb", "cccccccccccc", "dd"} {
		if _, err := r.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, "logs", name))
		if err != nil {
			return "<missing>"
		}
		return string(data)
	}
	// "old-aaaa" fills the first file; each later write overflows, rotates,
	// and the oldest backup beyond 2 is dropped.
	got := []string{read("svc.log"), read("svc.1.log"), read("svc.2.log"), read("svc.3.log")}
	want := []string{"dd", "cccccccccccc", "bbbbbbbb", "<missing>"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("files %q, want %q", got, want)
	}
	if _, err := r.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("write after close: %v", err)
	}
}

func TestRotatingFileWithoutBackupsTruncates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "svc.log")
	r, err := openRotatingFile(path, 4, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, line := range []string{"abc", "defg"} {
		if _, err := r.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if data, _ := os.ReadFile(path); string(data) != "defg" {
		t.Fatalf("content %q", data)
	}
	if _, err := openRotatingFile(path, 0, 1); err == nil {
		t.Fatal("accepted zero maxBytes")
	}
}

func TestRotatingFileFailedRenameKeepsBackups(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "svc.log")
	r, err := openRotatingFile(path, 4, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for name, content := range map[string]string{"svc.1.log": "one", "svc.2.log": "two"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	clock := time.Unix(1000, 0)
	r.now = func() time.Time { return clock }
	locked, attempts := true, 0
	r.rename = func(oldPath, newPath string) error {
		if oldPath == path {
			attempts++
			if locked {
				return errors.New("file in use")
			}
		}
		return os.Rename(oldPath, newPath)
	}
	for _, line := range []string{"aaaa", "bbbb", "cccc", "dddd"} {
		if _, err := r.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "<missing>"
		}
		return string(data)
	}
	got := []string{read("svc.log"), read("svc.1.log"), read("svc.2.log")}
	if want := []string{"aaaabbbbccccdddd", "one", "two"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after failed rotation files %q, want %q", got, want)
	}
	if attempts != 1 {
		t.Fatalf("rename attempted %d times within the retry delay, want 1", attempts)
	}

	locked = false
	clock = clock.Add(serviceLogRetryDelay)
	if _, err := r.Write([]byte("eeee")); err != nil {
		t.Fatal(err)
	}
	got = []string{read("svc.log"), read("svc.1.log"), read("svc.2.log"), read("svc.log.rotating")}
	if want := []string{"eeee", "aaaabbbbccccdddd", "one", "<missing>"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after retry files %q, want %q", got, want)
	}
}
