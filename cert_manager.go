package main

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/dns01"
	"github.com/go-acme/lego/v5/lego"
	legolog "github.com/go-acme/lego/v5/log"
	"github.com/go-acme/lego/v5/providers/dns/alidns"
	"github.com/go-acme/lego/v5/registration"
)

const (
	acmeProduction = "https://acme-v02.api.letsencrypt.org/directory"
	acmeStaging    = "https://acme-staging-v02.api.letsencrypt.org/directory"
	acmeAccountID  = "tvb-transfer"

	certCheckInterval = 12 * time.Hour
	certUrgentRetry   = time.Hour
	certUrgentWindow  = 3 * 24 * time.Hour
	certIssueTimeout  = 20 * time.Minute
	dnsPropagation    = 5 * time.Minute
)

var (
	errCertNotSetUp = errors.New(`automatic renewal is not set up; run "tvb-transfer cert setup"`)
	errCertBusy     = errors.New("another certificate job is running")
)

// certCredentials is the AliDNS access key used for the DNS-01 challenge.
type certCredentials struct{ id, secret string }

// redact keeps the access key out of logs and /stats when an API error
// repeats the request.
func (c certCredentials) redact(message string) string {
	for _, value := range []string{c.id, c.secret} {
		if value != "" {
			message = strings.ReplaceAll(message, value, "[redacted]")
			message = strings.ReplaceAll(message, url.QueryEscape(value), "[redacted]")
		}
	}
	return message
}

// certManager issues and renews the HTTPS certificate with Let's Encrypt. It
// shares credentials, account, state layout and lock file with the older
// issue-renew-cert scripts, so both can work on the same directories.
type certManager struct {
	domain            string
	certFile, keyFile string
	secretsDir        string
	stateDir          string
	directory         string
	resolvers         []string
	renewalOff        bool // tls.auto_renew is false

	now         func() time.Time
	client      *http.Client // nil selects lego's default client
	newProvider func(certCredentials) (challenge.Provider, []dns01.ChallengeOption, error)

	mu     sync.Mutex
	status certStatus
}

type certStatus struct {
	lastCheck, lastRenewal time.Time
	lastError              string
	setUp                  bool
}

func newCertManager(cfg config, staging bool) (*certManager, error) {
	domain := cfg.tls.serverName
	switch {
	case !cfg.tls.enabled:
		return nil, errors.New("tls.enabled is false; there is no certificate to manage")
	case domain == placeholderServerName:
		return nil, fmt.Errorf("tls.server_name is still the placeholder %s; set your own domain in config.json first", domain)
	case net.ParseIP(domain) != nil || !strings.Contains(domain, "."):
		return nil, fmt.Errorf("tls.server_name %q is not a public domain name; certificates cannot be issued for it", domain)
	}
	manager := &certManager{
		domain: domain, certFile: cfg.tls.certFile, keyFile: cfg.tls.keyFile,
		secretsDir: filepath.Join(cfg.baseDir, ".secrets"),
		stateDir:   filepath.Join(cfg.baseDir, ".acme"),
		directory:  acmeProduction,
		resolvers:  cfg.tls.dnsResolvers,
		renewalOff: !cfg.tls.autoRenew,
		now:        time.Now,
	}
	if staging {
		// Test certificates never touch the production files.
		manager.directory = acmeStaging
		manager.stateDir = filepath.Join(cfg.baseDir, ".acme-staging")
		manager.certFile = filepath.Join(cfg.baseDir, ".certs-staging", "fullchain.pem")
		manager.keyFile = filepath.Join(cfg.baseDir, ".certs-staging", "privkey.pem")
	}
	manager.newProvider = manager.aliDNS
	return manager, nil
}

func (m *certManager) aliDNS(credentials certCredentials) (challenge.Provider, []dns01.ChallengeOption, error) {
	options := dns01.NewOptions()
	options.RecursiveNameservers = m.resolvers
	options.Timeout = 10 * time.Second
	dns01.SetDefaultClient(dns01.NewClient(options))
	providerConfig := alidns.NewDefaultConfig()
	providerConfig.APIKey, providerConfig.SecretKey = credentials.id, credentials.secret
	providerConfig.PropagationTimeout = dnsPropagation
	provider, err := alidns.NewDNSProviderConfig(providerConfig)
	return provider, nil, err
}

// serviceLogWriter follows log.SetOutput, which the Windows service changes
// after start-up.
type serviceLogWriter struct{}

