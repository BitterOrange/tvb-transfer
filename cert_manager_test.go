package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/dns01"
)

// fakeACME implements the parts of RFC 8555 that lego uses. It trusts request
// signatures, which are lego's business, and issues real certificates.
type fakeACME struct {
	*httptest.Server
	t   *testing.T
	key *ecdsa.PrivateKey
	ca  *x509.Certificate

	mu          sync.Mutex
	lifetime    time.Duration
	registered  bool
	accounts    int
	orders      int
	fail        bool // reject new orders
	mismatch    bool // issue for another domain
	renewEarly  bool // ARI window in the past
	records     map[string]bool
	validated   bool
	certificate []byte
}

func newFakeACME(t *testing.T) *fakeACME {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Fake CA"}, IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, SubjectKeyId: []byte{1, 2, 3, 4},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(1000 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	server := &fakeACME{t: t, key: key, ca: ca, lifetime: 90 * 24 * time.Hour, records: map[string]bool{}}
	server.Server = httptest.NewTLSServer(http.HandlerFunc(server.serve))
	t.Cleanup(server.Close)
	return server
}

func (s *fakeACME) serve(w http.ResponseWriter, request *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Replay-Nonce", fmt.Sprintf("nonce-%d", time.Now().UnixNano()))
	reply := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	problem := func(status int, kind string) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "urn:ietf:params:acme:error:" + kind, "detail": "simulated " + kind, "status": status})
	}
	var envelope struct{ Payload string }
	var payload struct {
		OnlyReturnExisting   bool   `json:"onlyReturnExisting"`
		TermsOfServiceAgreed bool   `json:"termsOfServiceAgreed"`
		CSR                  string `json:"csr"`
	}
	if request.Method == http.MethodPost {
		_ = json.NewDecoder(request.Body).Decode(&envelope)
		body, _ := base64.RawURLEncoding.DecodeString(envelope.Payload)
		_ = json.Unmarshal(body, &payload)
	}
	order := map[string]any{"status": "pending", "identifiers": []any{map[string]string{"type": "dns", "value": "tv.example.org"}},
		"authorizations": []string{s.URL + "/authz"}, "finalize": s.URL + "/finalize"}
	challengeObject := map[string]any{"type": "dns-01", "url": s.URL + "/challenge", "token": "token", "status": "pending"}
	if s.validated {
		challengeObject["status"] = "valid"
	}
	switch path := request.URL.Path; {
	case path == "/directory":
		reply(200, map[string]any{"newNonce": s.URL + "/nonce", "newAccount": s.URL + "/account", "newOrder": s.URL + "/order",
			"revokeCert": s.URL + "/revoke", "keyChange": s.URL + "/key", "renewalInfo": s.URL + "/renewal",
			"meta": map[string]any{"termsOfService": s.URL + "/terms"}})
	case path == "/nonce":
	case path == "/account":
		w.Header().Set("Location", s.URL+"/account/1")
		switch {
		case payload.OnlyReturnExisting && !s.registered:
			problem(400, "accountDoesNotExist")
		case payload.OnlyReturnExisting:
			reply(200, map[string]any{"status": "valid"})
		case !payload.TermsOfServiceAgreed:
			problem(403, "userActionRequired")
		default:
			s.registered = true
			s.accounts++
			reply(201, map[string]any{"status": "valid"})
		}
	case path == "/order":
		if s.fail {
			problem(500, "serverInternal")
			return
		}
		s.orders++
		s.validated = false
		w.Header().Set("Location", s.URL+"/order/1")
		reply(201, order)
	case path == "/authz":
		status := "pending"
		if s.validated {
			status = "valid"
		}
		reply(200, map[string]any{"status": status, "identifier": map[string]string{"type": "dns", "value": "tv.example.org"}, "challenges": []any{challengeObject}})
	case path == "/challenge":
		if len(s.records) == 0 {
			problem(403, "unauthorized")
			return
		}
		s.validated = true
		challengeObject["status"] = "valid"
		reply(200, challengeObject)
	case path == "/finalize":
		der, err := base64.RawURLEncoding.DecodeString(payload.CSR)
		if err != nil {
			s.t.Error(err)
		}
		s.certificate = s.sign(der)
		order["status"], order["certificate"] = "valid", s.URL+"/certificate"
		reply(200, order)
	case path == "/certificate":
		_, _ = w.Write(s.certificate)
	case strings.HasPrefix(path, "/renewal/"):
		start := time.Now().Add(30 * 24 * time.Hour)
		if s.renewEarly {
			start = time.Now().Add(-48 * time.Hour)
		}
		reply(200, map[string]any{"suggestedWindow": map[string]any{"start": start, "end": start.Add(time.Hour)}})
	default:
		problem(404, "malformed")
	}
}

