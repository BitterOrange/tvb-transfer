package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

const (
	// Long enough for a TV that sleeps overnight. Changed or disabled accounts
	// are still revoked within a second by the reload.
	authCacheTTL            = 24 * time.Hour
	authReloadInterval      = time.Second
	authRateWindow          = time.Minute
	authMaxCacheEntries     = 1024
	authMaxIPEntries        = 4096
	authMaxFailuresPerIP    = 5
	authMaxChecksPerMinute  = 30
	authMaxConcurrentChecks = 2
	authMaxFlightWaiters    = 64
)

type authOptions struct {
	enabled     bool
	usersFile   string
	devicesFile string // "" or missing: no TV logins
	serverName  string // part of what a TV signs
}

type authCacheEntry struct {
	username     string
	passwordHash string
	expires      time.Time
}

type authIPBudget struct {
	started           time.Time
	failures, pending int
}

// authBudgets holds the failures of each address.
type authBudgets map[string]*authIPBudget

// authPool limits password derivations. Trusted clients have a pool of their
// own, so strangers guessing passwords cannot keep a real viewer out.
type authPool struct {
	started         time.Time
	checks, pending int
}

type authFlight struct {
	done     chan struct{}
	waiters  int
	revision uint64
	user     authUser
	valid    bool
	clients  map[string]*authIPBudget
}

type authenticator struct {
	options   authOptions
	guard     *clientGuard
	devices   *deviceLogin
	secret    [32]byte
	dummyHash string
	verify    func(string, []byte) bool
	now       func() time.Time
	mu        sync.Mutex
	users     map[string]authUser
	loadErr   error
	lastLoad  time.Time
	revision  uint64
	cache     map[[32]byte]authCacheEntry
	clients   authBudgets
	flights   map[[32]byte]*authFlight
	strangers authPool
	known     authPool
}

func newAuthenticator(options authOptions) (*authenticator, error) {
	a := &authenticator{options: options, guard: newClientGuard(), verify: verifyPassword, now: time.Now,
		cache: make(map[[32]byte]authCacheEntry), clients: make(authBudgets),
		flights: make(map[[32]byte]*authFlight)}
	if !options.enabled {
		a.guard.expectLogins = false
		return a, nil
	}
	if options.usersFile == "" {
		return nil, errors.New("authentication requires a users file")
	}
	if _, err := rand.Read(a.secret[:]); err != nil {
		return nil, errors.New("could not initialize authentication")
	}
	a.lastLoad, a.revision = a.now(), 1
	a.devices = newDeviceLogin(options, a.guard, a.lastLoad)
	users, err := loadUserDatabase(options.usersFile)
	if err != nil {
		err = fmt.Errorf("load authentication users: %w", err)
	} else if !hasEnabledUser(users) {
		err = errNoEnabledUser
	}
	if err != nil {
		if a.devices.state != devicesOn {
			return nil, errors.Join(err, a.devices.loadErr)
		}
		if !noPasswordAccounts(err) {
			log.Printf("authentication: only bound TVs can log in: %v", err)
		}
		users = nil
	}
	a.users, a.loadErr = users, err
	// Unknown usernames perform the same password derivation as known users.
	// This value can never authorize a request because user existence is also checked.
	a.dummyHash = encodePasswordHash(make([]byte, passwordSaltBytes), make([]byte, passwordHashBytes))
	return a, nil
}

var errNoEnabledUser = errors.New("authentication requires at least one enabled user; create one with the users command")

// noPasswordAccounts tells the deliberate absence of password accounts from a
// users file that is broken.
func noPasswordAccounts(err error) bool {
	return errors.Is(err, errNoEnabledUser) || errors.Is(err, os.ErrNotExist)
}

func hasEnabledUser(users map[string]authUser) bool {
	for _, user := range users {
		if !user.Disabled {
			return true
		}
	}
	return false
}

func sameAuthUsers(left, right map[string]authUser) bool {
	if len(left) != len(right) {
		return false
	}
	for name, user := range left {
		other, ok := right[name]
		if !ok || user.Username != other.Username || user.PasswordHash != other.PasswordHash || user.Disabled != other.Disabled {
			return false
		}
	}
	return true
}

// Called under mu. Read at most once per second, independent of modification
// timestamps, so atomic file replacement and preserved mtimes are detected.
// A missing/malformed replacement invalidates cached credentials immediately
// on the next reload; stale accounts are never retained after a read failure.
func (a *authenticator) reloadLocked(now time.Time) {
	if now.Sub(a.lastLoad) < authReloadInterval {
		return
	}
	a.lastLoad = now
	users, err := loadUserDatabase(a.options.usersFile)
	if err == nil && !hasEnabledUser(users) {
		err = errNoEnabledUser
	}
	changed := err != nil || a.loadErr != nil || !sameAuthUsers(a.users, users)
	if changed {
		a.revision++
		clear(a.cache)
	}
	a.loadErr = err
	if err != nil {
		a.users = nil
	} else {
		a.users = users
	}
}

