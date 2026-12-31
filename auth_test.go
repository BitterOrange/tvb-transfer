package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const authTestPassword = "test-only-password-for-alice"

var authTestHashOnce sync.Once
var authTestHashValue string
var authTestHashError error

func authTestHash(t *testing.T) string {
	t.Helper()
	authTestHashOnce.Do(func() { authTestHashValue, authTestHashError = hashPassword([]byte(authTestPassword)) })
	if authTestHashError != nil {
		t.Fatal(authTestHashError)
	}
	return authTestHashValue
}

func writeAuthTestUsers(t *testing.T, path string, users ...authUser) {
	t.Helper()
	body, err := json.Marshal(struct {
		Version int        `json:"version"`
		Users   []authUser `json:"users"`
	}{1, users})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
}

func authTestAuthenticator(t *testing.T) (*authenticator, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "users.json")
	writeAuthTestUsers(t, path, authUser{Username: "alice", PasswordHash: authTestHash(t)})
	a, err := newAuthenticator(authOptions{enabled: true, usersFile: path})
	if err != nil {
		t.Fatal(err)
	}
	return a, path
}

func authTestRequest(handler http.Handler, username, password, remote string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "https://relay.example/live.m3u8", nil)
	request.RemoteAddr = remote
	if username != "" {
		request.SetBasicAuth(username, password)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func authTestNext() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) { w.WriteHeader(http.StatusNoContent) })
}

func TestAuthenticationHTTPSProtectsAllRoutesAndPreservesRangeHEAD(t *testing.T) {
	a, _ := authTestAuthenticator(t)
	var accessed atomic.Int32
	handler := a.Wrap(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		accessed.Add(1)
		http.ServeContent(w, request, "segment.ts", time.Time{}, bytes.NewReader([]byte("0123456789")))
	}))
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	client := server.Client() // Trust only this test server; verification remains on.
	for _, route := range []string{"/", "/live.m3u8", "/playlist/0.m3u8?start=1", "/asset?u=secret&sig=value", "/stats", "/healthz"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			request, _ := http.NewRequest(method, server.URL+route, nil)
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != http.StatusUnauthorized || response.Header.Get("WWW-Authenticate") != `Basic realm="TVB", charset="UTF-8"` {
				t.Fatalf("%s %s: status=%d challenge=%q", method, route, response.StatusCode, response.Header.Get("WWW-Authenticate"))
			}
			if strings.Contains(string(body), "secret") || response.Header.Get("Cache-Control") != "no-store" {
				t.Fatal("authentication error leaked data or allowed caching")
			}
		}
	}
	if accessed.Load() != 0 {
		t.Fatal("unauthenticated request reached handler")
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		request, _ := http.NewRequest(method, server.URL+"/asset", nil)
		request.SetBasicAuth("alice", authTestPassword)
		request.Header.Set("Range", "bytes=2-5")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusPartialContent || response.Header.Get("Content-Range") != "bytes 2-5/10" {
			t.Fatalf("%s range failed: %d", method, response.StatusCode)
		}
		if method == http.MethodGet && string(body) != "2345" {
			t.Fatalf("range changed: %q", body)
		}
		if method == http.MethodHead && len(body) != 0 {
			t.Fatal("HEAD produced a body")
		}
		if !strings.Contains(response.Header.Get("Vary"), "Authorization") {
			t.Fatal("response does not vary by Authorization")
		}
	}
	request, _ := http.NewRequest(http.MethodGet, server.URL+"/live.m3u8", nil)
	request.SetBasicAuth("alice", "wrong-password")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password status=%d", response.StatusCode)
	}
}

func TestAuthenticationRejectsPlaintextAndUntrustedForwardedTLS(t *testing.T) {
	a, _ := authTestAuthenticator(t)
	request := httptest.NewRequest(http.MethodGet, "http://relay.example/live.m3u8", nil)
	request.Header.Set("X-Forwarded-Proto", "https")
	request.Header.Set("Forwarded", "proto=https")
	request.SetBasicAuth("alice", authTestPassword)
	response := httptest.NewRecorder()
	a.Wrap(authTestNext()).ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || response.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("plaintext status=%d challenge=%q", response.Code, response.Header().Get("WWW-Authenticate"))
	}
}

