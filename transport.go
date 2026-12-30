package main

import (
	"crypto/tls"
	"net/http"
	"strings"
)

// TVB's current key endpoint has a TLS 1.2 backend that only accepts the
// static-RSA AES128-CBC suite. Keep that compatibility exception confined to
// its exact HTTPS origin and resource; API, playlists, segments, redirects,
// and other resources continue to use the primary transport's TLS defaults.
type tvbTransport struct {
	primary *http.Transport
	key     *http.Transport
}

func newTVBTransport(primary *http.Transport) *tvbTransport {
	key := primary.Clone()
	if key.TLSClientConfig == nil {
		key.TLSClientConfig = &tls.Config{}
	} else {
		key.TLSClientConfig = key.TLSClientConfig.Clone()
	}
	if key.TLSClientConfig.MinVersion < tls.VersionTLS12 {
		key.TLSClientConfig.MinVersion = tls.VersionTLS12
	}
	key.TLSClientConfig.InsecureSkipVerify = false
	// TLS 1.3 remains enabled. These suites configure TLS 1.2 only.
	key.TLSClientConfig.CipherSuites = []uint16{
		tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
		tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
		tls.TLS_RSA_WITH_AES_128_CBC_SHA,
	}
	return &tvbTransport{primary: primary, key: key}
}

func (t *tvbTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	u := request.URL
	if u != nil && u.Scheme == "https" && u.User == nil &&
		strings.EqualFold(u.Hostname(), "ads.cdn.tvb.com") &&
		(u.Port() == "" || u.Port() == "443") &&
		u.EscapedPath() == "/newskeys/live.key" {
		return t.key.RoundTrip(request)
	}
	return t.primary.RoundTrip(request)
}

func (t *tvbTransport) CloseIdleConnections() {
	t.primary.CloseIdleConnections()
	t.key.CloseIdleConnections()
}