func (serviceLogWriter) Write(p []byte) (int, error) {
	log.Print("certificate: " + strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func init() {
	legolog.SetDefault(slog.New(slog.NewTextHandler(serviceLogWriter{}, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			if attr.Key == slog.TimeKey { // the log package adds its own
				return slog.Attr{}
			}
			return attr
		},
	})))
}

func (m *certManager) credentialFiles() (id, secret string) {
	return filepath.Join(m.secretsDir, "alicloud-access-key"), filepath.Join(m.secretsDir, "alicloud-secret-key")
}

func (m *certManager) loadCredentials() (certCredentials, error) {
	var credentials certCredentials
	idFile, secretFile := m.credentialFiles()
	id, idErr := os.ReadFile(idFile)
	secret, secretErr := os.ReadFile(secretFile)
	if errors.Is(idErr, fs.ErrNotExist) && errors.Is(secretErr, fs.ErrNotExist) {
		return credentials, errCertNotSetUp
	}
	if err := errors.Join(idErr, secretErr); err != nil {
		return credentials, fmt.Errorf("read AliDNS credentials: %w", err)
	}
	credentials.id, credentials.secret = strings.TrimSpace(string(id)), strings.TrimSpace(string(secret))
	if credentials.id == "" || credentials.secret == "" {
		return credentials, errors.New(`an AliDNS credential file is empty; run "tvb-transfer cert setup -replace-credentials"`)
	}
	return credentials, nil
}

func (m *certManager) saveCredentials(credentials certCredentials) error {
	if err := privateDirectory(m.secretsDir); err != nil {
		return err
	}
	if err := restrictDirectory(m.secretsDir); err != nil {
		return err
	}
	idFile, secretFile := m.credentialFiles()
	if err := writeFileAtomic(idFile, []byte(credentials.id)); err != nil {
		return err
	}
	return writeFileAtomic(secretFile, []byte(credentials.secret))
}

// acmeUser is stored in lego's own account format.
type acmeUser struct {
	ID           string                `json:"id"`
	Email        string                `json:"email"`
	KeyType      certcrypto.KeyType    `json:"keyType"`
	Server       string                `json:"server"`
	Registration *acme.ExtendedAccount `json:"registration"`
	key          crypto.Signer
}

func (u *acmeUser) GetEmail() string                       { return u.Email }
func (u *acmeUser) GetRegistration() *acme.ExtendedAccount { return u.Registration }
func (u *acmeUser) GetPrivateKey() crypto.Signer           { return u.key }
func (u *acmeUser) registered() bool {
	return u.Registration != nil && u.Registration.Location != ""
}

func (m *certManager) accountFiles() (account, key string) {
	host := m.directory
	if parsed, err := url.Parse(m.directory); err == nil {
		host = parsed.Host
	}
	dir := filepath.Join(m.stateDir, "accounts", strings.ReplaceAll(host, ":", "_"), acmeAccountID)
	return filepath.Join(dir, "account.json"), filepath.Join(dir, acmeAccountID+".key")
}

// loadAccount returns errCertNotSetUp when no account key exists. A missing
// or damaged account.json is recovered from the key by the caller.
func (m *certManager) loadAccount() (*acmeUser, error) {
	accountFile, keyFile := m.accountFiles()
	body, err := os.ReadFile(keyFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errCertNotSetUp
	}
	if err != nil {
		return nil, fmt.Errorf("read ACME account key: %w", err)
	}
	key, err := certcrypto.ParsePEMPrivateKey(body)
	if err != nil {
		return nil, errors.New("the ACME account key is damaged")
	}
	user := &acmeUser{}
	if body, err := os.ReadFile(accountFile); err == nil {
		_ = json.Unmarshal(body, user)
	}
	user.ID, user.Server, user.key = acmeAccountID, m.directory, key
	return user, nil
}

func (m *certManager) saveAccount(user *acmeUser) error {
	accountFile, _ := m.accountFiles()
	body, err := json.MarshalIndent(user, "", "\t")
	if err != nil {
		return err
	}
	return writeFileAtomic(accountFile, body)
}

func (m *certManager) acmeClient(user *acmeUser) (*lego.Client, error) {
	config := lego.NewConfig(user)
	config.CADirURL = m.directory
	config.UserAgent = "tvb-transfer/" + version
	if m.client != nil {
		config.HTTPClient = m.client
	}
	client, err := lego.NewClient(config)
	if err != nil {
		return nil, fmt.Errorf("contact the certificate authority: %w", err)
	}
	return client, nil
}