func (s *fakeACME) sign(csrDER []byte) []byte {
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		s.t.Error(err)
		return nil
	}
	names := csr.DNSNames
	if s.mismatch {
		names = []string{"other.example.org"}
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), DNSNames: names,
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(s.lifetime), AuthorityKeyId: s.ca.SubjectKeyId}
	der, err := x509.CreateCertificate(rand.Reader, template, s.ca, csr.PublicKey, s.key)
	if err != nil {
		s.t.Error(err)
		return nil
	}
	return append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.ca.Raw})...)
}

// fakeDNS stands in for AliDNS.
type fakeDNS struct {
	values      map[string]bool // refused when repeated, like AliDNS does
	cleanUpErr  error
	server      *fakeACME
	credentials certCredentials
	err         error
}

func (d *fakeDNS) change(name string, present bool) error {
	d.server.mu.Lock()
	defer d.server.mu.Unlock()
	if d.err != nil {
		return d.err
	}
	if present {
		d.server.records[name] = true
	} else {
		delete(d.server.records, name)
	}
	return nil
}
func (d *fakeDNS) Present(_ context.Context, domain, _, value string) error {
	if d.values[value] {
		return errors.New("DomainRecordDuplicate")
	}
	d.values[value] = true
	return d.change(domain, true)
}
func (d *fakeDNS) CleanUp(_ context.Context, domain, _, value string) error {
	if d.cleanUpErr != nil {
		return d.cleanUpErr
	}
	delete(d.values, value)
	return d.change(domain, false)
}

