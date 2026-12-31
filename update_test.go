package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGitHub serves signed releases like github.com does, including the
// redirect to another host for downloads.
type fakeGitHub struct {
	*httptest.Server
	key       *rsa.PrivateKey
	latest    string
	assets    map[string][]byte // "v1.2.3/name"
	truncated atomic.Int32      // cut this many archive downloads short
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	hub := &fakeGitHub{key: key, assets: map[string][]byte{}}
	hub.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repo/releases/latest" {
			http.Redirect(w, r, hub.URL+"/repo/releases/tag/v"+hub.latest, http.StatusFound)
			return
		}
		if name, found := strings.CutPrefix(r.URL.Path, "/repo/releases/download/"); found {
			http.Redirect(w, r, hub.URL+"/storage/"+name, http.StatusFound)
			return
		}
		body, found := hub.assets[strings.TrimPrefix(r.URL.Path, "/storage/")]
		if !found {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		if !strings.Contains(r.URL.Path, "SHA256SUMS") && hub.truncated.Add(-1) >= 0 {
			body = body[:len(body)/2]
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(hub.Close)
	return hub
}

func (hub *fakeGitHub) client(t *testing.T) *releaseClient {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&hub.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return &releaseClient{repository: hub.URL + "/repo", client: hub.Client(), retryDelay: time.Millisecond,
		key: pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})}
}

