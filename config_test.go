package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func configTestPaths(t *testing.T) (executable, cwd string) {
	t.Helper()
	root := t.TempDir()
	executable = filepath.Join(root, "program", "tvb-transfer.exe")
	cwd = filepath.Join(root, "working")
	for _, directory := range []string{filepath.Dir(executable), cwd} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return executable, cwd
}

func configTestWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestConfigDefaultsWithoutFile(t *testing.T) {
	executable, cwd := configTestPaths(t)
	cfg, probe, count, err := parseConfigAt(nil, executable, cwd)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.listen != "0.0.0.0:18080" || cfg.quality != "720p" || cfg.maxBandwidth != 0 || cfg.configPath != "" {
		t.Fatalf("unexpected no-file defaults: %+v", cfg)
	}
	if cfg.proxy != "http://127.0.0.1:7897" || cfg.delay != 30*time.Second || probe || count != 6 {
		t.Fatalf("unexpected defaults or probe options: %+v probe=%v count=%d", cfg, probe, count)
	}
}

func TestConfigDiscoveryAndExplicitPath(t *testing.T) {
	executable, cwd := configTestPaths(t)
	adjacent := filepath.Join(filepath.Dir(executable), "config.json")
	working := filepath.Join(cwd, "config.json")
	configTestWrite(t, working, `{"listen_host":"127.0.0.1","listen_port":19000,"quality":"720p"}`)
	cfg, _, _, err := parseConfigAt(nil, executable, cwd)
	if err != nil || cfg.listen != "127.0.0.1:19000" || cfg.configPath != working {
		t.Fatalf("working-directory fallback: cfg=%+v err=%v", cfg, err)
	}
	configTestWrite(t, adjacent, `{"listen_host":"0.0.0.0","listen_port":19001,"quality":"1080p"}`)
	cfg, _, _, err = parseConfigAt(nil, executable, cwd)
	if err != nil || cfg.listen != "0.0.0.0:19001" || cfg.configPath != adjacent {
		t.Fatalf("executable-neighbor precedence: cfg=%+v err=%v", cfg, err)
	}
	custom := filepath.Join(cwd, "custom.json")
	configTestWrite(t, custom, `{"listen_host":"localhost","listen_port":19002,"quality":"auto"}`)
	for _, args := range [][]string{{"-config", "custom.json"}, {"-config=custom.json"}, {"--config", custom}} {
		cfg, _, _, err = parseConfigAt(args, executable, cwd)
		if err != nil || cfg.listen != "localhost:19002" || cfg.quality != "auto" || cfg.configPath != custom {
			t.Errorf("explicit config %v: cfg=%+v err=%v", args, cfg, err)
		}
	}
}

func TestConfigCommandLineOverridesAndExplicitZeros(t *testing.T) {
	executable, cwd := configTestPaths(t)
	configTestWrite(t, filepath.Join(filepath.Dir(executable), "config.json"), `{
		"listen_host":"localhost","listen_port":19003,"quality":"720p", "max_bandwidth":1000000,
		"live_delay":"45s","timeout":"25s","cache_mb":16,"retries":3,"connections":8,"prefetch":8
	}`)
	args := []string{"-listen", "[::1]:19004", "-quality", "1080p", "-max-bandwidth", "0",
		"-live-delay", "0s", "-timeout", "12s", "-cache-mb", "32", "-retries", "0", "-connections", "1", "-prefetch", "0", "-probe", "-probe-segments", "2"}
	cfg, probe, count, err := parseConfigAt(args, executable, cwd)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.listen != "[::1]:19004" || cfg.quality != "1080p" || cfg.maxBandwidth != 0 || cfg.delay != 0 || cfg.retries != 0 || cfg.prefetch != 0 || cfg.concurrency != 1 || cfg.cacheBytes != 32<<20 || cfg.timeout != 12*time.Second || !probe || count != 2 {
		t.Fatalf("CLI overrides were lost: %+v probe=%v count=%d", cfg, probe, count)
	}
	configTestWrite(t, filepath.Join(filepath.Dir(executable), "config.json"), `{"max_bandwidth":0,"live_delay":"0s","retries":0,"connections":1,"prefetch":0}`)
	cfg, _, _, err = parseConfigAt(nil, executable, cwd)
	if err != nil || cfg.retries != 0 || cfg.prefetch != 0 || cfg.delay != 0 || cfg.concurrency != 1 {
		t.Fatalf("explicit JSON zero values were replaced by defaults: cfg=%+v err=%v", cfg, err)
	}
}