func (a *authenticator) credentialKey(username, password string) [32]byte {
	mac := hmac.New(sha256.New, a.secret[:])
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(username)))
	mac.Write(length[:])
	mac.Write([]byte(username))
	mac.Write([]byte(password))
	var result [32]byte
	copy(result[:], mac.Sum(nil))
	return result
}

func authRetrySeconds(remaining time.Duration) int {
	if remaining <= 0 {
		return 1
	}
	return max(1, int((remaining+time.Second-1)/time.Second))
}

// Reserve failure-budget space before starting a derivation, so simultaneous
// failed requests cannot race past the per-IP bound. Verified cache hits bypass
// these gates, allowing an active HLS player to continue during bad attempts.
func (b authBudgets) reserve(ip string, trusted bool, now time.Time) (*authIPBudget, int) {
	client := b[ip]
	if client != nil && now.Sub(client.started) >= authRateWindow && client.pending == 0 {
		delete(b, ip)
		client = nil
	}
	if client != nil && client.failures+client.pending >= authMaxFailuresPerIP {
		return nil, authRetrySeconds(authRateWindow - now.Sub(client.started))
	}
	if client == nil {
		if len(b) >= authMaxIPEntries {
			for key, item := range b {
				if item.pending == 0 && now.Sub(item.started) >= authRateWindow {
					delete(b, key)
				}
			}
			// The number of trusted addresses is bounded by the guard and the
			// local network, so they may exceed a table filled by strangers.
			if len(b) >= authMaxIPEntries && !trusted {
				return nil, 60
			}
		}
		client = &authIPBudget{started: now}
		b[ip] = client
	}
	client.pending++
	return client, 0
}

func (a *authenticator) reserveLocked(ip string, now time.Time) (*authIPBudget, *authPool, int) {
	trusted, pool := a.guard.isTrusted(ip, now), &a.strangers
	if trusted {
		pool = &a.known
	}
	if pool.pending >= authMaxConcurrentChecks {
		return nil, nil, 1
	}
	if pool.started.IsZero() || now.Sub(pool.started) >= authRateWindow {
		pool.started, pool.checks = now, 0
	}
	if pool.checks >= authMaxChecksPerMinute {
		return nil, nil, authRetrySeconds(authRateWindow - now.Sub(pool.started))
	}
	client, retry := a.clients.reserve(ip, trusted, now)
	if retry > 0 {
		return nil, nil, retry
	}
	pool.pending++
	pool.checks++
	return client, pool, 0
}

func (a *authenticator) cacheLocked(key [32]byte, user authUser, now time.Time) {
	if _, exists := a.cache[key]; exists {
		a.cache[key] = authCacheEntry{user.Username, user.PasswordHash, now.Add(authCacheTTL)}
		return
	}
	if len(a.cache) >= authMaxCacheEntries {
		var oldestKey [32]byte
		var oldest time.Time
		for candidate, entry := range a.cache {
			if !now.Before(entry.expires) {
				delete(a.cache, candidate)
				continue
			}
			if oldest.IsZero() || entry.expires.Before(oldest) {
				oldestKey, oldest = candidate, entry.expires
			}
		}
		if len(a.cache) >= authMaxCacheEntries {
			delete(a.cache, oldestKey)
		}
	}
	a.cache[key] = authCacheEntry{user.Username, user.PasswordHash, now.Add(authCacheTTL)}
}