func (hub *fakeGitHub) publish(t *testing.T, number, goos, goarch string, program []byte) {
	t.Helper()
	folder := "tvb-transfer-" + goos + "-" + goarch
	name, archive := folder+".tar.gz", bytes.Buffer{}
	if goos == "windows" {
		name = folder + ".zip"
		writer := zip.NewWriter(&archive)
		file, err := writer.Create(folder + "/tvb-transfer.exe")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = file.Write(program)
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		compressed := gzip.NewWriter(&archive)
		writer := tar.NewWriter(compressed)
		if err := writer.WriteHeader(&tar.Header{Name: folder + "/tvb-transfer", Mode: 0o755, Size: int64(len(program)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = writer.Write(program)
		if err := errors.Join(writer.Close(), compressed.Close()); err != nil {
			t.Fatal(err)
		}
	}
	prefix := "v" + number + "/"
	hub.assets[prefix+name] = archive.Bytes()
	sums := fmt.Appendf(nil, "%x  other.apk\n%x  %s\n", sha256.Sum256(nil), sha256.Sum256(archive.Bytes()), name)
	digest := sha256.Sum256(sums)
	signature, err := rsa.SignPKCS1v15(rand.Reader, hub.key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	hub.assets[prefix+"SHA256SUMS.txt"], hub.assets[prefix+"SHA256SUMS.txt.sig"] = sums, signature
	hub.latest = number
}

// updateRig installs "old" as the program and publishes "new" as 1.3.0. The
// fake service runs whatever file is in place when it is started.
type updateRig struct {
	*updater
	hub     *fakeGitHub
	out     *bytes.Buffer
	calls   []string
	broken  string // program content that fails the health check
	noStart string // program content that the service manager cannot start
	loaded  string
	stopErr error
}

func (r *updateRig) Install(serviceOptions) error   { return errors.New("unexpected") }
func (r *updateRig) Uninstall(serviceOptions) error { return errors.New("unexpected") }
func (r *updateRig) Restart(serviceOptions) error   { return errors.New("unexpected") }
func (r *updateRig) Status(serviceOptions) error    { return errors.New("unexpected") }
func (r *updateRig) Stop(serviceOptions) error {
	r.calls = append(r.calls, "stop")
	if r.stopErr != nil {
		return r.stopErr
	}
	r.loaded = ""
	return nil
}
func (r *updateRig) Start(serviceOptions) error {
	body, err := os.ReadFile(r.exe)
	if err != nil {
		return err
	}
	r.calls = append(r.calls, "start "+string(body))
	if string(body) == r.noStart {
		return errors.New("service stopped during startup")
	}
	r.loaded = string(body)
	return nil
}

func newUpdateRig(t *testing.T, goos string) *updateRig {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "tvb-transfer")
	if goos == "windows" {
		exe += ".exe"
	}
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	hub := newFakeGitHub(t)
	hub.publish(t, "1.3.0", goos, "amd64", []byte("new"))
	rig := &updateRig{hub: hub, out: &bytes.Buffer{}}
	rig.updater = &updater{out: rig.out, releases: hub.client(t), current: "1.2.0", goos: goos, goarch: "amd64", exe: exe,
		config: filepath.Join(dir, "config.json"), name: "tvb-transfer", control: rig,
		service: &installedService{exe: exe, running: true},
		runNew: func(_ context.Context, program string, args ...string) (string, error) {
			rig.calls = append(rig.calls, args[0])
			if args[0] == "version" {
				return "1.3.0\n", nil
			}
			return "", nil
		},
		healthy: func(context.Context) error {
			rig.calls = append(rig.calls, "healthy")
			if rig.loaded == "" || rig.loaded == rig.broken {
				return errors.New("no answer")
			}
			return nil
		}}
	return rig
}

func (r *updateRig) expect(t *testing.T, program string, calls ...string) {
	t.Helper()
	body, err := os.ReadFile(r.exe)
	if err != nil || string(body) != program {
		t.Fatalf("installed program %q, %v; want %q\n%s", body, err, program, r.out)
	}
	if !slices.Equal(r.calls, calls) {
		t.Fatalf("calls %q; want %q", r.calls, calls)
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(r.exe), ".update-*"))
	if len(leftovers) != 0 {
		t.Fatalf("leftovers %v", leftovers)
	}
}

func TestUpdateReplacesAndRestarts(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		rig := newUpdateRig(t, goos)
		rig.hub.truncated.Store(1) // a dropped connection is retried
		target, err := rig.target(t.Context(), "")
		if err != nil || target != "1.3.0" {
			t.Fatalf("target %q %v", target, err)
		}
		// Twice, because the second run must replace the kept program.
		for range 2 {
			if err := rig.install(t.Context(), target); err != nil {
				t.Fatal(err)
			}
		}
		once := []string{"version", "check", "stop", "start new", "healthy"}
		rig.expect(t, "new", append(once, once...)...)
		if _, err := os.Stat(previousProgram(rig.exe)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUpdateWithoutRunningService(t *testing.T) {
	for name, service := range map[string]*installedService{"none": nil, "stopped": {}} {
		rig := newUpdateRig(t, "linux")
		rig.service = service
		if err := rig.install(t.Context(), "1.3.0"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		rig.expect(t, "new", "version", "check")
	}
}

func TestUpdateRollsBack(t *testing.T) {
	rig := newUpdateRig(t, "linux")
	rig.noStart = "new"
	if err := rig.install(t.Context(), "1.3.0"); err == nil || !strings.Contains(err.Error(), "old version is running again") {
		t.Fatalf("err=%v", err)
	}
	rig.expect(t, "old", "version", "check", "stop", "start new", "stop", "stop", "start old", "healthy")

	rig = newUpdateRig(t, "windows")
	rig.broken = "new"
	if err := rig.install(t.Context(), "1.3.0"); err == nil || !strings.Contains(err.Error(), "old version is running again") {
		t.Fatalf("err=%v", err)
	}
	rig.expect(t, "old", "version", "check", "stop", "start new", "healthy", "stop", "stop", "start old", "healthy")
	if rig.loaded != "old" {
		t.Fatal("the old version is not running")
	}
}

func TestUpdateRejectsBadReleasesBeforeStopping(t *testing.T) {
	archive := "v1.3.0/tvb-transfer-linux-amd64.tar.gz"
	for name, test := range map[string]struct {
		breakIt func(*updateRig)
		calls   []string
	}{
		"tampered archive": {func(r *updateRig) { r.hub.assets[archive] = append(r.hub.assets[archive], 0) }, nil},
		"tampered list":    {func(r *updateRig) { r.hub.assets["v1.3.0/SHA256SUMS.txt"][0] ^= 1 }, nil},
		"foreign key":      {func(r *updateRig) { r.releases.key = releaseKeyPEM }, nil},
		"unsigned":         {func(r *updateRig) { delete(r.hub.assets, "v1.3.0/SHA256SUMS.txt.sig") }, nil},
		"broken download":  {func(r *updateRig) { r.hub.truncated.Store(100) }, nil},
		"platform missing": {func(r *updateRig) { r.goarch = "arm64" }, nil},
		"old release under a new number": {func(r *updateRig) {
			r.runNew = func(context.Context, string, ...string) (string, error) { return "1.1.0\n", nil }
		}, nil},
		"config rejected": {func(r *updateRig) {
			r.runNew = func(_ context.Context, program string, args ...string) (string, error) {
				// Only the new program rejects it.
				if args[0] == "check" && program != r.exe {
					return "certificate expired", errors.New("exit status 1")
				}
				return "1.3.0\n", nil
			}
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newUpdateRig(t, "linux")
			test.breakIt(rig)
			if err := rig.install(t.Context(), "1.3.0"); err == nil {
				t.Fatal("accepted")
			}
			rig.expect(t, "old", test.calls...)
		})
	}
}

func TestUpdateStopFailureChangesNothing(t *testing.T) {
	rig := newUpdateRig(t, "linux")
	rig.stopErr = errors.New("timed out")
	if err := rig.install(t.Context(), "1.3.0"); err == nil {
		t.Fatal("ignored")
	}
	rig.expect(t, "old", "version", "check", "stop", "start old")
}

func TestUpdateTarget(t *testing.T) {
	rig := newUpdateRig(t, "linux")
	for current, want := range map[string]string{"1.2.9": "1.3.0", "1.3.0": "", "1.10.0": "", "dev": "1.3.0"} {
		rig.current = current
		if got, err := rig.target(t.Context(), ""); err != nil || got != want {
			t.Fatalf("%s: %q %v", current, got, err)
		}
	}
	if got, err := rig.target(t.Context(), "1.2.5"); err != nil || got != "1.2.5" {
		t.Fatalf("%q %v", got, err)
	}
	rig.hub.latest = "../evil"
	if _, err := rig.target(t.Context(), ""); err == nil {
		t.Fatal("accepted a strange tag")
	}
}

func TestReleaseNoticeOnlyForNewerVersions(t *testing.T) {
	defer func(old string) { version = old }(version)
	client := &releaseClient{latest: "1.10.0"}
	for current, want := range map[string]string{"1.9.9": "1.10.0", "1.10.0": "", "2.0.0": "", "dev": ""} {
		version = current
		if got := client.available(); got != want {
			t.Fatalf("%s: %q", current, got)
		}
	}
}

func TestBuiltInReleaseKeyIsUsable(t *testing.T) {
	err := verifyReleaseSignature(releaseKeyPEM, []byte("list"), make([]byte, 512))
	if err == nil || !strings.Contains(err.Error(), "signature is wrong") {
		t.Fatalf("err=%v", err)
	}
}

func TestPreviousProgram(t *testing.T) {
	for exe, want := range map[string]string{"tvb-transfer": "tvb-transfer.old", "tvb-transfer.exe": "tvb-transfer.old.exe"} {
		if got := previousProgram(exe); got != want {
			t.Fatalf("%s: %s", exe, got)
		}
	}
}

func TestParseSystemdShow(t *testing.T) {
	service, err := parseSystemdShow("LoadState=loaded\nUser=tvb\nActiveState=active\nExecStart={ path=/opt/tvb/tvb-transfer ; argv[]=/opt/tvb/tvb-transfer -config /opt/tvb/config.json ; ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }\n")
	if err != nil || *service != (installedService{"/opt/tvb/tvb-transfer", "/opt/tvb/config.json", true, "tvb"}) {
		t.Fatalf("%+v %v", service, err)
	}
	if service, err := parseSystemdShow("LoadState=not-found\nActiveState=inactive\n"); service != nil || err != nil {
		t.Fatalf("%+v %v", service, err)
	}
}

func TestCheckLocalRelayRequiresStableAnswers(t *testing.T) {
	t.Parallel()
	var status atomic.Int32
	status.Store(http.StatusUnauthorized)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(int(status.Load())) }))
	defer server.Close()
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	cfg := config{listen: "0.0.0.0:" + port, tls: tlsOptions{enabled: true, serverName: "tv.example.org"}}
	if err := checkLocalRelay(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	status.Store(http.StatusBadGateway)
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	if err := checkLocalRelay(ctx, cfg); err == nil {
		t.Fatal("a failing relay was accepted")
	}
}

func TestUpdateRepairsRelayThatIsAlreadyDown(t *testing.T) {
	reject := func(_ context.Context, _ string, args ...string) (string, error) {
		if args[0] == "check" {
			return "certificate expired", errors.New("exit status 1")
		}
		return "1.3.0\n", nil
	}
	rig := newUpdateRig(t, "linux")
	rig.runNew = reject
	if err := rig.install(t.Context(), "1.3.0"); err != nil {
		t.Fatal(err)
	}
	rig.expect(t, "new", "healthy", "stop", "start new")

	// A working relay must not be restarted into a configuration that fails.
	rig = newUpdateRig(t, "linux")
	rig.runNew, rig.loaded = reject, "old"
	if err := rig.install(t.Context(), "1.3.0"); err == nil {
		t.Fatal("accepted")
	}
	rig.expect(t, "old", "healthy")
}

func TestUpdateFailedRollbackNamesTheRightRemedy(t *testing.T) {
	rig := newUpdateRig(t, "linux")
	rig.healthy = func(context.Context) error { return errors.New("port taken") }
	err := rig.install(t.Context(), "1.3.0")
	if err == nil || !strings.Contains(err.Error(), "back in place") || strings.Contains(err.Error(), "rename") {
		t.Fatalf("err=%v", err)
	}
	rig.expect(t, "old", "version", "check", "stop", "start new", "stop", "stop", "start old")
}