func TestAuthenticationCachesSuccessAndExpiresWithoutCachingWrongPassword(t *testing.T) {
	a, _ := authTestAuthenticator(t)
	var checks atomic.Int32
	var instant atomic.Int64
	instant.Store(time.Now().UnixNano())
	a.now = func() time.Time { return time.Unix(0, instant.Load()) }
	a.verify = func(hash string, password []byte) bool { checks.Add(1); return string(password) == authTestPassword }
	handler := a.Wrap(authTestNext())
	for i := 0; i < 12; i++ {
		if response := authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:2000"); response.Code != http.StatusNoContent {
			t.Fatalf("success status=%d", response.Code)
		}
	}
	if checks.Load() != 1 {
		t.Fatalf("HLS requests performed %d password derivations; want one", checks.Load())
	}
	if response := authTestRequest(handler, "alice", "another-password", "192.0.2.1:2000"); response.Code != http.StatusUnauthorized {
		t.Fatal("cached success authorized another password")
	}
	instant.Add(int64(authCacheTTL + time.Second))
	if response := authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:2000"); response.Code != http.StatusNoContent {
		t.Fatal("expired success did not reauthenticate")
	}
	if checks.Load() != 3 {
		t.Fatalf("verification count=%d, want 3", checks.Load())
	}
}

func TestAuthenticationReloadRevokesCachedAccountsAndFailsClosed(t *testing.T) {
	a, file := authTestAuthenticator(t)
	var instant atomic.Int64
	instant.Store(time.Now().UnixNano())
	a.now = func() time.Time { return time.Unix(0, instant.Load()) }
	handler := a.Wrap(authTestNext())
	if response := authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:2000"); response.Code != http.StatusNoContent {
		t.Fatal("initial login failed")
	}
	oldInfo, _ := os.Stat(file)
	writeAuthTestUsers(t, file,
		authUser{Username: "alice", PasswordHash: authTestHash(t), Disabled: true},
		authUser{Username: "bob", PasswordHash: authTestHash(t)})
	if err := os.Chtimes(file, oldInfo.ModTime(), oldInfo.ModTime()); err != nil {
		t.Fatal(err)
	}
	instant.Add(int64(2 * time.Second))
	if response := authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:2000"); response.Code != http.StatusUnauthorized {
		t.Fatalf("disabled account status=%d", response.Code)
	}
	if err := os.WriteFile(file, []byte("invalid JSON"), 0600); err != nil {
		t.Fatal(err)
	}
	instant.Add(int64(2 * time.Second))
	if response := authTestRequest(handler, "bob", authTestPassword, "192.0.2.1:2000"); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("malformed replacement status=%d", response.Code)
	}
	writeAuthTestUsers(t, file, authUser{Username: "alice", PasswordHash: authTestHash(t)})
	instant.Add(int64(2 * time.Second))
	if response := authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:2000"); response.Code != http.StatusNoContent {
		t.Fatalf("repaired accounts status=%d", response.Code)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	instant.Add(int64(2 * time.Second))
	if response := authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:2000"); response.Code != http.StatusServiceUnavailable {
		t.Fatal("missing accounts file retained cached authorization")
	}
}