func TestConfigMissingExplicitFileAndHelp(t *testing.T) {
	executable, cwd := configTestPaths(t)
	for _, args := range [][]string{{"-config", "missing.json"}, {"-config="}} {
		if _, _, _, err := parseConfigAt(args, executable, cwd); err == nil {
			t.Errorf("missing/empty explicit config should fail: %v", args)
		}
	}
	configTestWrite(t, filepath.Join(filepath.Dir(executable), "config.json"), "not JSON")
	for _, args := range [][]string{{"-h"}, {"-config", "missing.json", "-h"}, {"--help"}} {
		if _, _, _, err := parseConfigAt(args, executable, cwd); !errors.Is(err, flag.ErrHelp) {
			t.Errorf("help must not depend on config validity: %v error=%v", args, err)
		}
	}
}

func TestConfigRejectsMalformedAndUnsupportedJSON(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"empty", "", "JSON object"},
		{"truncated", `{"listen_port":`, "invalid config"},
		{"unknown", `{"listen_por":18080}`, "unknown field"},
		{"wrong type", `{"listen_port":"18080"}`, "cannot unmarshal"},
		{"null field", `{"listen_port":null}`, "cannot be null"},
		{"null object", `null`, "JSON object"},
		{"array", `[]`, "JSON object"},
		{"extra object", `{} {}`, "exactly one"},
		{"trailing garbage", `{} trailing`, "exactly one"},
		{"too large", `{"source":"` + strings.Repeat("a", 1<<20) + `"}`, "exceeds 1 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			executable, cwd := configTestPaths(t)
			configTestWrite(t, filepath.Join(filepath.Dir(executable), "config.json"), tc.body)
			_, _, _, err := parseConfigAt(nil, executable, cwd)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v; want error containing %q", err, tc.want)
			}
		})
	}
}

func TestConfigBindHosts(t *testing.T) {
	for _, tc := range []struct{ host, want string }{
		{"0.0.0.0", "0.0.0.0:18080"}, {"localhost", "localhost:18080"},
		{"::", "[::]:18080"}, {"[::1]", "[::1]:18080"},
		{"fe80::1%eth0", "[fe80::1%eth0]:18080"},
	} {
		t.Run(tc.host, func(t *testing.T) {
			values := defaultFileConfig()
			values.ListenHost = tc.host
			cfg, err := validateConfig(values, 6)
			if err != nil || cfg.listen != tc.want {
				t.Fatalf("host=%q bind=%q error=%v", tc.host, cfg.listen, err)
			}
		})
	}
	for _, host := range []string{"localhost:18080", "http://localhost", "[localhost]", "[::1", "bad host", "fe80::1%"} {
		values := defaultFileConfig()
		values.ListenHost = host
		if _, err := validateConfig(values, 6); err == nil {
			t.Errorf("invalid bind host %q accepted", host)
		}
	}
}

func TestConfigRejectsInvalidSettings(t *testing.T) {
	for _, body := range []string{
		`{"listen_port":0}`, `{"listen_port":65536}`, `{"quality":"4k"}`,
		`{"live_delay":"later"}`, `{"live_delay":"-1s"}`, `{"timeout":"0s"}`,
		`{"max_bandwidth":-1}`, `{"cache_mb":0}`, `{"retries":-1}`,
		`{"connections":0}`, `{"prefetch":17}`, `{"connections":1,"prefetch":1}`,
		`{"proxy":"socks5://127.0.0.1:7897"}`, `{"page":"relative"}`, `{"source":"relative"}`,
	} {
		t.Run(body, func(t *testing.T) {
			executable, cwd := configTestPaths(t)
			configTestWrite(t, filepath.Join(filepath.Dir(executable), "config.json"), body)
			if _, _, _, err := parseConfigAt(nil, executable, cwd); err == nil {
				t.Fatalf("invalid config was accepted: %s", body)
			}
		})
	}
	executable, cwd := configTestPaths(t)
	for _, args := range [][]string{{"-listen="}, {"-listen", "localhost"}, {"-probe-segments", "0"}, {"extra"}, {"-unknown"}} {
		if _, _, _, err := parseConfigAt(args, executable, cwd); err == nil {
			t.Errorf("invalid command line accepted: %v", args)
		}
	}
}
