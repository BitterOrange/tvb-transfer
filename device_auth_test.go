package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const deviceTestHost = "tvb.example.com"

// testTV does what the TV app does.
type testTV struct {
	private *ecdsa.PrivateKey
	key, id string
}

func newTestTV(t *testing.T, curve string) testTV {
	t.Helper()
	private, err := ecdsa.GenerateKey(map[string]elliptic.Curve{"P-256": elliptic.P256(), "P-384": elliptic.P384(), "P-521": elliptic.P521()}[curve], rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&private.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	id := sha256.Sum256(der)
	return testTV{private, deviceBase64.EncodeToString(der), deviceBase64.EncodeToString(id[:])}
}

func (tv testTV) sign(host, nonce string) string {
	digest := sha512.Sum384([]byte("tvb-transfer/device-token/v1\n" + host + "\n" + tv.id + "\n" + nonce))
	signature, err := ecdsa.SignASN1(rand.Reader, tv.private, digest[:])
	if err != nil {
		panic(err)
	}
	return deviceBase64.EncodeToString(signature)
}

func (tv testTV) login(nonce string) string {
	return "TVB-Device " + strings.Join([]string{tv.id, tv.key, nonce, tv.sign(deviceTestHost, nonce)}, ".")
}

type deviceRig struct {
	t             *testing.T
	auth          *authenticator
	now           time.Time
	users, path   string
	verifications int
	reached       []string // paths that got past the authenticator
}

func newDeviceRig(t *testing.T, users []authUser, prepare func(path string)) *deviceRig {
	t.Helper()
	directory := t.TempDir()
	rig := &deviceRig{t: t, users: filepath.Join(directory, ".users.json"), path: filepath.Join(directory, ".devices.json")}
	if users != nil {
		writeAuthTestUsers(t, rig.users, users...)
	}
	if prepare != nil {
		prepare(rig.path)
	}
	var err error
	rig.auth, err = newAuthenticator(authOptions{enabled: true, usersFile: rig.users, devicesFile: rig.path, serverName: deviceTestHost})
	if err != nil {
		t.Fatal(err)
	}
	rig.now = time.Now()
	rig.auth.now = func() time.Time { return rig.now }
	verify := rig.auth.devices.verify
	rig.auth.devices.verify = func(key *ecdsa.PublicKey, digest, signature []byte) bool {
		rig.verifications++
		return verify(key, digest, signature)
	}
	return rig
}

func (r *deviceRig) do(request *http.Request) *httptest.ResponseRecorder {
	r.t.Helper()
	response := httptest.NewRecorder()
	r.auth.Wrap(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		r.reached = append(r.reached, request.URL.Path)
	})).ServeHTTP(response, request)
	return response
}

func (r *deviceRig) get(path, authorization string) *httptest.ResponseRecorder {
	r.t.Helper()
	request := httptest.NewRequest(http.MethodGet, "https://"+deviceTestHost+path, nil)
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	return r.do(request)
}

func (r *deviceRig) nonce() string {
	r.t.Helper()
	r.now = r.now.Add(time.Millisecond)
	response := r.get("/device/challenge", "")
	var body struct{ Nonce string }
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusOK || body.Nonce == "" || response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Content-Type-Options") != "nosniff" {
		r.t.Fatalf("challenge: %d %v %q", response.Code, response.Header(), response.Body)
	}
	return body.Nonce
}