func TestAuthenticationPasswordChangeDuringVerificationCannotRepopulateCache(t *testing.T) {
	a, file := authTestAuthenticator(t)
	var instant atomic.Int64
	instant.Store(time.Now().UnixNano())
	a.now = func() time.Time { return time.Unix(0, instant.Load()) }
	entered, release := make(chan struct{}), make(chan struct{})
	a.verify = func(_ string, _ []byte) bool { close(entered); <-release; return true }
	handler := a.Wrap(authTestNext())
	finished := make(chan *httptest.ResponseRecorder, 1)
	go func() { finished <- authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:2000") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("verification did not start")
	}
	replacement, err := hashPassword([]byte("a-different-valid-password"))
	if err != nil {
		t.Fatal(err)
	}
	writeAuthTestUsers(t, file, authUser{Username: "alice", PasswordHash: replacement})
	instant.Add(int64(2 * time.Second))
	close(release)
	select {
	case response := <-finished:
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("revoked in-flight password status=%d", response.Code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("verification did not finish")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.cache) != 0 {
		t.Fatal("old password was cached after rotation")
	}
}

func TestAuthenticationLimitsFailuresUsingPeerIP(t *testing.T) {
	a, _ := authTestAuthenticator(t)
	a.verify = func(string, []byte) bool { return false }
	handler := a.Wrap(authTestNext())
	for i := 0; i < authMaxFailuresPerIP; i++ {
		if response := authTestRequest(handler, "not-a-user", "invalid-password", "192.0.2.9:"+strconv.Itoa(3000+i)); response.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status=%d", i, response.Code)
		}
	}
	request := httptest.NewRequest(http.MethodGet, "https://relay.example/live.m3u8", nil)
	request.RemoteAddr = "[::ffff:192.0.2.9]:4000"
	request.Header.Set("X-Forwarded-For", "198.51.100.222")
	request.Header.Set("Forwarded", "for=198.51.100.222")
	request.SetBasicAuth("alice", authTestPassword)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") == "" {
		t.Fatalf("per-IP limit status=%d", response.Code)
	}
	if response := authTestRequest(handler, "not-a-user", "invalid-password", "192.0.2.10:4000"); response.Code != http.StatusUnauthorized {
		t.Fatal("unrelated peer shared the failed peer's limit")
	}
}

