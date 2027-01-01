package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	deviceScheme          = "TVB-Device"
	deviceNonceTTL        = time.Minute
	deviceTokenTTL        = time.Hour
	deviceTokenRenew      = 30 * time.Minute
	deviceTokenOverlap    = time.Minute
	deviceChecksPerMinute = 10
)

type devicesState int

const (
	devicesOff devicesState = iota // no file
	devicesOn
	devicesBroken
)

type deviceClient struct {
	started   time.Time
	checks    int
	lastNonce int64
}

type deviceToken struct {
	device  string
	expires time.Time
}

// deviceLogin lets TVs log in with their own key instead of a password. The
// authenticator hands it the requests that concern it.
type deviceLogin struct {
	path, host string
	guard      *clientGuard
	verify     func(*ecdsa.PublicKey, []byte, []byte) bool
	nonceKey   [32]byte
	started    time.Time

	mu       sync.Mutex
	state    devicesState
	loadErr  error // nil when there is no file
	lastLoad time.Time
	database deviceDatabase
	clients  map[string]*deviceClient
	tokens   map[[32]byte]deviceToken
	failures authBudgets // wrong codes on the binding page
}

func newDeviceLogin(options authOptions, guard *clientGuard, now time.Time) *deviceLogin {
	d := &deviceLogin{path: options.devicesFile, host: options.serverName, guard: guard, verify: ecdsa.VerifyASN1, started: now,
		clients: make(map[string]*deviceClient), tokens: make(map[[32]byte]deviceToken), failures: make(authBudgets)}
	rand.Read(d.nonceKey[:])
	d.refresh(now)
	return d
}

// refresh reads the file at most once per second, like the users file.
func (d *deviceLogin) refresh(now time.Time) devicesState {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.path == "" || now.Sub(d.lastLoad) < authReloadInterval {
		return d.state
	}
	d.lastLoad = now
	database, err := loadDeviceDatabase(d.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		if d.state != devicesBroken {
			log.Printf("TV login is unavailable: %v", err)
		}
		// Tokens work again once the file is repaired.
		d.state, d.loadErr = devicesBroken, err
		return d.state
	}
	d.state, d.loadErr, d.database = devicesOn, nil, database
	if err != nil {
		d.state = devicesOff
	}
	for hash, token := range d.tokens {
		if !d.database.bound(token.device) {
			delete(d.tokens, hash)
		}
	}
	for device := range d.clients {
		if !d.database.bound(device) {
			delete(d.clients, device)
		}
	}
	return d.state
}

func deviceFailure(w http.ResponseWriter, status, retry int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	if retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
	}
	http.Error(w, message, status) // adds nosniff
}

