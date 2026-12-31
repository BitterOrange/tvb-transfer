package main

import (
	"container/list"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
	pending *list.List // connections without a login, oldest first
	// Without authentication nothing tells viewers from idle connections, so
	// none are given up.
	expectLogins bool
	counts       [guardEvents]uint64
	// Since the last report.
	reported [guardEvents]uint64
	sources  map[string]int
}

func newClientGuard() *clientGuard {
	return &clientGuard{trusted: make(map[string]time.Time), open: make(map[string]int), pending: list.New(), expectLogins: true, sources: make(map[string]int)}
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

// admit counts a new connection. At a limit it makes room by giving up the
// oldest connection without a login, which the caller must close: refusing the
// newcomer instead would let idle connections keep new viewers out.
func (g *clientGuard) admit(c *guardConn, now time.Time) (evicted *guardConn, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	perIP, total := guardConnectionsPerIP, guardMaxConnections
	local := localClient(c.key)
	c.trusted = local || g.trustedLocked(c.key, now)
	if local {
		// A router may present every internet client as its own address.
		perIP = guardConnectionsLocal
	}
	if c.trusted {
		total += guardTrustedHeadroom
	}
	crowded := g.open[c.key] >= perIP
	if crowded || g.total >= total {
		for item := g.pending.Front(); item != nil; item = item.Next() {
			candidate := item.Value.(*guardConn)
			if crowded && candidate.key != c.key {
				continue
			}
			// Strangers never displace a trusted viewer who is logging in.
			if crowded || !candidate.trusted {
				evicted = candidate
				break
			}
			if c.trusted && evicted == nil {
				evicted = candidate
			}
		}
		if evicted == nil {
			return nil, false
		}
		evicted.evicted.Store(true)
		g.releaseLocked(evicted)
	}
	g.open[c.key]++
	g.total++
	c.counted = true
	if g.expectLogins {
		c.pending = g.pending.PushBack(c)
	}
	return evicted, true
}

func (g *clientGuard) releaseLocked(c *guardConn) {
	if !c.counted {
		return
	}
	c.counted = false
	g.settleLocked(c)
	g.total--
	if g.open[c.key]--; g.open[c.key] <= 0 {
		delete(g.open, c.key)
	}
}

func (g *clientGuard) settleLocked(c *guardConn) {
	if c.pending != nil {
		g.pending.Remove(c.pending)
		c.pending = nil
	}
}

type guardConnKey struct{}

// connContext is an http.Server.ConnContext that lets loggedIn find the
// connection of a request.
func (g *clientGuard) connContext(ctx context.Context, connection net.Conn) context.Context {
	if secure, ok := connection.(*tls.Conn); ok {
		connection = secure.NetConn()
	}
	if c, ok := connection.(*guardConn); ok {
		return context.WithValue(ctx, guardConnKey{}, c)
	}
	return ctx
}

// loggedIn trusts the address and protects the connection from eviction.
func (g *clientGuard) loggedIn(ctx context.Context, key string, now time.Time) {
	g.trust(key, now)
	if c, ok := ctx.Value(guardConnKey{}).(*guardConn); ok {
		g.mu.Lock()
		g.settleLocked(c)
		g.mu.Unlock()
	}
}

// guardListener applies the connection limits before any TLS work.
type guardListener struct {
	net.Listener
	guard *clientGuard
}

type guardConn struct {
	net.Conn
	guard *clientGuard
	key   string
	// Set when given up to make room.
	evicted atomic.Bool
	// Guarded by guard.mu.
	counted bool
	trusted bool
	pending *list.Element // nil once logged in
}

func (l *guardListener) Accept() (net.Conn, error) {
	for {
		connection, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		c := &guardConn{Conn: connection, guard: l.guard, key: clientKey(connection.RemoteAddr().String())}
		evicted, ok := l.guard.admit(c, time.Now())
		if evicted != nil {
			l.guard.note(guardRefusedConnection, evicted.key)
			evicted.Conn.Close()
		}
		if ok {
			return c, nil
		}
		l.guard.note(guardRefusedConnection, c.key)
		connection.Close()
	}
}

var errEvicted = errors.New("connection given up to make room")

func (c *guardConn) Read(buffer []byte) (int, error) {
	n, err := c.Conn.Read(buffer)
	if err != nil && c.evicted.Load() {
		err = errEvicted
	}
	return n, err
}

func (c *guardConn) Close() error {
	err := c.Conn.Close()
	c.guard.mu.Lock()
	defer c.guard.mu.Unlock()
	c.guard.releaseLocked(c)
	return err
}

// guardErrorWriter receives http.Server's error log. Scanners cause one TLS
// handshake error per connection; those are counted instead of written out.
type guardErrorWriter struct{ guard *clientGuard }

func (w guardErrorWriter) Write(line []byte) (int, error) {
	const prefix = "http: TLS handshake error from "
	text := strings.TrimSpace(string(line))
	if rest, found := strings.CutPrefix(text, prefix); found {
		// Evicted connections are already counted as refused.
		if remote, _, _ := strings.Cut(rest, ": "); !strings.HasSuffix(rest, errEvicted.Error()) {
			w.guard.note(guardTLSFailure, clientKey(remote))
		}
	} else {
		log.Print(text)
	}
	return len(line), nil
}

func (g *clientGuard) errorLog() *log.Logger { return log.New(guardErrorWriter{g}, "", 0) }