func TestAuthenticationBoundsParallelPasswordChecks(t *testing.T) {
	a, _ := authTestAuthenticator(t)
	entered, release := make(chan struct{}, 2), make(chan struct{})
	a.verify = func(string, []byte) bool { entered <- struct{}{}; <-release; return false }
	handler := a.Wrap(authTestNext())
	finished := make(chan *httptest.ResponseRecorder, 2)
	for i := 0; i < 2; i++ {
		go func(i int) {
			finished <- authTestRequest(handler, "alice", "wrong-password-"+strconv.Itoa(i), "192.0.2.1:2000")
		}(i)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("parallel checks did not start")
		}
	}
	if response := authTestRequest(handler, "alice", "wrong-password", "192.0.2.2:2000"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("third parallel verification status=%d", response.Code)
	}
	close(release)
	for i := 0; i < 2; i++ {
		select {
		case response := <-finished:
			if response.Code != http.StatusUnauthorized {
				t.Fatal(response.Code)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("parallel check did not finish")
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.strangers.pending != 0 || a.clients["192.0.2.1"].pending != 0 || a.clients["192.0.2.1"].failures != 2 {
		t.Fatal("verification reservations were not released")
	}
}

func waitForAuthWaiters(t *testing.T, a *authenticator, key [32]byte, count int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		pending := a.flights[key]
		ready := pending != nil && pending.waiters == count
		a.mu.Unlock()
		if ready {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("shared authentication check did not reach %d waiters", count)
}

func TestAuthenticationSharesConcurrentHLSChecksAndRefreshesIdleExpiry(t *testing.T) {
	a, _ := authTestAuthenticator(t)
	var instant atomic.Int64
	instant.Store(time.Now().UnixNano())
	a.now = func() time.Time { return time.Unix(0, instant.Load()) }
	var checks atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	a.verify = func(_ string, password []byte) bool {
		if checks.Add(1) == 1 {
			close(entered)
			<-release
		}
		return string(password) == authTestPassword
	}
	handler := a.Wrap(authTestNext())
	finished := make(chan *httptest.ResponseRecorder, 12)
	go func() { finished <- authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:2000") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("initial check did not start")
	}
	for i := 1; i < 12; i++ {
		go func(i int) {
			// Simulate separate HLS connections and several viewers sharing an account.
			finished <- authTestRequest(handler, "alice", authTestPassword,
				"192.0.2."+strconv.Itoa(1+i%3)+":"+strconv.Itoa(2000+i))
		}(i)
	}
	waitForAuthWaiters(t, a, a.credentialKey("alice", authTestPassword), 11)
	close(release)
	for i := 0; i < 12; i++ {
		select {
		case response := <-finished:
			if response.Code != http.StatusNoContent {
				t.Fatalf("parallel HLS request status=%d", response.Code)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("parallel HLS request did not finish")
		}
	}
	// Keep playing over several one-minute boundaries while all global cold-check
	// budget is occupied. An active stream must continue through the cached path.
	for i := 0; i < 8; i++ {
		instant.Add(int64(30 * time.Second))
		a.mu.Lock()
		a.strangers = authPool{started: a.now(), checks: authMaxChecksPerMinute}
		a.known = a.strangers
		a.mu.Unlock()
		if response := authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:"+strconv.Itoa(3000+i)); response.Code != http.StatusNoContent {
			t.Fatalf("active HLS stream was interrupted at %ds: %d", (i+1)*30, response.Code)
		}
	}
	if checks.Load() != 1 {
		t.Fatalf("shared/active HLS requests performed %d derivations, want one", checks.Load())
	}
	instant.Add(int64(authCacheTTL + time.Second))
	if response := authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:4000"); response.Code != http.StatusNoContent || checks.Load() != 2 {
		t.Fatalf("idle credential did not reauthenticate: status=%d checks=%d", response.Code, checks.Load())
	}
}

func TestAuthenticationSharedWaitersBoundedCancelableAndRevocable(t *testing.T) {
	a, file := authTestAuthenticator(t)
	var instant atomic.Int64
	instant.Store(time.Now().UnixNano())
	a.now = func() time.Time { return time.Unix(0, instant.Load()) }
	entered, release := make(chan struct{}), make(chan struct{})
	a.verify = func(string, []byte) bool { close(entered); <-release; return true }
	handler := a.Wrap(authTestNext())
	finished := make(chan *httptest.ResponseRecorder, authMaxFlightWaiters+1)
	go func() { finished <- authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:2000") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("initial check did not start")
	}
	ctx, cancel := context.WithCancel(context.Background())
	canceled := make(chan struct{})
	go func() {
		request := httptest.NewRequest(http.MethodGet, "https://relay.example/hls/asset", nil).WithContext(ctx)
		request.RemoteAddr = "192.0.2.2:2001"
		request.SetBasicAuth("alice", authTestPassword)
		handler.ServeHTTP(httptest.NewRecorder(), request)
		close(canceled)
	}()
	key := a.credentialKey("alice", authTestPassword)
	waitForAuthWaiters(t, a, key, 1)
	cancel()
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("canceled waiter remained blocked")
	}
	waitForAuthWaiters(t, a, key, 0)
	for i := 0; i < authMaxFlightWaiters; i++ {
		go func(i int) {
			finished <- authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:"+strconv.Itoa(3000+i))
		}(i)
	}
	waitForAuthWaiters(t, a, key, authMaxFlightWaiters)
	if response := authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:4000"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("shared waiter capacity not enforced: %d", response.Code)
	}
	writeAuthTestUsers(t, file,
		authUser{Username: "alice", PasswordHash: authTestHash(t), Disabled: true},
		authUser{Username: "bob", PasswordHash: authTestHash(t)})
	instant.Add(int64(2 * time.Second))
	close(release)
	for i := 0; i <= authMaxFlightWaiters; i++ {
		select {
		case response := <-finished:
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("shared check authorized a revoked user: %d", response.Code)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("shared check did not finish")
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.flights) != 0 || len(a.cache) != 0 || a.strangers.pending != 0 {
		t.Fatal("shared check leaked state or cached revoked credentials")
	}
	for _, client := range a.clients {
		if client.pending != 0 {
			t.Fatal("shared peer reservation not released")
		}
	}
}

func TestAuthenticationSharedFailureCountsOncePerPeer(t *testing.T) {
	a, _ := authTestAuthenticator(t)
	entered, release := make(chan struct{}), make(chan struct{})
	a.verify = func(string, []byte) bool { close(entered); <-release; return false }
	handler := a.Wrap(authTestNext())
	finished := make(chan *httptest.ResponseRecorder, 3)
	go func() { finished <- authTestRequest(handler, "alice", "wrong-password", "192.0.2.1:2000") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("initial check did not start")
	}
	for i := 1; i <= 2; i++ {
		go func(i int) {
			finished <- authTestRequest(handler, "alice", "wrong-password", "192.0.2."+strconv.Itoa(i)+":3000")
		}(i)
	}
	waitForAuthWaiters(t, a, a.credentialKey("alice", "wrong-password"), 2)
	close(release)
	for i := 0; i < 3; i++ {
		if response := <-finished; response.Code != http.StatusUnauthorized {
			t.Fatalf("shared wrong password status=%d", response.Code)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.strangers.checks != 1 || len(a.flights) != 0 {
		t.Fatal("identical credentials did not share one expensive check")
	}
	for _, peer := range []string{"192.0.2.1", "192.0.2.2"} {
		if client := a.clients[peer]; client == nil || client.failures != 1 || client.pending != 0 {
			t.Fatalf("shared failed attempt not charged exactly once to peer %s", peer)
		}
	}
}

func TestAuthenticationBoundsGlobalChecksAndStateMaps(t *testing.T) {
	a, _ := authTestAuthenticator(t)
	a.verify = func(_ string, password []byte) bool { return string(password) == authTestPassword }
	handler := a.Wrap(authTestNext())
	if response := authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:2000"); response.Code != http.StatusNoContent {
		t.Fatal(response.Code)
	}
	for i := 1; i < authMaxChecksPerMinute; i++ {
		if response := authTestRequest(handler, "alice", "wrong-password", "198.51.100."+strconv.Itoa(i)+":2000"); response.Code != http.StatusUnauthorized {
			t.Fatalf("cold check %d status=%d", i, response.Code)
		}
	}
	if response := authTestRequest(handler, "alice", "wrong-password", "203.0.113.1:2000"); response.Code != http.StatusTooManyRequests {
		t.Fatal("global verification limit not enforced")
	}
	if response := authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:2000"); response.Code != http.StatusNoContent {
		t.Fatal("global cold-check limit interrupted verified HLS traffic")
	}
	a.mu.Lock()
	a.strangers.checks = 0
	clear(a.clients)
	for i := 0; i < authMaxIPEntries; i++ {
		a.clients[strconv.Itoa(i)] = &authIPBudget{started: a.now()}
	}
	a.mu.Unlock()
	if response := authTestRequest(handler, "alice", "wrong-password", "203.0.113.2:2000"); response.Code != http.StatusTooManyRequests {
		t.Fatal("IP state exceeded bounded capacity")
	}
	a.mu.Lock()
	if len(a.clients) != authMaxIPEntries {
		t.Fatal("IP state map grew without bound")
	}
	clear(a.cache)
	for i := 0; i < authMaxCacheEntries; i++ {
		key := a.credentialKey("fake", strconv.Itoa(i))
		a.cache[key] = authCacheEntry{username: "fake", expires: a.now().Add(time.Hour)}
	}
	a.cacheLocked(a.credentialKey("alice", authTestPassword), a.users["alice"], a.now())
	if len(a.cache) != authMaxCacheEntries {
		t.Fatal("credential cache grew without bound")
	}
	a.mu.Unlock()
}

func TestAuthenticationRejectsMalformedHeadersAndInvalidStartup(t *testing.T) {
	a, file := authTestAuthenticator(t)
	a.verify = func(string, []byte) bool { t.Error("malformed header triggered password derivation"); return false }
	for _, headers := range [][]string{{"Bearer credential"}, {"Basic !!!"}, {strings.Repeat("x", 4097)}, {"Basic YTpi", "Basic Yzpk"}} {
		request := httptest.NewRequest(http.MethodGet, "https://relay.example/live.m3u8", nil)
		request.Header["Authorization"] = headers
		response := httptest.NewRecorder()
		a.Wrap(authTestNext()).ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("malformed header status=%d", response.Code)
		}
	}
	for _, users := range [][]authUser{{}, {{Username: "alice", PasswordHash: authTestHash(t), Disabled: true}}} {
		writeAuthTestUsers(t, file, users...)
		if _, err := newAuthenticator(authOptions{enabled: true, usersFile: file}); err == nil {
			t.Fatal("empty/disabled user database accepted")
		}
	}
	if _, err := newAuthenticator(authOptions{enabled: true, usersFile: file + ".missing"}); err == nil {
		t.Fatal("missing account database accepted")
	}
	if _, err := newAuthenticator(authOptions{enabled: true}); err == nil {
		t.Fatal("empty account path accepted")
	}
	disabled, err := newAuthenticator(authOptions{})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "http://localhost/healthz", nil)
	request.TLS = (*tls.ConnectionState)(nil)
	response := httptest.NewRecorder()
	disabled.Wrap(authTestNext()).ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatal("explicitly disabled middleware was not passthrough")
	}
}
