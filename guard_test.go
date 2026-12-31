package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestStrangersCannotUseUpLoginChecksOfViewers(t *testing.T) {
	a, _ := authTestAuthenticator(t)
	a.verify = func(_ string, password []byte) bool { return string(password) == authTestPassword }
	handler := a.Wrap(authTestNext())
	if response := authTestRequest(handler, "alice", authTestPassword, "192.0.2.1:2000"); response.Code != http.StatusNoContent {
		t.Fatal(response.Code)
	}
	for i := 0; i < authMaxChecksPerMinute; i++ {
		authTestRequest(handler, "admin", fmt.Sprint(i), fmt.Sprintf("203.0.113.%d:2000", i/authMaxFailuresPerIP))
	}
	if response := authTestRequest(handler, "admin", "x", "203.0.113.99:2000"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("strangers are not limited: %d", response.Code)
	}
	a.mu.Lock()
	clear(a.cache)
	a.mu.Unlock()
	for _, viewer := range []string{"192.0.2.1:2001", "192.168.1.50:2000"} {
		if response := authTestRequest(handler, "alice", authTestPassword, viewer); response.Code != http.StatusNoContent {
			t.Errorf("viewer %s was locked out: %d", viewer, response.Code)
		}
	}
	// Being trusted must not weaken the password or the per-address limit.
	for i := 0; i <= authMaxFailuresPerIP; i++ {
		want := http.StatusUnauthorized
		if i == authMaxFailuresPerIP {
			want = http.StatusTooManyRequests
		}
		if response := authTestRequest(handler, "alice", "wrong-password"+fmt.Sprint(i), "192.168.1.60:2000"); response.Code != want {
			t.Errorf("local guess %d: %d, want %d", i, response.Code, want)
		}
	}
}

func TestClientKeyGroupsOneSubscriber(t *testing.T) {
	for remote, want := range map[string]string{
		"192.0.2.1:80": "192.0.2.1", "[::ffff:192.0.2.1]:80": "192.0.2.1", "[::1]:80": "::1",
		"[2001:db8:1:2:aaaa::1]:80": "2001:db8:1:2::/64", "[2001:db8:1:2:bbbb::2]:80": "2001:db8:1:2::/64",
		"[fe80::1%eth0]:80": "fe80::/64", "nonsense": "invalid-remote-address",
	} {
		if got := clientKey(remote); got != want {
			t.Errorf("clientKey(%s) = %s, want %s", remote, got, want)
		}
	}
	if localClient("invalid-remote-address") || localClient("2001:db8:1:2::/64") || !localClient("fe80::/64") || !localClient("10.0.0.1") {
		t.Error("wrong local network detection")
	}
}

func guardTestConnect(g *clientGuard, key string, now time.Time) (*guardConn, *guardConn, bool) {
	c := &guardConn{guard: g, key: key}
	evicted, ok := g.admit(c, now)
	return c, evicted, ok
}

func TestGuardConnectionLimitsEvictOldestWithoutLogin(t *testing.T) {
	g, now := newClientGuard(), time.Now()
	var crowd []*guardConn
	for i := 0; i < guardConnectionsPerIP; i++ {
		c, evicted, ok := guardTestConnect(g, "203.0.113.1", now)
		if evicted != nil || !ok {
			t.Fatal("limited too early")
		}
		crowd = append(crowd, c)
	}
	other, _, _ := guardTestConnect(g, "203.0.113.2", now)
	if _, evicted, ok := guardTestConnect(g, "203.0.113.1", now); !ok || evicted != crowd[0] || g.open["203.0.113.1"] != guardConnectionsPerIP {
		t.Fatal("a crowded address must give up its own oldest connection")
	}
	ctx := context.WithValue(context.Background(), guardConnKey{}, crowd[1])
	g.loggedIn(ctx, "203.0.113.1", now)
	for i := 0; g.total < guardMaxConnections; i++ {
		guardTestConnect(g, fmt.Sprintf("stranger-%d", i), now)
	}
	// Strangers filling the table must not keep a new viewer out, and must
	// never displace one who is watching.
	if _, evicted, ok := guardTestConnect(g, "198.51.100.1", now); !ok || evicted != crowd[2] {
		t.Fatal("a new viewer was refused")
	}
	for i := 0; i < 2*guardMaxConnections; i++ {
		if _, evicted, _ := guardTestConnect(g, fmt.Sprintf("flood-%d", i), now); evicted == crowd[1] {
			t.Fatal("a logged-in connection was evicted")
		}
	}
	if g.total != guardMaxConnections || g.pending.Len() != guardMaxConnections-1 || other.counted {
		t.Fatalf("total=%d pending=%d", g.total, g.pending.Len())
	}
	if _, evicted, ok := guardTestConnect(g, "192.168.1.50", now); !ok || evicted != nil {
		t.Fatal("no room reserved for the local network")
	}
	viewer, _, _ := guardTestConnect(g, "192.168.1.51", now)
	for i := 0; i < 2*guardMaxConnections; i++ {
		guardTestConnect(g, fmt.Sprintf("flood-again-%d", i), now)
	}
	if !viewer.counted || viewer.evicted.Load() {
		t.Fatal("strangers displaced a trusted viewer during login")
	}
	if g.isTrusted("203.0.113.1", now.Add(guardTrustTTL)) {
		t.Fatal("trust never expires")
	}
	for i := 0; i < guardMaxTrusted+5; i++ {
		g.trust(fmt.Sprintf("viewer-%d", i), now.Add(time.Duration(i)))
	}
	if len(g.trusted) != guardMaxTrusted {
		t.Fatal("trusted addresses grew without bound")
	}
}

