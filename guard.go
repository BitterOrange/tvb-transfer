package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	guardTrustTTL         = 30 * 24 * time.Hour
	guardMaxTrusted       = 256
	guardMaxSources       = 1024
	guardReportInterval   = 5 * time.Minute
	guardMaxConnections   = 512
	guardTrustedHeadroom  = 128
	guardConnectionsPerIP = 32
	guardConnectionsLocal = 128
)

type guardEvent int

const (
	guardMissingLogin guardEvent = iota
	guardWrongLogin
	guardRateLimited
	guardTLSFailure
	guardRefusedConnection
	guardEvents
)

var guardEventNames = [guardEvents]string{"missing_logins", "wrong_logins", "rate_limited", "tls_failures", "refused_connections"}

// clientGuard keeps internet scanners from using up what real viewers need.
// Addresses that logged in before, and the local network, are "trusted": this
// never replaces the password, it only selects separate limits.
type clientGuard struct {
	mu      sync.Mutex
	trusted map[string]time.Time
	open    map[string]int
	total   int
	counts  [guardEvents]uint64
	// Since the last report.
	reported [guardEvents]uint64
	sources  map[string]int
}

func newClientGuard() *clientGuard {
	return &clientGuard{trusted: make(map[string]time.Time), open: make(map[string]int), sources: make(map[string]int)}
}

// clientKey groups an IPv6 /64, which is a single subscriber: otherwise one
// attacker has an endless supply of addresses, and a TV using IPv6 privacy
// addresses would look new every day.
func clientKey(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	address, err := netip.ParseAddr(host)
	if err != nil {
		return "invalid-remote-address"
	}
	address = address.Unmap().WithZone("")
	if address.Is6() && !address.IsLoopback() {
		if prefix, err := address.Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return address.String()
}

func localClient(key string) bool {
	host, _, _ := strings.Cut(key, "/")
	address, err := netip.ParseAddr(host)
	return err == nil && (address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast())
}

func (g *clientGuard) isTrusted(key string, now time.Time) bool {
	if localClient(key) {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.trustedLocked(key, now)
}

func (g *clientGuard) trustedLocked(key string, now time.Time) bool {
	seen, ok := g.trusted[key]
	return ok && now.Sub(seen) < guardTrustTTL
}

func (g *clientGuard) trust(key string, now time.Time) {
	if localClient(key) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, known := g.trusted[key]; !known && len(g.trusted) >= guardMaxTrusted {
		var oldest string
		for candidate, seen := range g.trusted {
			if oldest == "" || seen.Before(g.trusted[oldest]) {
				oldest = candidate
			}
		}
		delete(g.trusted, oldest)
	}
	g.trusted[key] = now
}

func (g *clientGuard) note(event guardEvent, key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.counts[event]++
	// Players normally send their first request without a login.
	if event == guardMissingLogin {
		return
	}
	if _, known := g.sources[key]; known || len(g.sources) < guardMaxSources {
		g.sources[key]++
	}
}

func (g *clientGuard) stats() map[string]uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	result := make(map[string]uint64, guardEvents)
	for event, name := range guardEventNames {
		result[name] = g.counts[event]
	}
	return result
}

// report returns one line about the events since the previous call, or "" if
// nothing suspicious happened. It names addresses but never user names.
func (g *clientGuard) report() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var parts []string
	suspicious := false
	for event, name := range guardEventNames {
		count := g.counts[event] - g.reported[event]
		parts = append(parts, fmt.Sprintf("%s=%d", name, count))
		suspicious = suspicious || (count > 0 && guardEvent(event) != guardMissingLogin)
	}
	g.reported = g.counts
	keys := make([]string, 0, len(g.sources))
	for key := range g.sources {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if g.sources[keys[i]] != g.sources[keys[j]] {
			return g.sources[keys[i]] > g.sources[keys[j]]
		}
		return keys[i] < keys[j]
	})
	top := make([]string, 0, 3)
	for _, key := range keys[:min(3, len(keys))] {
		top = append(top, fmt.Sprintf("%s(%d)", key, g.sources[key]))
	}
	clear(g.sources)
	if !suspicious {
		return ""
	}
	return fmt.Sprintf("rejected clients: %s sources=%d top=%s", strings.Join(parts, " "), len(keys), strings.Join(top, ","))
}

func (g *clientGuard) reportLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if line := g.report(); line != "" {
				log.Print(line)
			}
		}
	}
}

func (g *clientGuard) admit(key string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	perIP, total := guardConnectionsPerIP, guardMaxConnections
	if localClient(key) {
		// A router may present every internet client as its own address.
		perIP, total = guardConnectionsLocal, total+guardTrustedHeadroom
	} else if g.trustedLocked(key, now) {
		total += guardTrustedHeadroom
	}
	if g.open[key] >= perIP || g.total >= total {
		return false
	}
	g.open[key]++
	g.total++
	return true
}

func (g *clientGuard) release(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.total--
	if g.open[key]--; g.open[key] <= 0 {
		delete(g.open, key)
	}
}

// guardListener closes connections over the limits before any TLS work.
type guardListener struct {
	net.Listener
	guard *clientGuard
}

type guardConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (l *guardListener) Accept() (net.Conn, error) {
	for {
		connection, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		key := clientKey(connection.RemoteAddr().String())
		if l.guard.admit(key, time.Now()) {
			return &guardConn{Conn: connection, release: func() { l.guard.release(key) }}, nil
		}
		l.guard.note(guardRefusedConnection, key)
		connection.Close()
	}
}

func (c *guardConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

// guardErrorWriter receives http.Server's error log. Scanners cause one TLS
// handshake error per connection; those are counted instead of written out.
type guardErrorWriter struct{ guard *clientGuard }

func (w guardErrorWriter) Write(line []byte) (int, error) {
	const prefix = "http: TLS handshake error from "
	text := strings.TrimSpace(string(line))
	if rest, found := strings.CutPrefix(text, prefix); found {
		remote, _, _ := strings.Cut(rest, ": ")
		w.guard.note(guardTLSFailure, clientKey(remote))
	} else {
		log.Print(text)
	}
	return len(line), nil
}

func (g *clientGuard) errorLog() *log.Logger { return log.New(guardErrorWriter{g}, "", 0) }
