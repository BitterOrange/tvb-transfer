package main

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"time"
)

type tlsOptions struct {
	enabled                       bool
	certFile, keyFile, serverName string
	autoRenew                     bool
	dnsResolvers                  []string
}

func validTLSHostname(name string) bool {
	if net.ParseIP(name) != nil {
		return true
	}
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}

type certificateLoader struct {
	mu          sync.Mutex
	options     tlsOptions
	certificate *tls.Certificate
	checked     time.Time
}

func loadServerCertificate(options tlsOptions, now time.Time) (*tls.Certificate, error) {
	pair, err := tls.LoadX509KeyPair(options.certFile, options.keyFile)
	if err != nil {
		return nil, fmt.Errorf("load HTTPS certificate/key pair: %w", err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("parse HTTPS certificate: %w", err)
	}
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return nil, fmt.Errorf("HTTPS certificate is expired or not yet valid")
	}
	if err := leaf.VerifyHostname(options.serverName); err != nil {
		return nil, fmt.Errorf("HTTPS certificate does not cover tls.server_name %q", options.serverName)
	}
	pair.Leaf = leaf
	return &pair, nil
}

func newServerTLS(options tlsOptions) (*tls.Config, error) {
	if !options.enabled {
		return nil, nil
	}
	pair, err := loadServerCertificate(options, time.Now())
	if err != nil {
		return nil, err
	}
	return tlsConfig(&certificateLoader{options: options, certificate: pair, checked: time.Now()}), nil
}

func tlsConfig(loader *certificateLoader) *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: loader.getCertificate,
	}
}

// Renewal may replace the PEM files at different instants. Keep the previous
// valid pair until a complete matching replacement is available, and never
// continue serving an expired certificate.
func (loader *certificateLoader) getCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	// Scanners connect to bare addresses. Refusing them hides the certificate
	// and thereby the host name. Clients never send an IP address as SNI.
	missing := hello != nil && hello.ServerName == "" && net.ParseIP(loader.options.serverName) == nil
	if missing || hello != nil && hello.ServerName != "" && !strings.EqualFold(strings.TrimSuffix(hello.ServerName, "."), loader.options.serverName) {
		return nil, fmt.Errorf("unrecognized TLS server name")
	}
	loader.mu.Lock()
	defer loader.mu.Unlock()
	now := time.Now()
	if now.Sub(loader.checked) >= 5*time.Second {
		loader.checked = now
		if pair, err := loadServerCertificate(loader.options, now); err == nil {
			loader.certificate = pair
		} else {
			log.Printf("HTTPS certificate reload failed; keeping the previous valid pair: %v", err)
		}
	}
	if loader.certificate == nil || !now.Before(loader.certificate.Leaf.NotAfter) {
		return nil, fmt.Errorf("no valid HTTPS certificate is available")
	}
	return loader.certificate, nil
}