func (r *deviceRig) token(tv testTV) string {
	r.t.Helper()
	response := r.get("/device/token", tv.login(r.nonce()))
	var body struct {
		Token      string
		RenewAfter int `json:"renew_after"`
		ExpiresIn  int `json:"expires_in"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusOK || len(body.Token) != 43 || body.RenewAfter != 1800 || body.ExpiresIn != 3600 || response.Header().Get("Cache-Control") != "no-store" {
		r.t.Fatalf("token: %d %q", response.Code, response.Body)
	}
	return body.Token
}

func (r *deviceRig) expect(response *httptest.ResponseRecorder, status int, challenge string) {
	r.t.Helper()
	header := response.Header()
	if response.Code != status || header.Get("WWW-Authenticate") != challenge || len(header.Values("WWW-Authenticate")) > 1 {
		r.t.Fatalf("status %d challenge %q body %q; want %d %q", response.Code, header.Values("WWW-Authenticate"), response.Body, status, challenge)
	}
	if status != http.StatusOK && (header.Get("Cache-Control") != "no-store" || header.Get("X-Content-Type-Options") != "nosniff") {
		r.t.Fatalf("headers of the refusal: %v", header)
	}
}

const (
	basicChallenge   = `Basic realm="TVB", charset="UTF-8"`
	unknownChallenge = `TVB-Device error="unknown_device"`
	invalidChallenge = `TVB-Device error="invalid_token"`
)

func TestDeviceVector(t *testing.T) {
	if checkCode(vectorDevice) != "629821" || displayCheckCode(vectorDevice) != "629 821" {
		t.Fatalf("check code %s", checkCode(vectorDevice))
	}
	key, _ := deviceBase64.DecodeString(vectorKey)
	signature, _ := deviceBase64.DecodeString(vectorSignature)
	if id := sha256.Sum256(key); deviceBase64.EncodeToString(id[:]) != vectorDevice {
		t.Fatal("device id")
	}
	d := &deviceLogin{verify: ecdsa.VerifyASN1}
	if !d.verifySignature(key, deviceMessage(deviceTestHost, vectorDevice, vectorNonce), signature) {
		t.Fatal("signature refused")
	}
	if d.verifySignature(key, deviceMessage("other.example.com", vectorDevice, vectorNonce), signature) {
		t.Fatal("signature accepted for another host")
	}
}

// Without the file every answer is what it was before TVs could log in.
func TestMissingDevicesFileChangesNothing(t *testing.T) {
	rig := newDeviceRig(t, []authUser{{Username: "viewer", PasswordHash: authTestHash(t)}}, nil)
	const refusal = "HTTP/1.1 401 Unauthorized\r\nConnection: close\r\nCache-Control: no-store\r\nContent-Type: text/plain; charset=utf-8\r\nVary: Authorization\r\nWww-Authenticate: " + basicChallenge + "\r\nX-Content-Type-Options: nosniff\r\n\r\nauthentication required\n"
	for _, path := range []string{"/device/challenge", "/device/token", "/bind?d=" + vectorDevice, "/hls/live.m3u8", "/healthz"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			for _, authorization := range []string{"", "Bearer x", "TVB-Device a.b.c.d"} {
				request := httptest.NewRequest(method, "https://"+deviceTestHost+path, nil)
				if authorization != "" {
					request.Header.Set("Authorization", authorization)
				}
				var got bytes.Buffer
				if err := rig.do(request).Result().Write(&got); err != nil || got.String() != refusal {
					t.Fatalf("%s %s: %q", method, path, got.String())
				}
			}
		}
	}
	request := httptest.NewRequest(http.MethodGet, "https://"+deviceTestHost+"/bind", nil)
	request.SetBasicAuth("viewer", authTestPassword)
	if rig.do(request); len(rig.reached) != 1 {
		t.Fatal("a password user was kept from the relay")
	}
	for _, name := range []string{rig.path, rig.path + ".lock"} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			t.Fatalf("%s was created", name)
		}
	}
}

func TestDeviceTokenRefusals(t *testing.T) {
	tv, small, stranger := newTestTV(t, "P-384"), newTestTV(t, "P-256"), newTestTV(t, "P-384")
	odd := newTestTV(t, "P-521")
	rig := newDeviceRig(t, []authUser{{Username: "viewer", PasswordHash: authTestHash(t)}}, func(path string) {
		for i, device := range []testTV{tv, small, odd} {
			bindTestDevice(t, path, fmt.Sprintf("viewer%d", i), device.id)
		}
	})
	join := func(parts ...string) string { return "TVB-Device " + strings.Join(parts, ".") }
	try := func(authorization string) *httptest.ResponseRecorder { return rig.get("/device/token", authorization) }

	good := rig.nonce()
	forged, _ := deviceBase64.DecodeString(good)
	forged[0] ^= 1
	badNonce := deviceBase64.EncodeToString(forged)
	for _, malformed := range []string{"", "TVB-Device", "TVB-Device ", "Basic dTpw", "Bearer " + tv.id, tv.login(good) + ".x",
		strings.Replace(tv.login(good), "TVB-Device", "Basic", 1), join(tv.id, tv.key, good),
		join(tv.id[:42], tv.key, good, "AAAAAAAAAAA"), join(tv.id, tv.key, good, "AAAA"), join(tv.id, tv.key, good[:74], "AAAAAAAAAAA"),
		join(tv.id, "AAAA", good, "AAAAAAAAAAA"), join(tv.id, strings.Repeat("A", 5000), good, "AAAAAAAAAAA"), join(tv.id, tv.key+"=", good, "AAAAAAAAAAA")} {
		rig.expect(try(malformed), http.StatusBadRequest, "")
	}
	// The nonce comes before the device, the device before the key.
	rig.expect(try(stranger.login(badNonce)), http.StatusBadRequest, "")
	rig.expect(try(stranger.login(vectorNonce)), http.StatusBadRequest, "")
	rig.expect(try(stranger.login(good)), http.StatusUnauthorized, unknownChallenge)
	rig.expect(try(join(stranger.id, tv.key, good, tv.sign(deviceTestHost, good))), http.StatusUnauthorized, unknownChallenge)
	for range 2 * deviceChecksPerMinute {
		rig.expect(try(join(tv.id, stranger.key, good, stranger.sign(deviceTestHost, good))), http.StatusBadRequest, "")
	}
	if rig.verifications != 0 || rig.auth.guard.stats()["wrong_logins"] != 0 {
		t.Fatalf("%d signatures were verified without need", rig.verifications)
	}
	// Another curve never reaches the verification either.
	nonce := rig.nonce()
	rig.expect(try(join(odd.id, odd.key, nonce, tv.sign(deviceTestHost, nonce))), http.StatusBadRequest, "")
	if rig.verifications != 0 || rig.auth.guard.stats()["wrong_logins"] != 1 {
		t.Fatalf("verifications=%d %v", rig.verifications, rig.auth.guard.stats())
	}
	rig.token(tv)
	rig.token(small)

	// An accepted nonce, and everything issued before it, is used up.
	old := rig.nonce()
	nonce = rig.nonce()
	rig.expect(try(tv.login(nonce)), http.StatusOK, "")
	verified := rig.verifications
	rig.expect(try(tv.login(nonce)), http.StatusBadRequest, "")
	rig.expect(try(tv.login(old)), http.StatusBadRequest, "")
	if rig.verifications != verified {
		t.Fatal("a used nonce reached the verification")
	}
	rig.expect(try(small.login(old)), http.StatusOK, "") // another device may still use it

	// Sixty seconds later a nonce is too old.
	nonce = rig.nonce()
	rig.now = rig.now.Add(deviceNonceTTL)
	rig.expect(try(tv.login(nonce)), http.StatusBadRequest, "")

	// Ten verifications a minute; the eleventh is refused even if correct.
	for range deviceChecksPerMinute {
		nonce = rig.nonce()
		rig.expect(try(join(tv.id, tv.key, nonce, tv.sign("other.example.com", nonce))), http.StatusBadRequest, "")
	}
	verified = rig.verifications
	response := try(tv.login(rig.nonce()))
	rig.expect(response, http.StatusTooManyRequests, "")
	if retry := response.Header().Get("Retry-After"); retry == "" || retry == "0" || rig.verifications != verified {
		t.Fatalf("Retry-After %q", retry)
	}
	rig.token(small) // the budget is per TV
	rig.now = rig.now.Add(authRateWindow)
	rig.token(tv)

	request := httptest.NewRequest(http.MethodGet, "http://"+deviceTestHost+"/device/token", nil)
	rig.expect(rig.do(request), http.StatusForbidden, "")
	request = httptest.NewRequest(http.MethodPost, "https://"+deviceTestHost+"/device/challenge", nil)
	rig.expect(rig.do(request), http.StatusMethodNotAllowed, "")
	rig.expect(rig.get("/device/other", ""), http.StatusNotFound, "")
	if rig.reached != nil {
		t.Fatalf("reached the relay: %v", rig.reached)
	}
}

func TestDeviceNonceIgnoresClockCorrections(t *testing.T) {
	started := time.Now()
	d := newDeviceLogin(authOptions{}, newClientGuard(), started)
	raw, err := deviceBase64.DecodeString(d.newNonce(started.Add(time.Second)))
	if err != nil || len(raw) != 56 {
		t.Fatalf("%d %v", len(raw), err)
	}
	issued, ok := d.checkNonce(raw, started.Add(2*time.Second))
	if !ok || issued != started.UnixNano()+int64(time.Second) {
		t.Fatalf("%d %t", issued, ok)
	}
	if _, ok := d.checkNonce(raw, started); ok {
		t.Fatal("nonce from the future accepted")
	}
	if _, ok := newDeviceLogin(authOptions{}, newClientGuard(), started).checkNonce(raw, started.Add(2*time.Second)); ok {
		t.Fatal("another process accepted the nonce")
	}
}

func TestDeviceTokens(t *testing.T) {
	tv, other := newTestTV(t, "P-384"), newTestTV(t, "P-384")
	rig := newDeviceRig(t, []authUser{{Username: "viewer", PasswordHash: authTestHash(t)}}, func(path string) {
		bindTestDevice(t, path, "mum", tv.id)
		bindTestDevice(t, path, "viewer", other.id)
	})
	play := func(token string) *httptest.ResponseRecorder { return rig.get("/hls/live.m3u8", "Bearer "+token) }
	first, foreign := rig.token(tv), rig.token(other)
	for path, status := range map[string]int{"/hls/live.m3u8": 200, "/hls/playlist/0/1.m3u8?start=1": 200, "/hls/asset?u=x": 200, "/hls/healthz": 200,
		"/hls/stats": 404, "/hls/": 404, "/hls/hls/live.m3u8": 404, "/hls/live.m3u8/": 404, "/hls/playlist": 404, "/hls//stats": 404} {
		rig.reached = nil
		rig.expect(rig.get(path, "bearer "+first), status, "")
		if (len(rig.reached) == 1) != (status == 200) {
			t.Fatalf("%s reached the relay %d times", path, len(rig.reached))
		}
	}
	// Outside /hls/ a token means nothing.
	for _, path := range []string{"/stats", "/healthz", "/", "/live.m3u8", "/asset"} {
		rig.expect(rig.get(path, "Bearer "+first), http.StatusUnauthorized, basicChallenge)
	}
	for _, token := range []string{"", "x", first + "x", first[:42]} {
		rig.expect(play(token), http.StatusUnauthorized, invalidChallenge)
	}
	if stats := rig.auth.guard.stats(); stats["wrong_logins"] != 0 || stats["rate_limited"] != 0 || stats["missing_logins"] == 0 {
		t.Fatalf("%v", stats)
	}

	second := rig.token(tv)
	rig.now = rig.now.Add(deviceTokenOverlap - time.Second)
	third := rig.token(tv)
	rig.expect(play(first), http.StatusOK, "")
	rig.now = rig.now.Add(time.Second)
	rig.expect(play(first), http.StatusUnauthorized, invalidChallenge) // a third token does not prolong it
	rig.expect(play(second), http.StatusOK, "")
	rig.now = rig.now.Add(deviceTokenOverlap)
	rig.expect(play(second), http.StatusUnauthorized, invalidChallenge)
	rig.expect(play(third), http.StatusOK, "")
	rig.expect(play(foreign), http.StatusOK, "") // other TVs are not affected

	// Revocation, a broken file, and no file at all.
	if err := updateDeviceDatabase(rig.path, rig.now, false, func(d *deviceDatabase) error { d.remove("mum"); return nil }); err != nil {
		t.Fatal(err)
	}
	rig.now = rig.now.Add(time.Second)
	rig.expect(play(third), http.StatusUnauthorized, invalidChallenge)
	rig.expect(play(foreign), http.StatusOK, "")
	rig.expect(rig.get("/device/token", tv.login(rig.nonce())), http.StatusUnauthorized, unknownChallenge)

	good, _ := os.ReadFile(rig.path)
	if err := os.WriteFile(rig.path, good[:len(good)-3], 0o600); err != nil {
		t.Fatal(err)
	}
	rig.now = rig.now.Add(time.Second)
	for _, path := range []string{"/device/challenge", "/device/token", "/device/other", "/bind?d=" + tv.id, "/hls/live.m3u8"} {
		response := rig.get(path, "Bearer "+foreign)
		rig.expect(response, http.StatusServiceUnavailable, "")
		if response.Header().Get("Retry-After") == "" {
			t.Fatalf("%s: no Retry-After", path)
		}
	}
	rig.reached = nil
	request := httptest.NewRequest(http.MethodGet, "https://"+deviceTestHost+"/hls/live.m3u8", nil)
	request.SetBasicAuth("viewer", authTestPassword)
	if response := rig.do(request); response.Code != http.StatusOK || len(rig.reached) != 1 {
		t.Fatalf("password login with a broken devices file: %d", response.Code)
	}
	rig.expect(rig.get("/healthz", ""), http.StatusUnauthorized, basicChallenge)

	if err := os.WriteFile(rig.path, good, 0o600); err != nil {
		t.Fatal(err)
	}
	rig.now = rig.now.Add(time.Second)
	rig.expect(play(foreign), http.StatusOK, "")
	if err := os.Remove(rig.path); err != nil {
		t.Fatal(err)
	}
	rig.now = rig.now.Add(time.Second)
	rig.expect(play(foreign), http.StatusUnauthorized, basicChallenge)
	if err := os.WriteFile(rig.path, good, 0o600); err != nil {
		t.Fatal(err)
	}
	rig.now = rig.now.Add(time.Second)
	rig.expect(play(foreign), http.StatusUnauthorized, invalidChallenge)

	foreign = rig.token(other)
	rig.now = rig.now.Add(deviceTokenTTL)
	rig.expect(play(foreign), http.StatusUnauthorized, invalidChallenge)
}

func TestOnlyBoundTVs(t *testing.T) {
	tv := newTestTV(t, "P-384")
	for name, users := range map[string][]authUser{
		"no users file": nil,
		"no users":      {},
		"disabled":      {{Username: "viewer", PasswordHash: authTestHash(t), Disabled: true}},
	} {
		rig := newDeviceRig(t, users, func(path string) { bindTestDevice(t, path, "mum", tv.id) })
		rig.auth.verify = func(string, []byte) bool { t.Errorf("%s: password hashed", name); return false }
		withPassword := httptest.NewRequest(http.MethodGet, "https://"+deviceTestHost+"/hls/live.m3u8", nil)
		withPassword.SetBasicAuth("viewer", authTestPassword)
		for range 2 {
			for _, path := range []string{"/healthz", "/hls/live.m3u8", "/stats"} {
				rig.expect(rig.get(path, ""), http.StatusUnauthorized, "TVB-Device")
			}
			rig.expect(rig.do(withPassword), http.StatusUnauthorized, "TVB-Device")
			rig.expect(rig.get("/hls/live.m3u8", "Bearer "+rig.token(tv)), http.StatusOK, "")
			rig.now = rig.now.Add(2 * time.Second) // the same after a reload
		}
		// A password account added later works, a broken users file closes
		// only password logins.
		rig.auth.verify = verifyPassword
		writeAuthTestUsers(t, rig.users, authUser{Username: "viewer", PasswordHash: authTestHash(t)})
		rig.now = rig.now.Add(time.Second)
		rig.expect(rig.get("/healthz", ""), http.StatusUnauthorized, basicChallenge)
		rig.expect(rig.do(withPassword), http.StatusOK, "")
		if err := os.WriteFile(rig.users, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		rig.now = rig.now.Add(time.Second)
		rig.expect(rig.do(withPassword), http.StatusServiceUnavailable, "")
		rig.expect(rig.get("/healthz", ""), http.StatusUnauthorized, basicChallenge)
		rig.expect(rig.get("/hls/live.m3u8", "Bearer "+rig.token(tv)), http.StatusOK, "")
	}

	directory := t.TempDir()
	options := authOptions{enabled: true, usersFile: filepath.Join(directory, "users"), devicesFile: filepath.Join(directory, "devices")}
	if _, err := newAuthenticator(options); err == nil {
		t.Fatal("started without any login")
	}
	if err := os.WriteFile(options.devicesFile, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newAuthenticator(options); err == nil || !strings.Contains(err.Error(), "device database") {
		t.Fatalf("started with a broken devices file alone: %v", err)
	}
}

// A TV plays from the real server, which has no password account, and goes on
// after the server was restarted.
func TestTVPlaysThroughRestart(t *testing.T) {
	directory, port := t.TempDir(), freePort(t)
	authority := newTLSTestAuthority(t)
	certificate := tlsOptions{certFile: filepath.Join(directory, "chain.pem"), keyFile: filepath.Join(directory, "key.pem"), serverName: deviceTestHost}
	authority.writePair(t, certificate, deviceTestHost, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), 2)
	configPath := filepath.Join(directory, "config.json")
	configTestWrite(t, configPath, fmt.Sprintf(`{"listen_host":"127.0.0.1","listen_port":%d,"proxy":%q,"source":"http://upstream.example.org/live.m3u8","tls":{"server_name":%q,"cert_file":"chain.pem","key_file":"key.pem"}}`,
		port, fakeUpstream(t).URL, "TVB.Example.com"))
	check := func() error { return runCheck([]string{"-config", configPath}, io.Discard) }
	if check() == nil {
		t.Fatal("check passed without any login")
	}
	tv := newTestTV(t, "P-384")
	bindTestDevice(t, filepath.Join(directory, ".devices.json"), "mum", tv.id)
	if err := check(); err != nil {
		t.Fatal(err)
	}

	service := &inProcessService{t: t}
	defer service.end()
	options := serviceOptions{configPath: configPath}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: authority.roots},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, fmt.Sprintf("127.0.0.1:%d", port))
		}}}
	get := func(path, authorization string) (*http.Response, string) {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, "https://"+deviceTestHost+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if authorization != "" {
			request.Header.Set("Authorization", authorization)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response, string(body)
	}
	login := func() string {
		t.Helper()
		var answer struct{ Nonce, Token string }
		_, body := get("/device/challenge", "")
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatalf("%q %v", body, err)
		}
		_, body = get("/device/token", tv.login(answer.Nonce))
		if err := json.Unmarshal([]byte(body), &answer); err != nil || answer.Token == "" {
			t.Fatalf("%q %v", body, err)
		}
		return "Bearer " + answer.Token
	}
	play := func(token string) (asset string) {
		t.Helper()
		response, body := get("/hls/live.m3u8", token)
		asset = regexp.MustCompile(`(?m)^/hls/asset\S+$`).FindString(body)
		if response.StatusCode != http.StatusOK || asset == "" {
			t.Fatalf("playlist: %d %q", response.StatusCode, body)
		}
		if response, body := get(asset, token); response.StatusCode != http.StatusOK || len(body) != 188 {
			t.Fatalf("segment: %d, %d bytes", response.StatusCode, len(body))
		}
		return asset
	}

	if err := service.start(options); err != nil {
		t.Fatal(err)
	}
	if response, _ := get("/healthz", ""); response.StatusCode != http.StatusUnauthorized || response.Header.Get("WWW-Authenticate") != "TVB-Device" {
		t.Fatalf("/healthz: %d %q", response.StatusCode, response.Header)
	}
	token := login()
	asset := play(token)

	service.end()
	client.CloseIdleConnections()
	if err := service.start(options); err != nil {
		t.Fatal(err)
	}
	if response, _ := get(asset, token); response.StatusCode != http.StatusUnauthorized || response.Header.Get("WWW-Authenticate") != invalidChallenge {
		t.Fatalf("old token: %d %v", response.StatusCode, response.Header)
	}
	token = login()
	// The signature of an old segment address died with the old process.
	if response, _ := get(asset, token); response.StatusCode != http.StatusForbidden {
		t.Fatalf("old segment: %d", response.StatusCode)
	}
	play(token)
	if response, _ := get("/hls/stats", token); response.StatusCode != http.StatusNotFound {
		t.Fatalf("/hls/stats: %d", response.StatusCode)
	}
}
