package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAuthenticatedHLSHTTPSPlaybackGraphAndWarmCacheIsolation(t *testing.T) {
	assets := map[string]string{
		"/audio/segment.aac": "audio-0123456789!",
		"/video/segment.ts":  "video-0123456789!",
		"/keys/audio.key":    "0011223344556677",
		"/keys/video.key":    "8899aabbccddeeff",
	}
	assetCalls := make(map[string]*atomic.Int32)
	for path := range assets {
		assetCalls[path] = new(atomic.Int32)
	}
	var upstreamCalls atomic.Int32
	var leakedAuthorization atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		upstreamCalls.Add(1)
		if request.Header.Get("Authorization") != "" {
			leakedAuthorization.Store(true)
			http.Error(w, "viewer credentials reached upstream", http.StatusForbidden)
			return
		}
		if body, found := assets[request.URL.Path]; found {
			assetCalls[request.URL.Path].Add(1)
			w.Header().Set("Content-Type", "application/octet-stream")
			io.WriteString(w, body)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		switch request.URL.Path {
		case "/master.m3u8":
			io.WriteString(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio\",NAME=\"main\",DEFAULT=YES,URI=\"audio/index.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=2000000,AUDIO=\"audio\"\nvideo/index.m3u8\n")
		case "/audio/index.m3u8":
			io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:8\n#EXT-X-KEY:METHOD=AES-128,URI=\"../keys/audio.key\"\n#EXTINF:8,\nsegment.aac\n")
		case "/video/index.m3u8":
			io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:8\n#EXT-X-KEY:METHOD=AES-128,URI=\"../keys/video.key\"\n#EXTINF:8,\nsegment.ts\n")
		default:
			t.Errorf("unexpected upstream route: %s", request.URL.Path)
			http.NotFound(w, request)
		}
	}))
	defer upstream.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	upstreamClient := upstream.Client()
	resolver := NewSourceResolver(upstreamClient, "", upstream.URL+"/master.m3u8")
	relay := newRelay(ctx, upstreamClient, resolver, serverTestConfig())
	authenticator, _ := authTestAuthenticator(t)
	server := httptest.NewTLSServer(hlsEntryRedirect(authenticator.Wrap(relay)))
	defer server.Close()
	// httptest's client trusts this server certificate and still verifies it.
	trustedClient := server.Client()
	trustedClient.Timeout = 5 * time.Second
	transport, ok := trustedClient.Transport.(*http.Transport)
	if !ok || transport.TLSClientConfig == nil || transport.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("integration client must verify the HTTPS certificate")
	}
	noRedirectClient := *trustedClient
	noRedirectClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request := func(method, localURI string, authenticated bool, byteRange string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+localURI, nil)
		if err != nil {
			t.Fatal(err)
		}
		if authenticated {
			req.SetBasicAuth("alice", authTestPassword)
		}
		if byteRange != "" {
			req.Header.Set("Range", byteRange)
		}
		response, err := noRedirectClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return response, string(body)
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		req, err := http.NewRequest(method, server.URL+"/live.m3u8?next=https://attacker.invalid/&token=must-not-echo", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "host-must-not-echo.invalid"
		response, err := noRedirectClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusFound || response.Header.Get("Location") != "/hls/live.m3u8" || response.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("legacy %s did not return the fixed private redirect: status=%d location=%q", method, response.StatusCode, response.Header.Get("Location"))
		}
		if strings.Contains(string(body), "must-not-echo") || strings.Contains(string(body), "attacker.invalid") || strings.Contains(string(body), "#EXTM3U") {
			t.Fatal("legacy redirect reflected caller input or exposed a playlist")
		}
		if method == http.MethodHead && len(body) != 0 {
			t.Fatal("legacy HEAD redirect included a body")
		}
	}
	response, err := trustedClient.Get(server.URL + "/live.m3u8?token=discarded")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized || response.Request.URL.Path != "/hls/live.m3u8" || response.Request.URL.RawQuery != "" || response.TLS == nil {
		t.Fatalf("unauthenticated legacy entry did not finish at the HTTPS challenge: status=%d url=%s", response.StatusCode, response.Request.URL)
	}
	if upstreamCalls.Load() != 0 {
		t.Fatal("redirect or unauthenticated challenge contacted upstream")
	}

	attributeURI := regexp.MustCompile(`URI="([^"]+)"`)
	assertLocalPlaylist := func(body string) {
		t.Helper()
		var uris []string
		for _, match := range attributeURI.FindAllStringSubmatch(body, -1) {
			uris = append(uris, match[1])
		}
		for _, line := range strings.Split(body, "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") {
				uris = append(uris, line)
			}
		}
		if len(uris) == 0 {
			t.Fatal("playlist did not contain any playback URLs")
		}
		for _, raw := range uris {
			parsed, err := url.Parse(raw)
			if err != nil || parsed.IsAbs() || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/hls/") {
				t.Fatalf("playback URL escaped the shared authentication directory: %q", raw)
			}
		}
	}
	response, master := request(http.MethodGet, "/hls/live.m3u8", true, "")
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(master, "#EXTM3U") {
		t.Fatalf("authenticated master failed: status=%d", response.StatusCode)
	}
	assertLocalPlaylist(master)
	audioMatch := attributeURI.FindStringSubmatch(master)
	if len(audioMatch) != 2 {
		t.Fatal("master lost the separate audio rendition")
	}
	playlists := map[string]string{"/hls/live.m3u8": master}
	playbackAssets := make(map[string]string)
	for _, track := range []struct{ name, uri, segment, key string }{
		{"audio", audioMatch[1], "/audio/segment.aac", "/keys/audio.key"},
		{"video", serverTestPlainURI(t, master), "/video/segment.ts", "/keys/video.key"},
	} {
		response, body := request(http.MethodGet, track.uri, true, "")
		if response.StatusCode != http.StatusOK {
			t.Fatalf("authenticated %s playlist failed: status=%d", track.name, response.StatusCode)
		}
		assertLocalPlaylist(body)
		playlists[track.uri] = body
		keyMatch := attributeURI.FindStringSubmatch(body)
		if len(keyMatch) != 2 {
			t.Fatalf("%s playlist lost its key URL", track.name)
		}
		for _, resource := range []struct{ uri, upstreamPath string }{
			{keyMatch[1], track.key},
			{serverTestPlainURI(t, body), track.segment},
		} {
			response, data := request(http.MethodGet, resource.uri, true, "")
			if response.StatusCode != http.StatusOK || data != assets[resource.upstreamPath] {
				t.Fatalf("authenticated %s asset failed: status=%d", track.name, response.StatusCode)
			}
			playbackAssets[resource.uri] = data
		}
	}

	for uri, data := range playbackAssets {
		response, body := request(http.MethodHead, uri, true, "")
		if response.StatusCode != http.StatusOK || body != "" || response.ContentLength != int64(len(data)) {
			t.Fatalf("authenticated asset HEAD failed: status=%d length=%d", response.StatusCode, response.ContentLength)
		}
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			response, body = request(method, uri, true, "bytes=2-5")
			if response.StatusCode != http.StatusPartialContent || response.Header.Get("Content-Range") != fmt.Sprintf("bytes 2-5/%d", len(data)) {
				t.Fatalf("authenticated asset %s range failed: status=%d", method, response.StatusCode)
			}
			if (method == http.MethodGet && body != data[2:6]) || (method == http.MethodHead && body != "") {
				t.Fatalf("authenticated %s range returned the wrong body", method)
			}
		}
	}
	for uri, playlist := range playlists {
		response, body := request(http.MethodHead, uri, true, "")
		if response.StatusCode != http.StatusOK || body != "" || response.ContentLength != int64(len(playlist)) {
			t.Fatalf("authenticated playlist HEAD failed: status=%d", response.StatusCode)
		}
	}
	protected := []string{"/", "/healthz", "/stats"}
	for uri := range playlists {
		protected = append(protected, uri)
	}
	for uri := range playbackAssets {
		protected = append(protected, uri, strings.TrimPrefix(uri, "/hls"))
	}
	warmCalls := upstreamCalls.Load()
	for _, uri := range protected {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			for _, byteRange := range []string{"", "bytes=2-5"} {
				response, body := request(method, uri, false, byteRange)
				if response.StatusCode != http.StatusUnauthorized || response.Header.Get("WWW-Authenticate") != `Basic realm="TVB", charset="UTF-8"` || response.Header.Get("Cache-Control") != "no-store" {
					t.Fatalf("warm playback URL bypassed authentication for %s range=%q: status=%d", method, byteRange, response.StatusCode)
				}
				if strings.Contains(body, "#EXTM3U") || (method == http.MethodHead && body != "") {
					t.Fatal("unauthenticated response exposed playback data or HEAD content")
				}
			}
		}
	}
	if upstreamCalls.Load() != warmCalls {
		t.Fatal("unauthenticated requests reached upstream after cache warmup")
	}
	for path, count := range assetCalls {
		if count.Load() != 1 {
			t.Fatalf("asset %s fetched %d times; want one cached complete object", path, count.Load())
		}
	}
	if leakedAuthorization.Load() {
		t.Fatal("relay forwarded viewer Authorization to upstream")
	}
}
