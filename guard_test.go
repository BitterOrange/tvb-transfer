package main

import (
	"bytes"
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

func TestGuardConnectionLimitsKeepRoomForViewers(t *testing.T) {
	g, now := newClientGuard(), time.Now()
	g.trust("192.0.2.1", now)
	for i := 0; i < guardConnectionsPerIP; i++ {
		if !g.admit("203.0.113.1", now) {
			t.Fatal("refused below the limit")
		}
	}
	if g.admit("203.0.113.1", now) {
		t.Fatal("one address exceeded its limit")
	}
	for i := 0; g.total < guardMaxConnections; i++ {
		g.admit(fmt.Sprintf("stranger-%d", i), now)
	}
	if g.admit("198.51.100.1", now) {
		t.Fatal("total limit not enforced")
	}
	if !g.admit("192.0.2.1", now) || !g.admit("192.168.1.50", now) {
		t.Fatal("strangers occupied the room for viewers")
	}
	if g.isTrusted("192.0.2.1", now.Add(guardTrustTTL)) {
		t.Fatal("trust never expires")
	}
	g.release("203.0.113.1")
	if g.open["203.0.113.1"] != guardConnectionsPerIP-1 {
		t.Fatal("closed connection still counted")
	}
	for i := 0; i < guardMaxTrusted+5; i++ {
		g.trust(fmt.Sprintf("viewer-%d", i), now.Add(time.Duration(i)))
	}
	if len(g.trusted) != guardMaxTrusted {
		t.Fatal("trusted addresses grew without bound")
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