func newTestCertManager(t *testing.T) (*certManager, *fakeACME, *fakeDNS) {
	t.Helper()
	server := newFakeACME(t)
	dir := t.TempDir()
	cfg := config{baseDir: dir, tls: tlsOptions{enabled: true, autoRenew: true, serverName: "tv.example.org",
		certFile: filepath.Join(dir, ".certs", "fullchain.pem"), keyFile: filepath.Join(dir, ".certs", "privkey.pem")}}
	manager, err := newCertManager(cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	manager.directory, manager.client = server.URL+"/directory", server.Client()
	dns := &fakeDNS{server: server, values: map[string]bool{}}
	manager.newProvider = func(credentials certCredentials) (challenge.Provider, []dns01.ChallengeOption, error) {
		dns.credentials = credentials
		return dns, []dns01.ChallengeOption{dns01.PropagationWait(0, true)}, nil
	}
	return manager, server, dns
}

func answers(secrets []string, line string) certPrompter {
	return certPrompter{
		line: func(string) (string, error) { return line, nil },
		secret: func(string) (string, error) {
			if len(secrets) == 0 {
				return "", errors.New("unexpected credential prompt")
			}
			value := secrets[0]
			secrets = secrets[1:]
			return value, nil
		},
	}
}

func mustSetUp(t *testing.T, manager *certManager) {
	t.Helper()
	var out bytes.Buffer
	if err := manager.setup(t.Context(), certOptions{}, answers([]string{"test-id", "test-secret"}, "yes"), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "test-id") || strings.Contains(out.String(), "test-secret") {
		t.Fatal("setup printed a credential")
	}
}

func TestCertSetupIssuesAndKeepsScriptLayout(t *testing.T) {
	t.Parallel() // lego waits between polls
	manager, server, dns := newTestCertManager(t)
	mustSetUp(t, manager)
	if server.orders != 1 || server.accounts != 1 || len(server.records) != 0 {
		t.Fatalf("orders=%d accounts=%d leftover records=%v", server.orders, server.accounts, server.records)
	}
	if dns.credentials != (certCredentials{"test-id", "test-secret"}) {
		t.Fatal("the DNS provider got other credentials")
	}
	if manager.current() == nil {
		t.Fatal("no valid certificate was deployed")
	}
	// issue-renew-cert would deploy these files again if they were older.
	for source, target := range map[string]string{manager.stateFile(".crt"): manager.certFile, manager.stateFile(".key"): manager.keyFile} {
		left, leftErr := os.ReadFile(source)
		right, rightErr := os.ReadFile(target)
		if leftErr != nil || rightErr != nil || !bytes.Equal(left, right) {
			t.Fatalf("%s and %s differ", source, target)
		}
	}
	if runtime.GOOS != "windows" {
		for _, path := range []string{manager.secretsDir, manager.stateDir, filepath.Dir(manager.keyFile)} {
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o700 {
				t.Fatalf("%s: %v %v", path, info, err)
			}
		}
		id, _ := manager.credentialFiles()
		for _, path := range []string{id, manager.keyFile, manager.stateFile(".key")} {
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("%s: %v %v", path, info, err)
			}
		}
	}
	// A second setup reuses everything and asks nothing.
	if err := manager.setup(t.Context(), certOptions{}, answers(nil, "no"), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if server.orders != 1 || server.accounts != 1 {
		t.Fatal("setup did not reuse the account and certificate")
	}
}

func TestCertSetupRequiresAgreement(t *testing.T) {
	manager, server, _ := newTestCertManager(t)
	err := manager.setup(t.Context(), certOptions{}, answers([]string{"id", "secret"}, "no"), &bytes.Buffer{})
	if err == nil || server.accounts != 0 || server.orders != 0 {
		t.Fatalf("err=%v accounts=%d orders=%d", err, server.accounts, server.orders)
	}
}

func TestCertCheckRenewsOnlyWhenDue(t *testing.T) {
	t.Parallel() // lego waits between polls
	manager, server, _ := newTestCertManager(t)
	if _, err := manager.check(t.Context(), false); !errors.Is(err, errCertNotSetUp) {
		t.Fatalf("err=%v", err)
	}
	mustSetUp(t, manager)
	first := manager.current()
	if deployed, err := manager.check(t.Context(), false); deployed || err != nil {
		t.Fatalf("deployed=%t err=%v", deployed, err)
	}
	server.renewEarly = true
	if deployed, err := manager.check(t.Context(), false); !deployed || err != nil {
		t.Fatalf("early renewal request ignored: %t %v", deployed, err)
	}
	server.renewEarly = false
	manager.now = func() time.Time { return time.Now().Add(61 * 24 * time.Hour) }
	server.lifetime = 200 * 24 * time.Hour
	if deployed, err := manager.check(t.Context(), false); !deployed || err != nil {
		t.Fatalf("due certificate not renewed: %t %v", deployed, err)
	}
	if !manager.current().NotAfter.After(first.NotAfter) || server.orders != 3 {
		t.Fatalf("orders=%d", server.orders)
	}
	stats := manager.stats()
	if stats["auto_renew"] != true || stats["last_error"] != nil || stats["last_renewal"] == nil {
		t.Fatalf("stats=%v", stats)
	}
}

func TestCertFailedRenewalKeepsCertificate(t *testing.T) {
	t.Parallel() // lego waits between polls
	manager, server, dns := newTestCertManager(t)
	mustSetUp(t, manager)
	before, err := os.ReadFile(manager.certFile)
	if err != nil {
		t.Fatal(err)
	}
	for name, breakIt := range map[string]func(){
		"authority":    func() { server.fail = true },
		"wrong domain": func() { server.mismatch = true },
		"dns":          func() { dns.err = errors.New("InvalidAccessKeyId: test-id signed with test-secret") },
	} {
		server.fail, server.mismatch, dns.err = false, false, nil
		breakIt()
		deployed, err := manager.check(t.Context(), true)
		if err == nil || deployed {
			t.Fatalf("%s: deployed=%t err=%v", name, deployed, err)
		}
		if message := fmt.Sprint(err, manager.stats()); strings.Contains(message, "test-id") || strings.Contains(message, "test-secret") {
			t.Fatalf("%s: a credential leaked", name)
		}
		if after, _ := os.ReadFile(manager.certFile); !bytes.Equal(before, after) || manager.current() == nil {
			t.Fatalf("%s: the deployed certificate changed", name)
		}
		if manager.stats()["last_error"] == nil {
			t.Fatalf("%s: /stats hides the failure", name)
		}
	}
	server.fail, server.mismatch, dns.err = false, false, nil
	if deployed, err := manager.check(t.Context(), true); !deployed || err != nil {
		t.Fatalf("no recovery: %t %v", deployed, err)
	}
}

func TestCertCheckAdoptsLegoAccountAndFinishesDeployment(t *testing.T) {
	t.Parallel() // lego waits between polls
	manager, server, _ := newTestCertManager(t)
	mustSetUp(t, manager)
	accountFile, _ := manager.accountFiles()
	// Only the key is needed to find the account again.
	if err := os.Remove(accountFile); err != nil {
		t.Fatal(err)
	}
	// The script or a power cut left the certificate undeployed.
	if err := os.Remove(manager.certFile); err != nil {
		t.Fatal(err)
	}
	if deployed, err := manager.check(t.Context(), false); !deployed || err != nil || server.orders != 1 {
		t.Fatalf("stored certificate not deployed: %t %v orders=%d", deployed, err, server.orders)
	}
	if deployed, err := manager.check(t.Context(), true); !deployed || err != nil || server.accounts != 1 {
		t.Fatalf("account not recovered: %t %v accounts=%d", deployed, err, server.accounts)
	}
}

func TestCertCheckRespectsLock(t *testing.T) {
	t.Parallel() // lego waits between polls
	manager, _, _ := newTestCertManager(t)
	mustSetUp(t, manager)
	unlock, err := lockFile(filepath.Join(manager.stateDir, "renew.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.check(t.Context(), true); !errors.Is(err, errCertBusy) {
		t.Fatalf("err=%v", err)
	}
	unlock()
	if _, err := manager.check(t.Context(), true); err != nil {
		t.Fatal(err)
	}
}

func TestCertRenewalDelay(t *testing.T) {
	manager := &certManager{now: time.Now}
	leaf := func(left time.Duration) *x509.Certificate { return &x509.Certificate{NotAfter: time.Now().Add(left)} }
	failure := errors.New("failed")
	if delay := manager.nextDelay(leaf(time.Hour), failure); delay != certUrgentRetry {
		t.Fatalf("delay=%s", delay)
	}
	for _, delay := range []time.Duration{manager.nextDelay(leaf(30*24*time.Hour), failure), manager.nextDelay(leaf(time.Hour), nil), manager.nextDelay(nil, errCertNotSetUp)} {
		if delay < certCheckInterval-time.Hour || delay > certCheckInterval+time.Hour {
			t.Fatalf("delay=%s", delay)
		}
	}
}

func TestCertManagerRejectsUnusableNames(t *testing.T) {
	for _, name := range []string{placeholderServerName, "192.168.1.10", "localhost"} {
		if _, err := newCertManager(config{tls: tlsOptions{enabled: true, serverName: name}}, false); err == nil {
			t.Fatalf("accepted %s", name)
		}
	}
	manager, err := newCertManager(config{baseDir: "/base", tls: tlsOptions{enabled: true, serverName: "tv.example.org", certFile: "/production"}}, true)
	if err != nil || manager.certFile == "/production" || !strings.Contains(manager.stateDir, ".acme-staging") {
		t.Fatalf("staging would touch production files: %+v %v", manager, err)
	}
}

func TestParseDNSResolvers(t *testing.T) {
	got, err := parseDNSResolvers("223.5.5.5, 119.29.29.29:5353,2400:3200::1")
	if err != nil || strings.Join(got, " ") != "223.5.5.5:53 119.29.29.29:5353 [2400:3200::1]:53" {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"", "dns.example.com", "223.5.5.5:99999", "223.5.5.5,,1.1.1.1"} {
		if _, err := parseDNSResolvers(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestAliDNSProviderAcceptsStoredCredentials(t *testing.T) {
	manager := &certManager{resolvers: []string{defaultDNSResolvers}}
	if _, _, err := manager.aliDNS(certCredentials{"id", "secret"}); err != nil {
		t.Fatal(err)
	}
}

func TestCertSetupFinishesUnregisteredAccount(t *testing.T) {
	t.Parallel()
	manager, server, _ := newTestCertManager(t)
	mustSetUp(t, manager)
	accountFile, _ := manager.accountFiles()
	if err := os.Remove(accountFile); err != nil {
		t.Fatal(err)
	}
	server.registered = false // lego was interrupted before it registered
	if err := manager.setup(t.Context(), certOptions{}, answers(nil, "yes"), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if server.accounts != 2 {
		t.Fatalf("accounts=%d", server.accounts)
	}
	if user, err := manager.loadAccount(); err != nil || !user.registered() {
		t.Fatalf("%+v %v", user, err)
	}
}

func TestCertSetupKeepsWorkingCredentials(t *testing.T) {
	t.Parallel()
	manager, _, dns := newTestCertManager(t)
	mustSetUp(t, manager)
	dns.err = errors.New("InvalidAccessKeyId: typo-id")
	err := manager.setup(t.Context(), certOptions{replaceKeys: true}, answers([]string{"typo-id", "typo-secret"}, "yes"), &bytes.Buffer{})
	if err == nil || strings.Contains(err.Error(), "typo-id") {
		t.Fatalf("err=%v", err)
	}
	if stored, err := manager.loadCredentials(); err != nil || stored.id != "test-id" {
		t.Fatal("working credentials were replaced")
	}
}

func TestExpiredCertificateIsRenewedAfterStart(t *testing.T) {
	t.Parallel()
	manager, _, _ := newTestCertManager(t)
	mustSetUp(t, manager)
	for _, file := range []string{manager.certFile, manager.stateFile(".crt")} {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	if !manager.setUp() {
		t.Fatal("not recognized as set up")
	}
	loader := &certificateLoader{options: manager.options(manager.certFile, manager.keyFile)}
	if _, err := loader.getCertificate(nil); err == nil {
		t.Fatal("served without a certificate")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go manager.loop(ctx)
	for deadline := time.Now().Add(20 * time.Second); manager.current() == nil; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the loop did not renew at once")
		}
	}
	loader.checked = time.Time{}
	if _, err := loader.getCertificate(nil); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialTestSurvivesLeftoverRecord(t *testing.T) {
	manager, _, dns := newTestCertManager(t)
	dns.cleanUpErr = errors.New("Forbidden.RAM")
	if err := manager.testCredentials(t.Context(), certCredentials{"id", "secret"}); err == nil {
		t.Fatal("missing delete permission was not noticed")
	}
	dns.cleanUpErr = nil
	if err := manager.testCredentials(t.Context(), certCredentials{"id", "secret"}); err != nil {
		t.Fatal(err)
	}
}

func TestCertStatusMentionsDisabledRenewal(t *testing.T) {
	t.Parallel()
	manager, _, _ := newTestCertManager(t)
	mustSetUp(t, manager)
	for off, want := range map[bool]string{false: "automatic renewal is set up", true: "auto_renew is false"} {
		var out bytes.Buffer
		manager.renewalOff = off
		if err := manager.describe(&out); err != nil || !strings.Contains(out.String(), want) {
			t.Fatalf("off=%t: %s %v", off, out.String(), err)
		}
	}
}