func authFailure(w http.ResponseWriter, status int, retry int) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Basic realm="TVB", charset="UTF-8"`)
	}
	if retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
	}
	switch status {
	case http.StatusUnauthorized:
		http.Error(w, "authentication required", status)
	case http.StatusForbidden:
		http.Error(w, "HTTPS is required", status)
	case http.StatusTooManyRequests:
		http.Error(w, "authentication rate limit exceeded; retry later", status)
	default:
		http.Error(w, "authentication temporarily unavailable", status)
	}
}

func (a *authenticator) Wrap(next http.Handler) http.Handler {
	if !a.options.enabled {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		// Never interpret forwarded headers as proof of TLS. This version's
		// authentication is for a direct HTTPS listener, not a reverse proxy.
		if request.TLS == nil {
			authFailure(w, http.StatusForbidden, 0)
			return
		}
		w.Header().Add("Vary", "Authorization")
		now := a.now()
		ip := clientKey(request.RemoteAddr)
		devices := a.devices.refresh(now)
		if a.devices.serve(w, request, next, devices, ip, now) {
			return
		}
		a.mu.Lock()
		a.reloadLocked(now)
		loadErr := a.loadErr
		a.mu.Unlock()
		if loadErr != nil && devices == devicesOn && noPasswordAccounts(loadErr) {
			event := guardMissingLogin
			if _, _, ok := request.BasicAuth(); ok {
				event = guardWrongLogin
			}
			a.guard.note(event, ip)
			deviceUnauthorized(w, "")
			return
		}
		// With bound TVs the server also starts with a broken users file, and
		// "update" takes anything but 200 and 401 from /healthz for a failure.
		unavailable := loadErr != nil && (devices != devicesOn || request.Header.Get("Authorization") != "")
		if unavailable {
			authFailure(w, http.StatusServiceUnavailable, 1)
			return
		}
		headers := request.Header.Values("Authorization")
		if len(headers) != 1 || len(headers[0]) > 4096 {
			a.guard.note(guardMissingLogin, ip)
			authFailure(w, http.StatusUnauthorized, 0)
			return
		}
		username, password, ok := request.BasicAuth()
		if !ok || username == "" || len(username) > 64 || password == "" || len(password) > 1024 {
			a.guard.note(guardMissingLogin, ip)
			authFailure(w, http.StatusUnauthorized, 0)
			return
		}
		key := a.credentialKey(username, password)
		a.mu.Lock()
		user, known := a.users[username]
		if cached, found := a.cache[key]; found {
			if known && !user.Disabled && cached.username == user.Username && cached.passwordHash == user.PasswordHash && now.Before(cached.expires) {
				// Idle expiry avoids simultaneous HLS connections rehashing a
				// continuously used password every minute. File reload still
				// revokes changed/disabled accounts within one second.
				a.guard.loggedIn(request.Context(), ip, now)
				cached.expires = now.Add(authCacheTTL)
				a.cache[key] = cached
				a.mu.Unlock()
				next.ServeHTTP(w, request)
				return
			}
			delete(a.cache, key)
		}
		if pending := a.flights[key]; pending != nil {
			if pending.waiters >= authMaxFlightWaiters {
				a.mu.Unlock()
				a.guard.note(guardRateLimited, ip)
				authFailure(w, http.StatusTooManyRequests, 1)
				return
			}
			// One identical guess counts once per peer, including peers that
			// join a shared check. Different guesses retain independent budgets.
			if pending.clients[ip] == nil {
				budget, retry := a.clients.reserve(ip, a.guard.isTrusted(ip, now), now)
				if retry > 0 {
					a.mu.Unlock()
					a.guard.note(guardRateLimited, ip)
					authFailure(w, http.StatusTooManyRequests, retry)
					return
				}
				pending.clients[ip] = budget
			}
			pending.waiters++
			a.mu.Unlock()
			select {
			case <-request.Context().Done():
				a.mu.Lock()
				pending.waiters--
				a.mu.Unlock()
				return
			case <-pending.done:
			}
			a.mu.Lock()
			pending.waiters--
			now = a.now()
			a.reloadLocked(now)
			unavailable = a.loadErr != nil
			current, exists := a.users[username]
			valid := pending.valid && !unavailable && pending.revision == a.revision &&
				exists && !current.Disabled && current.PasswordHash == pending.user.PasswordHash
			if valid {
				a.guard.loggedIn(request.Context(), ip, now)
				a.cacheLocked(key, current, now)
			}
			a.mu.Unlock()
			if unavailable {
				authFailure(w, http.StatusServiceUnavailable, 1)
			} else if !valid {
				a.guard.note(guardWrongLogin, ip)
				authFailure(w, http.StatusUnauthorized, 0)
			} else {
				next.ServeHTTP(w, request)
			}
			return
		}
		budget, pool, retry := a.reserveLocked(ip, now)
		if retry > 0 {
			a.mu.Unlock()
			a.guard.note(guardRateLimited, ip)
			authFailure(w, http.StatusTooManyRequests, retry)
			return
		}
		revision := a.revision
		pending := &authFlight{done: make(chan struct{}), revision: revision, user: user,
			clients: map[string]*authIPBudget{ip: budget}}
		a.flights[key] = pending
		encoded := a.dummyHash
		if known {
			encoded = user.PasswordHash
		}
		a.mu.Unlock()
		passwordBytes := []byte(password)
		matched := a.verify(encoded, passwordBytes)
		clear(passwordBytes)
		valid := known && !user.Disabled && matched
		a.mu.Lock()
		pool.pending--
		for _, budget := range pending.clients {
			budget.pending--
			if !valid {
				budget.failures++
			}
		}
		now = a.now()
		a.reloadLocked(now)
		unavailable = a.loadErr != nil
		// A concurrent reload must not reintroduce a revoked account into cache.
		valid = valid && !unavailable && revision == a.revision
		if valid {
			a.guard.loggedIn(request.Context(), ip, now)
			a.cacheLocked(key, user, now)
		}
		pending.valid = valid
		delete(a.flights, key)
		close(pending.done)
		a.mu.Unlock()
		if unavailable {
			authFailure(w, http.StatusServiceUnavailable, 1)
			return
		}
		if !valid {
			a.guard.note(guardWrongLogin, ip)
			authFailure(w, http.StatusUnauthorized, 0)
			return
		}
		next.ServeHTTP(w, request)
	})
}