// setUp reports whether renewals have what they need.
func (m *certManager) setUp() bool {
	_, credentialsErr := m.loadCredentials()
	_, accountErr := m.loadAccount()
	return credentialsErr == nil && accountErr == nil
}

// testCredentials creates and deletes a TXT record. Otherwise a typing error
// would go unnoticed until the next renewal, weeks later.
func (m *certManager) testCredentials(ctx context.Context, credentials certCredentials) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// AliDNS refuses duplicates, so a record left by an interrupted test must
	// not have the same value.
	value := rand.Text()
	provider, _, err := m.newProvider(credentials)
	if err == nil {
		err = provider.Present(ctx, m.domain, "test", value)
	}
	if err == nil {
		err = provider.CleanUp(ctx, m.domain, "test", value)
	}
	if err != nil {
		return errors.New(credentials.redact(err.Error()))
	}
	return nil
}

// register creates the ACME account after agree accepted the terms. It keeps
// an existing account, and finishes one that lego left unregistered.
func (m *certManager) register(ctx context.Context, agree func(termsURL string) error) error {
	user, err := m.loadAccount()
	if err == nil && user.registered() {
		return nil
	}
	existing := err == nil
	if errors.Is(err, errCertNotSetUp) {
		var key *ecdsa.PrivateKey
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		user = &acmeUser{ID: acmeAccountID, KeyType: certcrypto.EC256, Server: m.directory, key: key}
	}
	if err != nil {
		return err
	}
	client, err := m.acmeClient(user)
	if err != nil {
		return err
	}
	if existing {
		user.Registration, err = client.Registration.ResolveAccountByKey(ctx)
		if err == nil {
			return m.saveAccount(user)
		}
		if !strings.Contains(err.Error(), "accountDoesNotExist") {
			return fmt.Errorf("look up the ACME account: %w", err)
		}
	}
	if err := agree(client.GetServerMetadata().TermsOfService); err != nil {
		return err
	}
	user.Registration, err = client.Registration.Register(ctx, registration.RegisterOptions{TermsOfServiceAgreed: true})
	if err != nil {
		return fmt.Errorf("register with the certificate authority: %w", err)
	}
	if err := privateDirectory(m.stateDir); err != nil {
		return err
	}
	_, keyFile := m.accountFiles()
	if err := os.MkdirAll(filepath.Dir(keyFile), 0o700); err != nil {
		return err
	}
	if err := writeFileAtomic(keyFile, certcrypto.PEMEncode(user.key)); err != nil {
		return err
	}
	return m.saveAccount(user)
}

func (m *certManager) stateFile(extension string) string {
	return filepath.Join(m.stateDir, "certificates", m.domain+extension)
}

func (m *certManager) options(certFile, keyFile string) tlsOptions {
	return tlsOptions{enabled: true, certFile: certFile, keyFile: keyFile, serverName: m.domain}
}

// current returns the deployed certificate, or nil if it is missing, expired
// or does not match the domain and key.
func (m *certManager) current() *x509.Certificate {
	pair, err := loadServerCertificate(m.options(m.certFile, m.keyFile), m.now())
	if err != nil {
		return nil
	}
	return pair.Leaf
}

// check renews the certificate if it is due, or always when force is set, and
// reports whether a certificate was deployed. The deployed files change only
// after the new pair was validated.
func (m *certManager) check(ctx context.Context, force bool) (deployed bool, err error) {
	credentials, err := m.loadCredentials()
	var user *acmeUser
	if err == nil {
		user, err = m.loadAccount()
	}
	defer func() {
		if cause := recover(); cause != nil { // never let a library bug stop playback
			deployed, err = false, fmt.Errorf("certificate renewal panicked: %v", cause)
		}
		if err != nil && !errors.Is(err, errCertNotSetUp) && !errors.Is(err, errCertBusy) {
			err = errors.New(credentials.redact(err.Error()))
		}
		m.record(deployed, err)
	}()
	if err != nil {
		return false, err
	}
	if err := privateDirectory(m.stateDir); err != nil {
		return false, err
	}
	unlock, err := lockFile(filepath.Join(m.stateDir, "renew.lock"))
	if err != nil {
		return false, err
	}
	defer unlock()

	leaf := m.current()
	// Finish a deployment that was interrupted earlier, by us or by the script.
	stored, storedErr := loadServerCertificate(m.options(m.stateFile(".crt"), m.stateFile(".key")), m.now())
	if storedErr == nil && (leaf == nil || stored.Leaf.NotAfter.After(leaf.NotAfter)) {
		if err := m.deploy(); err != nil {
			return false, err
		}
		leaf, deployed = stored.Leaf, true
	}
	ctx, cancel := context.WithTimeout(ctx, certIssueTimeout)
	defer cancel()
	if leaf != nil && !force && !m.nearExpiry(leaf) {
		client, err := m.acmeClient(user)
		if err != nil {
			return deployed, err
		}
		// The authority can ask for an early renewal, for example before it
		// revokes certificates. Not every authority offers this.
		info, err := client.Certificate.GetRenewalInfo(ctx, leaf)
		if err != nil || info.ShouldRenewAt(m.now(), 0) == nil {
			return deployed, nil
		}
		log.Print("certificate: the certificate authority asks for an early renewal")
	}
	if err := m.issue(ctx, user, credentials); err != nil {
		return deployed, err
	}
	if err := m.deploy(); err != nil {
		return deployed, err
	}
	return true, nil
}

