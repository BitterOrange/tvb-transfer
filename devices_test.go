package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	vectorKey       = "MHYwEAYHKoZIzj0CAQYFK4EEACIDYgAEKwBSLMXU8HP6no-Zr7Mcphv5sIAk2s63lFXYUggN7TiVLOSr68NhjVhWyf1hsWH8MoEDP74PbXkh3NTDww50lhy2qxbq9_Q9nr5j8gUyt9RW4IETSzeaT6WOCib7aG5P"
	vectorDevice    = "92ZTTRAeVa4aosdV0SfuuQR285Rm9g32fRl8c-5GpY0"
	vectorNonce     = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8gISIjJCUmJygpKissLS4vMDEyMzQ1Njc"
	vectorSignature = "MGYCMQCKJF4ZmXnLfUkkM6hRSVCIygdlRNiGtbl5fccz6DVAE5PqfDGP6-HMUXyLDEGkNN0CMQD5fHlphA0EPIwg1rY8llQt0J4F5yk8HrfUlW9VGN8pegyKx21TlaP2X1xdu_oZoM0"
)

func bindTestDevice(t *testing.T, path, account, device string) {
	t.Helper()
	if err := updateDeviceDatabase(path, time.Now(), true, func(d *deviceDatabase) error {
		return d.bind(account, device, true, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
}

func inviteTestAccount(t *testing.T, path, account string, now time.Time, ttl time.Duration) (code string) {
	t.Helper()
	if err := updateDeviceDatabase(path, now, true, func(d *deviceDatabase) error {
		code = d.invite(account, now.Add(ttl))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return code
}

func TestDeviceDatabaseIsStrict(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".devices.json")
	if _, err := loadDeviceDatabase(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	other := newTestTV(t, "P-384").id
	bindTestDevice(t, path, "mum", vectorDevice)
	bindTestDevice(t, path, "viewer", other)
	inviteTestAccount(t, path, "mum", time.Now(), time.Hour)
	inviteTestAccount(t, path, "viewer", time.Now(), time.Hour)
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if database, err := loadDeviceDatabase(path); err != nil || len(database.Accounts) != 2 || len(database.Invitations) != 2 {
		t.Fatalf("%+v %v", database, err)
	}
	if info, _ := os.Stat(path); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	replace := func(old, new string) []byte {
		if !bytes.Contains(good, []byte(old)) {
			t.Fatalf("fixture lacks %s", old)
		}
		return bytes.Replace(good, []byte(old), []byte(new), 1)
	}
	hash := string(regexp.MustCompile(`"code_hash": "\w+"`).Find(good))
	for name, body := range map[string][]byte{
		"empty":              nil,
		"truncated":          good[:len(good)/2],
		"null":               []byte("null"),
		"version":            replace(`"version": 1`, `"version": 2`),
		"unknown field":      replace(`"version": 1`, `"version": 1, "note": "x"`),
		"duplicate field":    replace(`"version": 1`, `"version": 1, "version": 1`),
		"null field":         replace(`"`+other+`"`, `null`),
		"no invitations":     []byte(`{"version":1,"accounts":[]}`),
		"second object":      append(bytes.Clone(good), "{}"...),
		"bad account":        replace(`"mum"`, `"mum:x"`),
		"duplicate account":  replace(`"viewer"`, `"mum"`),
		"duplicate device":   replace(other, vectorDevice),
		"bad device":         replace(other, other[:42]),
		"loose device":       replace(vectorDevice, vectorDevice[:42]+"1"),
		"bad time":           replace(`"bound_at": "2`, `"bound_at": "x`),
		"bad hash":           replace(hash, `"code_hash": "00"`),
		"missing expiry":     []byte(`{"version":1,"accounts":[],"invitations":[{"account":"mum",` + strings.Replace(hash, ": ", ":", 1) + `}]}`),
		"second invitation":  []byte(strings.Replace(string(good), `"viewer",`+"\n      \"code_hash\"", `"mum",`+"\n      \"code_hash\"", 1)),
		"larger than 1 MiB":  append(bytes.Clone(good), bytes.Repeat([]byte(" "), maxUserDatabaseBytes)...),
		"field of the users": replace(`"version": 1`, `"version": 1, "users": []`),
	} {
		if bytes.Equal(body, good) {
			t.Fatalf("%s: fixture unchanged", name)
		}
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadDeviceDatabase(path); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: err=%v", name, err)
		}
		err := updateDeviceDatabase(path, time.Now(), true, func(*deviceDatabase) error { t.Fatal("broken file changed"); return nil })
		if after, _ := os.ReadFile(path); err == nil || !bytes.Equal(after, body) {
			t.Fatalf("%s: a broken file was replaced (%v)", name, err)
		}
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(t.TempDir(), ".devices.json")
		if err := os.Symlink(link+".missing", link); err != nil {
			t.Fatal(err)
		}
		if _, err := loadDeviceDatabase(link); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dangling symlink: %v", err)
		}
	}
}

func TestDeviceDatabaseWritersShareTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".devices.json")
	// The lock belongs to an open file, so goroutines exclude each other like
	// the server and the CLI do.
	const writers = 12
	var group sync.WaitGroup
	for i := range writers {
		group.Go(func() {
			account := fmt.Sprintf("viewer%d", i)
			if err := updateDeviceDatabase(path, time.Now(), true, func(d *deviceDatabase) error {
				d.invite(account, time.Now().Add(time.Hour))
				return nil
			}); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	database, err := loadDeviceDatabase(path)
	if err != nil || len(database.Invitations) != writers {
		t.Fatalf("lost updates: %d %v", len(database.Invitations), err)
	}

	unlock, err := lockFile(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, unlock)
	if err := updateDeviceDatabase(path, time.Now(), false, func(*deviceDatabase) error { return nil }); err != nil {
		t.Fatalf("did not wait for the lock: %v", err)
	}
	if unlock, err = lockFile(path + ".lock"); err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := updateDeviceDatabase(path, time.Now(), false, func(*deviceDatabase) error { return nil }); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("entered a locked file: %v", err)
	}
}

func TestInvitations(t *testing.T) {
	path, now := filepath.Join(t.TempDir(), ".devices.json"), time.Now()
	first := inviteTestAccount(t, path, "mum", now, time.Hour)
	code := inviteTestAccount(t, path, "mum", now, time.Hour)
	expired := inviteTestAccount(t, path, "viewer", now.Add(-2*time.Hour), time.Hour)
	if !regexp.MustCompile(`^([2-9A-HJKMNP-Z]{4}-){2}[2-9A-HJKMNP-Z]{4}$`).MatchString(code) || first == code {
		t.Fatalf("codes %q %q", first, code)
	}
	if body, _ := os.ReadFile(path); bytes.Contains(body, []byte(code)) || bytes.Contains(body, []byte(strings.ReplaceAll(code, "-", ""))) {
		t.Fatal("the file contains the code")
	}
	redeem := func(code, device string, replace bool) error {
		return updateDeviceDatabase(path, now, false, func(d *deviceDatabase) error {
			_, err := d.redeem(code, device, replace, now)
			return err
		})
	}
	for _, wrong := range []string{first, expired, "", "XXXX-XXXX-XXXX"} {
		if err := redeem(wrong, vectorDevice, false); !errors.Is(err, errInvitation) {
			t.Fatalf("code %q: %v", wrong, err)
		}
	}
	if err := redeem(" "+strings.ToLower(strings.ReplaceAll(code, "-", " ")), vectorDevice, false); err != nil {
		t.Fatal(err)
	}
	if err := redeem(code, vectorDevice, false); !errors.Is(err, errInvitation) {
		t.Fatalf("used twice: %v", err)
	}
	if database, err := loadDeviceDatabase(path); err != nil || len(database.Invitations) != 0 || database.deviceOf("mum") != vectorDevice {
		t.Fatalf("expired invitations were kept: %+v %v", database, err)
	}
}

func TestDevicesCLI(t *testing.T) {
	directory := t.TempDir()
	configPath, path := filepath.Join(directory, "config.json"), filepath.Join(directory, ".devices.json")
	if err := os.WriteFile(configPath, []byte(`{"tls":{"server_name":"tvb.example.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	command := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runDevicesCLI(append([]string{"-config", configPath}, args...), &out)
		return out.String(), err
	}
	expect := func(want string, args ...string) string {
		t.Helper()
		out, err := command(args...)
		if err != nil {
			out += err.Error()
		}
		if !strings.Contains(out, want) {
			t.Fatalf("%q: %q; want %q", args, out, want)
		}
		return out
	}
	expect("devices invite", "list")
	expect("devices invite", "revoke", "mum")
	for _, args := range [][]string{{}, {"bogus"}, {"invite"}, {"invite", "a:b"}, {"invite", "-ttl", "30s", "mum"}, {"invite", "-ttl", "721h", "mum"},
		{"add", "mum"}, {"add", "mum", "short"}, {"list", "mum"}} {
		if out, err := command(args...); err == nil {
			t.Fatalf("%q accepted: %s", args, out)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused command created the file")
	}
	expect("bound to mum. Its check code is 629 821", "add", "mum", vectorDevice)
	other := newTestTV(t, "P-384").id
	expect("add -replace", "add", "mum", other)
	expect("another account", "add", "viewer", vectorDevice)
	out := expect("already has a TV (check code 629 821)", "invite", "-ttl", "1m", "mum")
	code := regexp.MustCompile(`\w{4}-\w{4}-\w{4}`).FindString(out)
	out = expect("mum\topen invitation\texpires ", "list")
	if code == "" || strings.Contains(out, code) || !strings.Contains(out, "mum\tcheck code 629 821\tdevice "+vectorDevice+"\tbound ") {
		t.Fatalf("code %q list %q", code, out)
	}
	expect("bound to mum", "add", "-replace", "mum", other)
	expect("removed", "revoke", "mum")
	if out, err := command("list"); err != nil || out != "" {
		t.Fatalf("%q %v", out, err)
	}
	expect("neither", "revoke", "mum")
	if err := runDevicesCLI([]string{"-h"}, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestSetupKeepsBoundTVsWithoutPasswordAccount(t *testing.T) {
	directory := t.TempDir()
	accounts := &fakeAccounts{owner: "tvb"}
	w := &setupWizard{out: io.Discard, system: &fakeSetupSystem{accounts: accounts}, account: "tvb", configPath: filepath.Join(directory, "config.json")}
	w.values = defaultFileConfig()
	if err := w.resolve(); err != nil {
		t.Fatal(err)
	}
	devices := filepath.Join(directory, ".devices.json")
	bindTestDevice(t, devices, "mum", vectorDevice)
	s := &script{t: t, answers: [][2]string{{"添加一个密码账号", ""}}}
	w.prompt = s.prompter()
	if err := w.setUpAccount(t.Context()); err != nil || len(s.answers) != 0 {
		t.Fatalf("err=%v left=%v", err, s.answers)
	}
	if err := w.handOver(); err != nil {
		t.Fatal(err)
	}
	var given []string
	for _, path := range accounts.given {
		if strings.HasPrefix(path, devices) {
			given = append(given, path)
		}
	}
	if !reflect.DeepEqual(given, []string{devices, devices + ".lock"}) {
		t.Fatalf("handed over %v", accounts.given)
	}
	if err := os.WriteFile(devices, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.setUpAccount(t.Context()); err == nil || !strings.Contains(err.Error(), "device database") {
		t.Fatalf("broken file: %v", err)
	}
}

// The file format is shared with older and newer versions.
func TestDeviceDatabaseFormat(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.FixedZone("", 8*3600))
	database := deviceDatabase{Version: 1, Accounts: []deviceBinding{}, Invitations: []deviceInvitation{}}
	if err := database.bind("mum", vectorDevice, false, at); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(database)
	if want := `{"version":1,"accounts":[{"account":"mum","device":"` + vectorDevice + `","bound_at":"2026-01-01T19:04:05Z"}],"invitations":[]}`; string(body) != want {
		t.Fatalf("%s", body)
	}
}
