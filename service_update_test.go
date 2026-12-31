package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestServiceUpdate updates a real system service. It changes the machine and
// needs administrator rights, so it runs only on disposable CI runners.
func TestServiceUpdate(t *testing.T) {
	if os.Getenv("TVB_SERVICE_TEST") != "1" || os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("only for disposable CI runners")
	}
	directory := t.TempDir()
	if runtime.GOOS == "linux" {
		var err error
		// The generated unit has a private /tmp.
		if directory, err = os.MkdirTemp("/opt", "tvb-transfer-test-"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(directory) })
	}
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	build := func(name, number, source string) []byte {
		t.Helper()
		output := filepath.Join(t.TempDir(), name+suffix)
		command := exec.Command("go", "build", "-ldflags", "-X main.version="+number, "-o", output, source)
		command.Env = append(os.Environ(), "CGO_ENABLED=0")
		if message, err := command.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, message)
		}
		body, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	exe := filepath.Join(directory, "tvb-transfer"+suffix)
	if err := os.WriteFile(exe, build("old", "1.0.0", "."), 0o755); err != nil {
		t.Fatal(err)
	}

	port := func() int {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		return listener.Addr().(*net.TCPAddr).Port
	}
	writeServiceTestCertificate(t, directory)
	writeAccountFixture(t, filepath.Join(directory, ".users.json"), authUser{Username: "viewer", PasswordHash: accountTestHash(t)})
	configPath := filepath.Join(directory, "config.json")
	settings := fmt.Sprintf(`{"listen_host":"127.0.0.1","listen_port":%d,"tls":{"server_name":"tv.example.org"}}`, port())
	if err := os.WriteFile(configPath, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, _, err := parseConfig([]string{"-config", configPath})
	if err != nil {
		t.Fatal(err)
	}

	const name = "tvb-transfer-test"
	control := platformServiceController(os.Stdout)
	options := serviceOptions{name: name, exePath: exe, configPath: configPath}
	if runtime.GOOS == "linux" {
		options.user, options.userSet = "root", true
	}
	if err := control.Install(options); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := control.Uninstall(options); err != nil {
			t.Error(err)
		}
	})
	if err := checkLocalRelay(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	// "tvb-transfer update" is itself a running copy of the program.
	running := exec.Command(exe, "-config", configPath, "-listen", fmt.Sprintf("127.0.0.1:%d", port()))
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Process.Kill(); _ = running.Wait() })

	hub := newFakeGitHub(t)
	install := func(target string) error {
		t.Helper()
		service, err := findInstalledService(name)
		if err != nil || service == nil {
			t.Fatalf("service not found: %v", err)
		}
		if !service.running || !sameFile(service.exe, exe) || !sameFile(service.config, configPath) {
			t.Fatalf("service misread: %+v", service)
		}
		u := &updater{out: os.Stdout, releases: hub.client(t), goos: runtime.GOOS, goarch: runtime.GOARCH, exe: exe,
			config: service.config, name: name, service: service, control: control, runNew: runProgram,
			healthy: func(ctx context.Context) error { return checkLocalRelay(ctx, cfg) }}
		return u.install(t.Context(), target)
	}
	expect := func(number string) {
		t.Helper()
		output, err := runProgram(t.Context(), exe, "version")
		if err != nil || strings.TrimSpace(output) != number {
			t.Fatalf("installed version %q %v; want %s", output, err, number)
		}
		if err := checkLocalRelay(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
	}

	hub.publish(t, "1.1.0", runtime.GOOS, runtime.GOARCH, build("new", "1.1.0", "."))
	if err := install("1.1.0"); err != nil {
		t.Fatal(err)
	}
	expect("1.1.0")
	_ = running.Process.Kill() // it held the kept program open

	time.Sleep(time.Second)
	hub.publish(t, "1.2.0", runtime.GOOS, runtime.GOARCH, build("broken", "1.2.0", "./testdata/broken"))
	if err := install("1.2.0"); err == nil || !strings.Contains(err.Error(), "old version is running again") {
		t.Fatalf("err=%v", err)
	}
	expect("1.1.0")
	if service, err := findInstalledService(name); err != nil || !service.running {
		t.Fatalf("%+v %v", service, err)
	}
}

// writeServiceTestCertificate stores a short-lived certificate at the default
// paths.
func writeServiceTestCertificate(t *testing.T, directory string) {
	t.Helper()
	manager, _, _ := newTestCertManager(t)
	mustSetUp(t, manager)
	if err := os.MkdirAll(filepath.Join(directory, ".certs"), 0o700); err != nil {
		t.Fatal(err)
	}
	for source, target := range map[string]string{manager.certFile: "fullchain.pem", manager.keyFile: "privkey.pem"} {
		body, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, ".certs", target), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
