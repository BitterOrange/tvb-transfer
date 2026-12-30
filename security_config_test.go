package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecurityConfigDefaultsAndExplicitDisable(t *testing.T) {
	executable, cwd := configTestPaths(t)
	for _, body := range []string{"", `{"listen_port":18080,"quality":"720p"}`} {
		if body != "" {
			configTestWrite(t, filepath.Join(filepath.Dir(executable), "config.json"), body)
		}
		cfg, _, _, err := parseConfigAt(nil, executable, cwd)
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.tls.enabled || !cfg.auth.enabled || cfg.tls.serverName == "" {
			t.Fatal("missing security fields unexpectedly disabled HTTPS or authentication")
		}
		if cfg.tls.certFile != filepath.Join(filepath.Dir(executable), ".certs", "fullchain.pem") || cfg.auth.usersFile != filepath.Join(filepath.Dir(executable), ".users.json") {
			t.Fatalf("default security paths do not follow executable/config directory: %+v %+v", cfg.tls, cfg.auth)
		}
	}
	configTestWrite(t, filepath.Join(filepath.Dir(executable), "config.json"), `{"tls":{"enabled":false,"cert_file":"","key_file":"","server_name":""},"auth":{"enabled":false,"users_file":""}}`)
	cfg, _, _, err := parseConfigAt(nil, executable, cwd)
	if err != nil || cfg.tls.enabled || cfg.auth.enabled {
		t.Fatalf("deliberately disabling both protections failed: %v", err)
	}
}

func TestSecurityConfigResolvesPathsRelativeToSelectedFile(t *testing.T) {
	executable, cwd := configTestPaths(t)
	settings := filepath.Join(cwd, "settings")
	if err := os.MkdirAll(settings, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(settings, "relay.json")
	configTestWrite(t, configPath, `{"tls":{"cert_file":"certificates/chain.pem","key_file":"certificates/private.pem","server_name":"STREAM.Example.Test."},"auth":{"users_file":"private/users.json"}}`)
	cfg, _, _, err := parseConfigAt([]string{"-config", filepath.Join("settings", "relay.json")}, executable, cwd)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.tls.certFile != filepath.Join(settings, "certificates", "chain.pem") || cfg.tls.keyFile != filepath.Join(settings, "certificates", "private.pem") || cfg.auth.usersFile != filepath.Join(settings, "private", "users.json") {
		t.Fatalf("security file paths were resolved against the wrong directory: %+v %+v", cfg.tls, cfg.auth)
	}
	if cfg.tls.serverName != "stream.example.test" {
		t.Fatalf("hostname normalization=%q", cfg.tls.serverName)
	}
	// Parsing configuration is separate from validating files, so users add and
	// certificate installation can be performed before normal server startup.
	if _, err := os.Stat(cfg.auth.usersFile); !os.IsNotExist(err) {
		t.Fatalf("configuration parsing created/read an account file: %v", err)
	}
}

func TestSecurityConfigRejectsPlaintextAuthenticationAndInvalidSettings(t *testing.T) {
	for _, body := range []string{
		`{"tls":{"enabled":false}}`,
		`{"tls":{"enabled":false},"auth":{"enabled":true}}`,
		`{"tls":{"cert_file":""}}`,
		`{"tls":{"key_file":"  "}}`,
		`{"tls":{"server_name":""}}`,
		`{"tls":{"server_name":"https://stream.example.test"}}`,
		`{"tls":{"server_name":"stream.example.test:8443"}}`,
		`{"tls":{"server_name":"*.example.test"}}`,
		`{"tls":{"server_name":"bad_name.example.test"}}`,
		`{"tls":{"server_name":"-bad.example.test"}}`,
		`{"tls":{"server_name":"bad..example.test"}}`,
		`{"auth":{"users_file":""}}`,
		`{"tls":null}`, `{"auth":null}`,
		`{"tls":{"enabled":null}}`, `{"tls":{"cert_file":null}}`, `{"tls":{"key_file":null}}`, `{"tls":{"server_name":null}}`,
		`{"auth":{"enabled":null}}`, `{"auth":{"users_file":null}}`,
		`{"tls":{"unexpected":true}}`, `{"auth":{"password":"not-permitted"}}`,
	} {
		t.Run(body, func(t *testing.T) {
			executable, cwd := configTestPaths(t)
			configTestWrite(t, filepath.Join(filepath.Dir(executable), "config.json"), body)
			if _, _, _, err := parseConfigAt(nil, executable, cwd); err == nil {
				t.Fatal("unsafe or malformed security configuration accepted")
			}
		})
	}
}

func TestServerStartupMissingCertificateFailsClosed(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "config.json")
	configTestWrite(t, configPath, `{"listen_host":"127.0.0.1","prefetch":0,"tls":{"cert_file":"missing-chain.pem","key_file":"missing-key.pem","server_name":"stream.example.test"},"auth":{"users_file":"missing-users.json"}}`)
	if err := run([]string{"-config", configPath}); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("server did not reject missing HTTPS files before accepting requests: %v", err)
	}
}