// nearExpiry is true in the last third of the lifetime, 30 days for the usual
// 90-day certificate.
func (m *certManager) nearExpiry(leaf *x509.Certificate) bool {
	return leaf.NotAfter.Sub(m.now()) < leaf.NotAfter.Sub(leaf.NotBefore)/3
}

func (m *certManager) issue(ctx context.Context, user *acmeUser, credentials certCredentials) error {
	client, err := m.acmeClient(user)
	if err != nil {
		return err
	}
	if !user.registered() {
		user.Registration, err = client.Registration.ResolveAccountByKey(ctx)
		if err != nil {
			return fmt.Errorf("look up the ACME account: %w", err)
		}
		if err := m.saveAccount(user); err != nil {
			return err
		}
		if client, err = m.acmeClient(user); err != nil {
			return err
		}
	}
	provider, options, err := m.newProvider(credentials)
	if err != nil {
		return err
	}
	if err := client.Challenge.SetDNS01Provider(provider, options...); err != nil {
		return err
	}
	resource, err := client.Certificate.Obtain(ctx, certificate.ObtainRequest{
		Domains: []string{m.domain}, KeyType: certcrypto.EC256, Bundle: true,
	})
	if err != nil {
		return fmt.Errorf("issue certificate: %w", err)
	}
	resource.ID = m.domain
	description, err := json.MarshalIndent(resource, "", "\t")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.stateFile("")), 0o700); err != nil {
		return err
	}
	for _, file := range []struct {
		extension string
		body      []byte
	}{{".key", resource.PrivateKey}, {".crt", resource.Certificate}, {".json", description}} {
		if err := writeFileAtomic(m.stateFile(file.extension), file.body); err != nil {
			return err
		}
	}
	return nil
}

// deploy copies the stored pair to the paths the relay serves from. The relay
// keeps its previous pair until both new files match.
func (m *certManager) deploy() error {
	if _, err := loadServerCertificate(m.options(m.stateFile(".crt"), m.stateFile(".key")), m.now()); err != nil {
		return fmt.Errorf("the new certificate was rejected; the deployed one was not changed: %w", err)
	}
	chain, err := os.ReadFile(m.stateFile(".crt"))
	if err != nil {
		return err
	}
	key, err := os.ReadFile(m.stateFile(".key"))
	if err != nil {
		return err
	}
	for _, dir := range []string{filepath.Dir(m.keyFile), filepath.Dir(m.certFile)} {
		if err := privateDirectory(dir); err != nil {
			return err
		}
	}
	if err := writeFileAtomic(m.keyFile, key); err != nil {
		return err
	}
	return writeCertificate(m.certFile, chain)
}

// writeCertificate replaces a chain, which is public: programs that could
// read the old file can read the new one.
func writeCertificate(path string, chain []byte) error {
	info, statErr := os.Stat(path)
	if err := writeFileAtomic(path, chain); err != nil || statErr != nil {
		return err
	}
	return os.Chmod(path, 0o600|info.Mode().Perm()&0o044)
}

func (m *certManager) record(deployed bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.lastCheck = m.now()
	m.status.setUp = !errors.Is(err, errCertNotSetUp)
	m.status.lastError = ""
	if err != nil {
		m.status.lastError = err.Error()
	}
	if deployed {
		m.status.lastRenewal = m.now()
	}
}

