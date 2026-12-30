package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type tlsTestAuthority struct {
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
	roots       *x509.CertPool
}

func newTLSTestAuthority(t *testing.T) *tlsTestAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Ephemeral TLS test CA"},
		NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(certificate)
	return &tlsTestAuthority{certificate: certificate, key: key, roots: roots}
}

func tlsTestPaths(t *testing.T) tlsOptions {
	t.Helper()
	directory := t.TempDir()
	return tlsOptions{enabled: true, certFile: filepath.Join(directory, "chain.pem"), keyFile: filepath.Join(directory, "key.pem"), serverName: "stream.example.test"}
}

func (authority *tlsTestAuthority) writePair(t *testing.T, options tlsOptions, hostname string, notBefore, notAfter time.Time, serial int64) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: hostname},
		NotBefore: notBefore, NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip := net.ParseIP(hostname); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{hostname}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, authority.certificate, &key.PublicKey, authority.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	certificatePEM = append(certificatePEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authority.certificate.Raw})...)
	if err := os.WriteFile(options.certFile, certificatePEM, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(options.keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestServerCertificateValidatesHostnameDatesAndKeyPair(t *testing.T) {
	authority := newTLSTestAuthority(t)
	now := time.Now().Truncate(time.Second)
	for _, test := range []struct {
		name, hostname string
		before, after  time.Time
		valid          bool
	}{
		{"valid", "stream.example.test", now.Add(-time.Hour), now.Add(time.Hour), true},
		{"wrong hostname", "other.example.test", now.Add(-time.Hour), now.Add(time.Hour), false},
		{"future", "stream.example.test", now.Add(time.Hour), now.Add(2 * time.Hour), false},
		{"expired", "stream.example.test", now.Add(-2 * time.Hour), now.Add(-time.Hour), false},
		{"expiry boundary", "stream.example.test", now.Add(-time.Hour), now, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			options := tlsTestPaths(t)
			authority.writePair(t, options, test.hostname, test.before, test.after, 2)
			pair, err := loadServerCertificate(options, now)
			if (err == nil) != test.valid {
				t.Fatalf("certificate validity=%v, want %v: %v", err == nil, test.valid, err)
			}
			if test.valid {
				if pair.Leaf == nil || len(pair.Certificate) != 2 {
					t.Fatal("valid leaf/chain was not preserved")
				}
				if _, err := pair.Leaf.Verify(x509.VerifyOptions{Roots: authority.roots, DNSName: options.serverName, CurrentTime: now}); err != nil {
					t.Fatalf("test certificate is not trusted: %v", err)
				}
			}
		})
	}
	t.Run("mismatched key", func(t *testing.T) {
		options, other := tlsTestPaths(t), tlsTestPaths(t)
		authority.writePair(t, options, options.serverName, now.Add(-time.Hour), now.Add(time.Hour), 3)
		authority.writePair(t, other, other.serverName, now.Add(-time.Hour), now.Add(time.Hour), 4)
		options.keyFile = other.keyFile
		if _, err := loadServerCertificate(options, now); err == nil {
			t.Fatal("certificate accepted with a different private key")
		}
	})
	t.Run("missing files", func(t *testing.T) {
		if _, err := newServerTLS(tlsTestPaths(t)); err == nil {
			t.Fatal("missing certificate/key did not stop HTTPS startup")
		}
	})
}

func TestCertificateReloadKeepsValidPairAndRejectsExpiredPair(t *testing.T) {
	authority, options := newTLSTestAuthority(t), tlsTestPaths(t)
	now := time.Now()
	authority.writePair(t, options, options.serverName, now.Add(-time.Hour), now.Add(time.Hour), 10)
	pair, err := loadServerCertificate(options, now)
	if err != nil {
		t.Fatal(err)
	}
	loader := &certificateLoader{options: options, certificate: pair, checked: now}
	hello := &tls.ClientHelloInfo{ServerName: options.serverName}
	if _, err := loader.getCertificate(&tls.ClientHelloInfo{ServerName: "unexpected.example.test"}); err == nil {
		t.Fatal("unexpected SNI hostname accepted")
	}
	if _, err := loader.getCertificate(&tls.ClientHelloInfo{ServerName: "STREAM.EXAMPLE.TEST."}); err != nil {
		t.Fatalf("equivalent DNS spelling rejected: %v", err)
	}
	authority.writePair(t, options, options.serverName, now.Add(-time.Hour), now.Add(2*time.Hour), 11)
	loader.checked = now.Add(-time.Minute)
	renewed, err := loader.getCertificate(hello)
	if err != nil || renewed.Leaf.SerialNumber.Int64() != 11 {
		t.Fatalf("renewed certificate was not loaded: %v", err)
	}
	if err := os.WriteFile(options.keyFile, []byte("incomplete renewal"), 0600); err != nil {
		t.Fatal(err)
	}
	loader.checked = now.Add(-time.Minute)
	kept, err := loader.getCertificate(hello)
	if err != nil || kept != renewed {
		t.Fatalf("incomplete renewal replaced the previous valid pair: %v", err)
	}
	// Advance the cached leaf's validity to exercise expiry without sleeping.
	loader.certificate.Leaf.NotAfter = now.Add(-time.Second)
	loader.checked = now.Add(-time.Minute)
	if _, err := loader.getCertificate(hello); err == nil {
		t.Fatal("expired cached certificate was served after renewal failure")
	}
}

func TestServerTLSVerifiedHTTPSAndProtocolFloor(t *testing.T) {
	authority, options := newTLSTestAuthority(t), tlsTestPaths(t)
	now := time.Now()
	authority.writePair(t, options, options.serverName, now.Add(-time.Hour), now.Add(time.Hour), 20)
	configuration, err := newServerTLS(options)
	if err != nil {
		t.Fatal(err)
	}
	if configuration.MinVersion < tls.VersionTLS12 {
		t.Fatal("server permits obsolete TLS versions")
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.TLS.Version < tls.VersionTLS12 {
			t.Error("request did not use modern TLS")
		}
		io.WriteString(w, "ok")
	}))
	server.TLS = configuration
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: authority.roots, ServerName: options.serverName, MinVersion: tls.VersionTLS12}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Get(server.URL + "/healthz")
	if err != nil {
		t.Fatalf("verified HTTPS request failed: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || string(body) != "ok" || response.TLS.PeerCertificates[0].SerialNumber.Int64() != 20 {
		t.Fatalf("unexpected HTTPS response: status=%d body=%q err=%v", response.StatusCode, body, err)
	}
	oldTLS := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: authority.roots, ServerName: options.serverName, MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11}}
	defer oldTLS.CloseIdleConnections()
	if response, err := (&http.Client{Transport: oldTLS, Timeout: 5 * time.Second}).Get(server.URL); err == nil {
		response.Body.Close()
		t.Fatal("obsolete TLS handshake succeeded")
	}
	if disabled, err := newServerTLS(tlsOptions{}); err != nil || disabled != nil {
		t.Fatalf("explicitly disabled TLS should not load files: %v", err)
	}
}

