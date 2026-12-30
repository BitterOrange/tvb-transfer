package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTVBTransportScopesLegacyTLSExactly(t *testing.T) {
	primary := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("primary transport selected")
	}}
	transport := newTVBTransport(primary)
	defer transport.CloseIdleConnections()
	transport.key.DialContext = func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("key transport selected")
	}
	for _, tc := range []struct {
		url string
		key bool
	}{
		{"https://ads.cdn.tvb.com/newskeys/live.key", true},
		{"https://ads.cdn.tvb.com:443/newskeys/live.key", true},
		{"https://ADS.CDN.TVB.COM/newskeys/live.key", true},
		{"https://ads.cdn.tvb.com/newskeys/live.key?version=1", true},
		{"http://ads.cdn.tvb.com/newskeys/live.key", false},
		{"https://ads.cdn.tvb.com:8443/newskeys/live.key", false},
		{"https://ads.cdn.tvb.com.example/newskeys/live.key", false},
		{"https://other.tvb.com/newskeys/live.key", false},
		{"https://ads.cdn.tvb.com/other.key", false},
		{"https://ads.cdn.tvb.com/newskeys/live.key/extra", false},
		{"https://ads.cdn.tvb.com/newskeys/%6cive.key", false},
		{"https://ads.cdn.tvb.com/newskeys/../newskeys/live.key", false},
		{"https://user@ads.cdn.tvb.com/newskeys/live.key", false},
	} {
		req, err := http.NewRequest(http.MethodGet, tc.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = transport.RoundTrip(req)
		want := "primary transport selected"
		if tc.key {
			want = "key transport selected"
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("route %s: %v; want %s", tc.url, err, want)
		}
	}
}

func TestTVBTransportClonesTLSSettingsWithoutWeakeningPrimary(t *testing.T) {
	roots := x509.NewCertPool()
	primary := &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: roots, MinVersion: tls.VersionTLS13,
		CipherSuites: []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
	}}
	transport := newTVBTransport(primary)
	defer transport.CloseIdleConnections()
	if transport.key.TLSClientConfig == primary.TLSClientConfig {
		t.Fatal("key transport shares mutable TLS config with primary")
	}
	if transport.key.TLSClientConfig.RootCAs != roots || transport.key.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("key transport lost trusted roots or disabled verification")
	}
	if transport.key.TLSClientConfig.MinVersion != tls.VersionTLS13 {
		t.Fatal("key transport weakened the caller's minimum TLS version")
	}
	if len(primary.TLSClientConfig.CipherSuites) != 1 || primary.TLSClientConfig.CipherSuites[0] != tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256 {
		t.Fatal("primary transport cipher settings changed")
	}
	defaults := newTVBTransport(&http.Transport{})
	defer defaults.CloseIdleConnections()
	if defaults.key.TLSClientConfig.MinVersion != tls.VersionTLS12 || defaults.key.TLSClientConfig.MaxVersion != 0 {
		t.Fatal("compatibility transport must require TLS >=1.2 and allow TLS1.3")
	}
}

func testTVBKeyCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ads.cdn.tvb.com"},
		DNSNames:  []string{"ads.cdn.tvb.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("could not trust fixture certificate")
	}
	return cert, roots
}

func TestTVBTransportLegacyKeyBackendStillVerifiesCertificates(t *testing.T) {
	cert, roots := testTVBKeyCertificate(t)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, "fixture key bytes")
	}))
	upstream.Config.ErrorLog = log.New(io.Discard, "", 0)
	upstream.TLS = &tls.Config{
		Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12,
		CipherSuites: []uint16{tls.TLS_RSA_WITH_AES_128_CBC_SHA},
	}
	upstream.StartTLS()
	defer upstream.Close()
	newPrimary := func(rootPool *x509.CertPool) *http.Transport {
		return &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: rootPool, MinVersion: tls.VersionTLS12},
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
			},
		}
	}
	primary := newPrimary(roots)
	defer primary.CloseIdleConnections()
	const endpoint = "https://ads.cdn.tvb.com/newskeys/live.key"
	response, err := (&http.Client{Transport: primary}).Get(endpoint)
	if err == nil {
		response.Body.Close()
		t.Fatal("primary defaults unexpectedly accepted the RSA-only backend")
	}
	compat := newTVBTransport(primary)
	defer compat.CloseIdleConnections()
	response, err = (&http.Client{Transport: compat}).Get(endpoint)
	if err != nil {
		t.Fatalf("verified key compatibility handshake failed: %v", err)
	}
	data, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil || string(data) != "fixture key bytes" || response.TLS.Version != tls.VersionTLS12 || response.TLS.CipherSuite != tls.TLS_RSA_WITH_AES_128_CBC_SHA {
		t.Fatalf("unexpected compatibility response: status=%d error=%v", response.StatusCode, readErr)
	}
	// Even on the same host, ordinary resources must retain modern defaults.
	response, err = (&http.Client{Transport: compat}).Get("https://ads.cdn.tvb.com/other.key")
	if err == nil {
		response.Body.Close()
		t.Fatal("legacy compatibility leaked to an unrelated path")
	}
	untrusted := newTVBTransport(newPrimary(x509.NewCertPool()))
	defer untrusted.CloseIdleConnections()
	response, err = (&http.Client{Transport: untrusted}).Get(endpoint)
	if err == nil {
		response.Body.Close()
		t.Fatal("untrusted key endpoint certificate was accepted")
	}
	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) {
		t.Fatalf("expected certificate verification failure, got %v", err)
	}
}