// loop checks twice a day until ctx ends. Failures are only logged: playback
// continues with the current certificate.
func (m *certManager) loop(ctx context.Context) {
	delay := time.Minute + mathrand.N(2*time.Minute)
	if m.current() == nil {
		delay = 0 // nothing can be played until there is a certificate
	}
	warned := false
	quickRetries := 3 // together below the limit of 5 failed validations per hour
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		deployed, err := m.check(ctx, false)
		if ctx.Err() != nil {
			return
		}
		leaf := m.current()
		expiry := "no valid certificate"
		if leaf != nil {
			expiry = "expires " + leaf.NotAfter.UTC().Format(time.RFC3339)
		}
		switch {
		case errors.Is(err, errCertNotSetUp):
			// Others may renew it by script, so stay quiet until it matters.
			if !warned || leaf == nil || m.nearExpiry(leaf) {
				log.Printf("certificate: %v (%s)", err, expiry)
			}
			warned = true
		case errors.Is(err, errCertBusy):
		case err != nil:
			log.Printf("certificate: renewal failed, playback continues with the current one (%s): %v", expiry, err)
		case deployed:
			log.Printf("certificate: renewed (%s)", expiry)
		}
		delay = m.nextDelay(leaf, err)
		if leaf == nil && delay == certUrgentRetry && quickRetries > 0 {
			// After a power cut the network often comes up later than we do.
			quickRetries--
			delay = 5 * time.Minute
		}
	}
}

func (m *certManager) nextDelay(leaf *x509.Certificate, err error) time.Duration {
	if err != nil && !errors.Is(err, errCertNotSetUp) && (leaf == nil || leaf.NotAfter.Sub(m.now()) < certUrgentWindow) {
		return certUrgentRetry
	}
	return certCheckInterval + mathrand.N(time.Hour) - 30*time.Minute
}

// stats is the "certificate" part of /stats.
func (m *certManager) stats() map[string]any {
	m.mu.Lock()
	status := m.status
	m.mu.Unlock()
	result := map[string]any{}
	if leaf := m.current(); leaf != nil {
		result["expires"] = leaf.NotAfter.UTC().Format(time.RFC3339)
	} else {
		result["expires"] = "no valid certificate"
	}
	if !status.lastCheck.IsZero() {
		result["last_check"] = status.lastCheck.UTC().Format(time.RFC3339)
		result["auto_renew"] = status.setUp
	}
	if !status.lastRenewal.IsZero() {
		result["last_renewal"] = status.lastRenewal.UTC().Format(time.RFC3339)
	}
	if status.lastError != "" {
		result["last_error"] = status.lastError
	}
	return result
}

// privateDirectory creates a directory that only its owner and the system can
// read. The permissions of an existing directory are left alone.
func privateDirectory(path string) error {
	if _, err := os.Stat(path); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	return restrictDirectory(path)
}

// writeFileAtomic replaces path with a private file. Readers see the old or
// the new content, never a part.
func writeFileAtomic(path string, body []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	_, err = temporary.Write(body)
	if err == nil {
		err = temporary.Chmod(0o600)
	}
	if err == nil {
		err = keepOwner(path, temporary.Name())
	}
	if err == nil {
		err = temporary.Sync()
	}
	if err := errors.Join(err, temporary.Close()); err != nil {
		return err
	}
	return renameRetry(temporary.Name(), path)
}

// renameRetry waits out Windows sharing violations: the relay and virus
// scanners open these files for moments.
func renameRetry(from, to string) error {
	var err error
	for range 10 {
		if err = os.Rename(from, to); err == nil || errors.Is(err, fs.ErrNotExist) {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return err
}

// describe prints what "cert status" shows. It makes no network requests.
func (m *certManager) describe(out io.Writer) error {
	leaf := m.current()
	if leaf == nil {
		fmt.Fprintf(out, "%s: no valid certificate\n", m.domain)
	} else {
		fmt.Fprintf(out, "%s: valid until %s (%d days), issued by %s\n", m.domain,
			leaf.NotAfter.UTC().Format(time.RFC3339), int(leaf.NotAfter.Sub(m.now()).Hours()/24), leaf.Issuer.CommonName)
	}
	_, err := m.loadCredentials()
	if err == nil {
		_, err = m.loadAccount()
	}
	switch {
	case errors.Is(err, errCertNotSetUp):
		fmt.Fprintln(out, err)
	case err != nil:
		return err
	case m.renewalOff:
		fmt.Fprintln(out, "tls.auto_renew is false in config.json; the relay does not renew this certificate")
	default:
		fmt.Fprintln(out, "automatic renewal is set up; the running relay checks twice a day")
	}
	return nil
}