func TestTLSCheckRunsWithoutUserDatabase(t *testing.T) {
	authority, options := newTLSTestAuthority(t), tlsTestPaths(t)
	now := time.Now()
	authority.writePair(t, options, options.serverName, now.Add(-time.Hour), now.Add(time.Hour), 30)
	args := []string{"-cert", options.certFile, "-key", options.keyFile, "-server-name", strings.ToUpper(options.serverName) + "."}
	var output bytes.Buffer
	if err := runTLSCheck(args, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), options.serverName) || !strings.Contains(output.String(), "expires") || strings.Contains(output.String(), "PRIVATE KEY") {
		t.Fatalf("unexpected certificate check output: %q", output.String())
	}
	if err := run(append([]string{"tls-check"}, args...)); err != nil {
		t.Fatalf("tls-check dispatch required unrelated server setup: %v", err)
	}
	for _, badArgs := range [][]string{
		nil,
		{"-cert", options.certFile, "-key", options.keyFile},
		{"-cert", options.certFile, "-key", options.keyFile, "-server-name", "https://stream.example.test"},
		{"-cert", options.certFile, "-key", options.keyFile, "-server-name", "wrong.example.test"},
		append(append([]string{}, args...), "unexpected"),
	} {
		output.Reset()
		if err := runTLSCheck(badArgs, &output); err == nil {
			t.Fatalf("invalid tls-check command accepted: %v", badArgs)
		}
	}
}