func TestGuardRefusesNewcomersWhenNobodyLogsIn(t *testing.T) {
	a, err := newAuthenticator(authOptions{})
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := guardTestConnect(a.guard, "203.0.113.1", time.Now())
	for i := 1; i < guardConnectionsPerIP; i++ {
		guardTestConnect(a.guard, "203.0.113.1", time.Now())
	}
	if _, evicted, ok := guardTestConnect(a.guard, "203.0.113.1", time.Now()); ok || evicted != nil || !first.counted {
		t.Fatal("a connection that may be playing was given up")
	}
}

// A router that hides client addresses makes attackers and viewers share one.
func TestIdleConnectionsCannotKeepViewersOut(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("http2=%t", http2), func(t *testing.T) {
			authority, options := newTLSTestAuthority(t), tlsTestPaths(t)
			now := time.Now()
			authority.writePair(t, options, options.serverName, now.Add(-time.Hour), now.Add(time.Hour), 31)
			configuration, err := newServerTLS(options)
			if err != nil {
				t.Fatal(err)
			}
			a, _ := authTestAuthenticator(t)
			inner, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			server := &http.Server{Handler: a.Wrap(authTestNext()), TLSConfig: configuration,
				ErrorLog: a.guard.errorLog(), ConnContext: a.guard.connContext}
			go server.ServeTLS(&guardListener{Listener: inner, guard: a.guard}, "", "")
			defer server.Close()
			address := inner.Addr().String()
			dials := 0
			viewer := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{ForceAttemptHTTP2: http2,
				DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
					dials++
					return (&net.Dialer{}).DialContext(ctx, network, address)
				},
				TLSClientConfig: &tls.Config{RootCAs: authority.roots, ServerName: options.serverName}}}
			defer viewer.CloseIdleConnections()
			watch := func() {
				t.Helper()
				request, _ := http.NewRequest(http.MethodGet, "https://"+address+"/", nil)
				request.SetBasicAuth("alice", authTestPassword)
				response, err := viewer.Do(request)
				if err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
				if response.StatusCode != http.StatusNoContent || (response.ProtoMajor == 2) != http2 {
					t.Fatalf("%s %d", response.Proto, response.StatusCode)
				}
			}
			flood := func() {
				for i := 0; i < guardConnectionsLocal+20; i++ {
					c, err := net.Dial("tcp", address)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { c.Close() })
				}
			}
			flood()
			watch()
			flood()
			watch()
			if dials != 1 {
				t.Fatalf("the watching connection was replaced: %d dials", dials)
			}
			time.Sleep(100 * time.Millisecond) // Let the server log the evictions.
			if stats := a.guard.stats(); stats["refused_connections"] == 0 || stats["tls_failures"] != 0 {
				t.Fatalf("evictions counted wrongly: %v", stats)
			}
		})
	}
}

func TestScannersSeeNoCertificateAndAreSummarized(t *testing.T) {
	authority, options := newTLSTestAuthority(t), tlsTestPaths(t)
	now := time.Now()
	authority.writePair(t, options, options.serverName, now.Add(-time.Hour), now.Add(time.Hour), 30)
	configuration, err := newServerTLS(options)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := newClientGuard()
	server := &http.Server{Handler: http.NotFoundHandler(), TLSConfig: configuration, ErrorLog: g.errorLog()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.ServeTLS(&guardListener{Listener: inner, guard: g}, "", "")
	}()
	address := inner.Addr().String()
	if c, err := tls.Dial("tcp", address, &tls.Config{InsecureSkipVerify: true}); err == nil {
		c.Close()
		t.Fatal("handshake without a host name revealed the certificate")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: authority.roots, ServerName: options.serverName}}}
	response, err := client.Get("https://" + address)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	client.CloseIdleConnections()
	server.Close()
	<-done
	deadline := time.Now().Add(3 * time.Second)
	for {
		g.mu.Lock()
		open, failures := g.total, g.counts[guardTLSFailure]
		g.mu.Unlock()
		if open == 0 && failures == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("open=%d TLS failures=%d", open, failures)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if output.Len() != 0 {
		t.Errorf("scanner filled the log: %s", output.String())
	}
	if line := g.report(); !strings.Contains(line, "tls_failures=1") || !strings.Contains(line, "127.0.0.1(1)") {
		t.Errorf("report = %q", line)
	}
	g.note(guardMissingLogin, "192.0.2.1")
	if line := g.report(); line != "" {
		t.Errorf("a normal first request was reported: %q", line)
	}
}