func deviceUnauthorized(w http.ResponseWriter, reason string) {
	challenge := deviceScheme
	if reason != "" {
		challenge += ` error="` + reason + `"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	deviceFailure(w, http.StatusUnauthorized, 0, "TV login required")
}

// serve answers the device routes and requests with a token. It returns false
// for everything that password authentication has to decide.
func (d *deviceLogin) serve(w http.ResponseWriter, request *http.Request, next http.Handler, state devicesState, ip string, now time.Time) bool {
	path := request.URL.Path
	headers := request.Header.Values("Authorization")
	scheme, credentials := "", ""
	if len(headers) == 1 {
		scheme, credentials, _ = strings.Cut(headers[0], " ")
	}
	bearer := strings.HasPrefix(path, "/hls/") && strings.EqualFold(scheme, "Bearer")
	if state == devicesOff || !bearer && path != "/bind" && !strings.HasPrefix(path, "/device/") {
		return false
	}
	switch {
	case path == "/bind":
		d.serveBind(w, request, state, ip, now)
	case state == devicesBroken:
		deviceFailure(w, http.StatusServiceUnavailable, 1, "TV login temporarily unavailable")
	case bearer:
		if !d.validToken(credentials, now) {
			d.guard.note(guardMissingLogin, ip)
			deviceUnauthorized(w, "invalid_token")
			return true
		}
		d.guard.loggedIn(request.Context(), ip, now)
		if !playbackPath(path) {
			deviceFailure(w, http.StatusNotFound, 0, "not found")
			return true
		}
		next.ServeHTTP(w, request)
	case path != "/device/challenge" && path != "/device/token":
		deviceFailure(w, http.StatusNotFound, 0, "not found")
	case request.Method != http.MethodGet:
		w.Header().Set("Allow", "GET")
		deviceFailure(w, http.StatusMethodNotAllowed, 0, "method not allowed")
	case path == "/device/challenge":
		deviceJSON(w, struct {
			Nonce string `json:"nonce"`
		}{d.newNonce(now)})
	default:
		if !strings.EqualFold(scheme, deviceScheme) {
			credentials = ""
		}
		d.serveToken(w, request, credentials, ip, now)
	}
	return true
}

// playbackPath limits a token to what a player needs. It removes the prefix
// in the same way as relay.ServeHTTP.
func playbackPath(path string) bool {
	path = strings.TrimPrefix(path, "/hls")
	return path == "/live.m3u8" || path == "/asset" || path == "/healthz" || strings.HasPrefix(path, "/playlist/")
}

func deviceJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	json.NewEncoder(w).Encode(value)
}

func (d *deviceLogin) validToken(token string, now time.Time) bool {
	hash := sha256.Sum256([]byte(token))
	d.mu.Lock()
	defer d.mu.Unlock()
	known, ok := d.tokens[hash]
	return ok && now.Before(known.expires)
}

func (d *deviceLogin) nonceMAC(body []byte) []byte {
	mac := hmac.New(sha256.New, d.nonceKey[:])
	mac.Write([]byte("tvb-transfer/nonce/v1\n"))
	mac.Write(body)
	return mac.Sum(nil)
}

// nonceTime follows the monotonic clock, so that correcting the computer's
// clock cannot make a TV wait until the old time has passed again.
func (d *deviceLogin) nonceTime(now time.Time) int64 {
	return d.started.UnixNano() + int64(now.Sub(d.started))
}

func (d *deviceLogin) newNonce(now time.Time) string {
	nonce := make([]byte, 24, 56)
	binary.BigEndian.PutUint64(nonce, uint64(d.nonceTime(now)))
	rand.Read(nonce[8:])
	return deviceBase64.EncodeToString(append(nonce, d.nonceMAC(nonce)...))
}

func (d *deviceLogin) checkNonce(nonce []byte, now time.Time) (issued int64, ok bool) {
	if !hmac.Equal(d.nonceMAC(nonce[:24]), nonce[24:]) {
		return 0, false
	}
	issued = int64(binary.BigEndian.Uint64(nonce))
	age := time.Duration(d.nonceTime(now) - issued)
	return issued, age >= 0 && age < deviceNonceTTL
}

func deviceMessage(host, device, nonce string) []byte {
	return []byte("tvb-transfer/device-token/v1\n" + host + "\n" + device + "\n" + nonce)
}

// serveToken checks the cheap things first. A signature is only verified for
// the key of a bound TV, so strangers cannot cause that work.
func (d *deviceLogin) serveToken(w http.ResponseWriter, request *http.Request, credentials, ip string, now time.Time) {
	parts := strings.SplitN(credentials, ".", 5)
	if len(parts) != 4 {
		deviceFailure(w, http.StatusBadRequest, 0, "malformed request")
		return
	}
	var raw [4][]byte // id, key, nonce, signature
	for i, limits := range [4][2]int{{32, 32}, {80, 160}, {56, 56}, {8, 104}} {
		var err error
		if len(parts[i]) <= 256 {
			raw[i], err = deviceBase64.DecodeString(parts[i])
		}
		if err != nil || len(raw[i]) < limits[0] || len(raw[i]) > limits[1] {
			deviceFailure(w, http.StatusBadRequest, 0, "malformed request")
			return
		}
	}
	issued, ok := d.checkNonce(raw[2], now)
	if !ok {
		deviceFailure(w, http.StatusBadRequest, 0, "invalid or expired nonce")
		return
	}
	device := parts[0]
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.database.bound(device) {
		d.guard.note(guardMissingLogin, ip)
		deviceUnauthorized(w, "unknown_device")
		return
	}
	if sha256.Sum256(raw[1]) != [32]byte(raw[0]) {
		deviceFailure(w, http.StatusBadRequest, 0, "key does not belong to the device")
		return
	}
	client := d.clients[device]
	if client == nil {
		client = &deviceClient{}
		d.clients[device] = client
	}
	if now.Sub(client.started) >= authRateWindow {
		client.started, client.checks = now, 0
	}
	if client.checks >= deviceChecksPerMinute {
		d.guard.note(guardRateLimited, ip)
		deviceFailure(w, http.StatusTooManyRequests, authRetrySeconds(authRateWindow-now.Sub(client.started)), "too many requests; retry later")
		return
	}
	if issued <= client.lastNonce {
		deviceFailure(w, http.StatusBadRequest, 0, "nonce already used")
		return
	}
	client.checks++
	// Holding the lock is cheap at this rate, and no nonce can be used twice.
	if !d.verifySignature(raw[1], deviceMessage(d.host, device, parts[2]), raw[3]) {
		d.guard.note(guardWrongLogin, ip)
		deviceFailure(w, http.StatusBadRequest, 0, "invalid signature")
		return
	}
	client.lastNonce = issued
	d.guard.loggedIn(request.Context(), ip, now)
	deviceJSON(w, struct {
		Token      string `json:"token"`
		RenewAfter int    `json:"renew_after"`
		ExpiresIn  int    `json:"expires_in"`
	}{d.issueLocked(device, now), int(deviceTokenRenew.Seconds()), int(deviceTokenTTL.Seconds())})
}

func (d *deviceLogin) verifySignature(key, message, signature []byte) bool {
	parsed, err := x509.ParsePKIXPublicKey(key)
	public, ok := parsed.(*ecdsa.PublicKey)
	if err != nil || !ok || public.Curve != elliptic.P384() && public.Curve != elliptic.P256() {
		return false
	}
	digest := sha512.Sum384(message)
	return d.verify(public, digest[:], signature)
}

// issueLocked replaces the older token of the TV. That one stays valid for a
// moment for requests under way, but a copied key cannot serve two TVs.
func (d *deviceLogin) issueLocked(device string, now time.Time) string {
	for hash, token := range d.tokens {
		if token.device == device && token.expires.After(now.Add(deviceTokenOverlap)) {
			token.expires = now.Add(deviceTokenOverlap)
			d.tokens[hash] = token
		}
		if !now.Before(token.expires) {
			delete(d.tokens, hash)
		}
	}
	random := make([]byte, 32)
	rand.Read(random)
	token := deviceBase64.EncodeToString(random)
	d.tokens[sha256.Sum256([]byte(token))] = deviceToken{device, now.Add(deviceTokenTTL)}
	return token
}
