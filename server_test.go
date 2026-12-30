package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func serverTestConfig() config {
	return config{timeout: 2 * time.Second, retries: 0, concurrency: 4,
		cacheBytes: 64 << 20, prefetch: 0, maxBandwidth: 3000000, delay: 30 * time.Second}
}

func serverTestRelay(t *testing.T, upstream *httptest.Server, resolver *SourceResolver, cfg config) (*relay, *httptest.Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	client := upstream.Client()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client.Jar = jar
	if resolver == nil {
		resolver = NewSourceResolver(client, "", upstream.URL+"/master.m3u8")
	} else {
		resolver.client = client
	}
	r := newRelay(ctx, client, resolver, cfg)
	server := httptest.NewServer(r)
	t.Cleanup(func() {
		cancel()
		server.Close()
	})
	return r, server
}

func serverTestRequest(t *testing.T, server *httptest.Server, method, path string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	request, err := http.NewRequest(method, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response, string(body)
}

func serverTestPlainURI(t *testing.T, playlist string) string {
	t.Helper()
	for _, line := range strings.Split(playlist, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			return line
		}
	}
	t.Fatalf("playlist has no plain resource URI: %s", playlist)
	return ""
}

func TestRelayNestedPlaylistsCookiesRedirectsAssetsAndRanges(t *testing.T) {
	var unauthorized, segmentCalls atomic.Int32
	const segment = "0123456789abcdef"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/master.m3u8" {
			http.SetCookie(w, &http.Cookie{Name: "hdntl", Value: "session-token", Path: "/"})
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio\",NAME=\"main\",DEFAULT=YES,URI=\"audio/index.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=2000000,AUDIO=\"audio\"\nvideo/redirect\n")
			return
		}
		cookie, err := request.Cookie("hdntl")
		if err != nil || cookie.Value != "session-token" {
			unauthorized.Add(1)
			http.Error(w, "missing cookie", http.StatusForbidden)
			return
		}
		switch request.URL.Path {
		case "/audio/index.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:8\n#EXTINF:8,\naudio.aac\n")
		case "/audio/audio.aac":
			fmt.Fprint(w, "audio bytes")
		case "/video/redirect":
			http.Redirect(w, request, "/edge/video/index.m3u8?token=root", http.StatusFound)
		case "/edge/video/index.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:8\n#EXT-X-KEY:METHOD=AES-128,URI=\"../keys/live.key?sig=key\"\n#EXTINF:8,\n../segments/segment.ts?sig=a%2Bb\n")
		case "/edge/keys/live.key":
			if request.URL.Query().Get("sig") != "key" {
				t.Error("key query signature was changed")
			}
			fmt.Fprint(w, "0123456789abcdef")
		case "/edge/segments/segment.ts":
			segmentCalls.Add(1)
			if request.URL.Query().Get("sig") != "a+b" {
				t.Errorf("segment query signature changed: %s", request.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "video/mp2t")
			fmt.Fprint(w, segment)
		default:
			t.Errorf("unexpected upstream URL: %s", request.URL)
			http.NotFound(w, request)
		}
	}))
	defer upstream.Close()
	// Verify this fixture requires the cookie obtained from the master.
	response, err := upstream.Client().Get(upstream.URL + "/audio/index.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatal("upstream did not enforce its session cookie")
	}
	_, server := serverTestRelay(t, upstream, nil, serverTestConfig())
	response, master := serverTestRequest(t, server, http.MethodGet, "/live.m3u8", nil)
	if response.StatusCode != http.StatusOK || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("master status=%d cache=%q body=%s", response.StatusCode, response.Header.Get("Cache-Control"), master)
	}
	mediaURI := regexp.MustCompile(`URI="([^"]+)"`).FindStringSubmatch(master)
	if len(mediaURI) != 2 || !strings.HasPrefix(mediaURI[1], "/hls/playlist/") {
		t.Fatalf("audio was not localized: %s", master)
	}
	response, audioPlaylist := serverTestRequest(t, server, http.MethodGet, mediaURI[1], nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("audio playlist: status=%d body=%s", response.StatusCode, audioPlaylist)
	}
	response, audio := serverTestRequest(t, server, http.MethodGet, serverTestPlainURI(t, audioPlaylist), nil)
	if response.StatusCode != http.StatusOK || audio != "audio bytes" {
		t.Fatalf("audio segment: status=%d body=%s", response.StatusCode, audio)
	}
	response, videoPlaylist := serverTestRequest(t, server, http.MethodGet, serverTestPlainURI(t, master), nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("video playlist: status=%d body=%s", response.StatusCode, videoPlaylist)
	}
	keyURI := regexp.MustCompile(`URI="([^"]+)"`).FindStringSubmatch(videoPlaylist)
	if len(keyURI) != 2 || !strings.HasPrefix(keyURI[1], "/hls/asset?") {
		t.Fatalf("key was not localized: %s", videoPlaylist)
	}
	response, key := serverTestRequest(t, server, http.MethodGet, keyURI[1], nil)
	if response.StatusCode != http.StatusOK || key != "0123456789abcdef" {
		t.Fatalf("key: status=%d body=%s", response.StatusCode, key)
	}
	asset := serverTestPlainURI(t, videoPlaylist)
	response, data := serverTestRequest(t, server, http.MethodGet, asset, map[string]string{"Range": "bytes=2-5"})
	if response.StatusCode != http.StatusPartialContent || data != "2345" || response.Header.Get("Content-Range") != "bytes 2-5/16" {
		t.Fatalf("range status=%d range=%q body=%q", response.StatusCode, response.Header.Get("Content-Range"), data)
	}
	response, data = serverTestRequest(t, server, http.MethodHead, asset, nil)
	if response.StatusCode != http.StatusOK || data != "" || response.ContentLength != int64(len(segment)) {
		t.Fatalf("HEAD status=%d length=%d body=%q", response.StatusCode, response.ContentLength, data)
	}
	response, data = serverTestRequest(t, server, http.MethodGet, asset, nil)
	if response.StatusCode != http.StatusOK || data != segment {
		t.Fatalf("full segment status=%d body=%q", response.StatusCode, data)
	}
	response, _ = serverTestRequest(t, server, http.MethodGet, asset, map[string]string{"Range": "bytes=99-100"})
	if response.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("invalid range status=%d", response.StatusCode)
	}
	response, data = serverTestRequest(t, server, http.MethodHead, "/live.m3u8", nil)
	if response.StatusCode != http.StatusOK || data != "" || response.ContentLength != int64(len(master)) {
		t.Fatalf("playlist HEAD status=%d length=%d body=%q", response.StatusCode, response.ContentLength, data)
	}
	if segmentCalls.Load() != 1 {
		t.Fatalf("Range/HEAD/full requests made %d downloads; want one cached full object", segmentCalls.Load())
	}
	if unauthorized.Load() != 1 {
		t.Fatalf("relay lost session cookies: upstream rejections=%d", unauthorized.Load())
	}
}

func TestRelayStableChildRouteRefreshesExpiredSource(t *testing.T) {
	var generation, apiCalls, expiredCalls atomic.Int32
	generation.Store(1)
	var upstreamURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/app/public/live/stream/C" {
			apiCalls.Add(1)
			if request.Method != http.MethodPost {
				t.Error("source resolver must POST to official stream endpoint")
			}
			json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{
				"stream_url": fmt.Sprintf("%s/token%d/master.m3u8", upstreamURL, generation.Load()),
				"protocol":   "hls", "expire_time": time.Now().Add(time.Hour).Unix(),
			}})
			return
		}
		currentPrefix := fmt.Sprintf("/token%d/", generation.Load())
		if !strings.HasPrefix(request.URL.Path, currentPrefix) {
			expiredCalls.Add(1)
			http.Error(w, "expired token", http.StatusForbidden)
			return
		}
		if strings.HasSuffix(request.URL.Path, "/master.m3u8") {
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=2000000\nvideo/index.m3u8\n")
			return
		}
		fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:8\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXTINF:8,\nsegment.ts\n", generation.Load())
	}))
	defer upstream.Close()
	upstreamURL = upstream.URL
	resolver := NewSourceResolver(upstream.Client(), upstream.URL+"/tc/live/C", "")
	r, server := serverTestRelay(t, upstream, resolver, serverTestConfig())
	response, master := serverTestRequest(t, server, http.MethodGet, "/live.m3u8", nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("initial master status=%d body=%s", response.StatusCode, master)
	}
	stableRoute := serverTestPlainURI(t, master)
	generation.Store(2)
	// Clock discovery may cache the old child before source rotation.
	expiredChild, _ := url.Parse(upstream.URL + "/token1/video/index.m3u8")
	r.fetch.invalidate(expiredChild, true)
	response, playlist := serverTestRequest(t, server, http.MethodGet, stableRoute, nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(playlist, "#EXT-X-MEDIA-SEQUENCE:2\n") {
		t.Fatalf("expired child did not refresh using stable route %s: status=%d body=%s", stableRoute, response.StatusCode, playlist)
	}
	if apiCalls.Load() != 2 || expiredCalls.Load() != 1 {
		t.Fatalf("expected one automatic refresh: API calls=%d expired calls=%d", apiCalls.Load(), expiredCalls.Load())
	}
	generation.Store(3)
	if _, err := resolver.Resolve(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	response, playlist = serverTestRequest(t, server, http.MethodGet, stableRoute, nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(playlist, "#EXT-X-MEDIA-SEQUENCE:3\n") {
		t.Fatalf("forced refresh changed child route: status=%d body=%s", response.StatusCode, playlist)
	}
}

func TestRelayRejectsForgedAssetWithoutUpstreamRequest(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, "must not be requested")
	}))
	defer upstream.Close()
	r, server := serverTestRelay(t, upstream, nil, serverTestConfig())
	target, _ := url.Parse(upstream.URL + "/authorized.ts")
	signed, _ := url.Parse(r.assetURL(target))
	query := signed.Query()
	query.Set("u", base64.RawURLEncoding.EncodeToString([]byte(upstream.URL+"/private")))
	for _, candidate := range []string{"/asset?" + query.Encode(), "/asset?u=anything&sig=00", "/asset"} {
		response, body := serverTestRequest(t, server, http.MethodGet, candidate, nil)
		if response.StatusCode != http.StatusForbidden {
			t.Errorf("forged URL status=%d body=%q", response.StatusCode, body)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("forged requests contacted upstream %d times", calls.Load())
	}
}

func TestRelayUpstreamFailuresReturnBadGateway(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"unavailable", http.StatusServiceUnavailable, "private upstream error"},
		{"invalid playlist", http.StatusOK, "<html>unexpected</html>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer upstream.Close()
			_, server := serverTestRelay(t, upstream, nil, serverTestConfig())
			response, body := serverTestRequest(t, server, http.MethodGet, "/live.m3u8", nil)
			if response.StatusCode != http.StatusBadGateway || strings.Contains(body, tc.body) {
				t.Fatalf("failure status=%d body=%q", response.StatusCode, body)
			}
		})
	}
}

func TestRelayPrefetchIsBoundedToTailSegments(t *testing.T) {
	requested := make(chan string, 32)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/master.m3u8" {
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:8\n")
			for i := 0; i < 20; i++ {
				fmt.Fprintf(w, "#EXTINF:8,\nsegment/%d.ts\n", i)
			}
			return
		}
		requested <- request.URL.Path
		fmt.Fprint(w, "segment")
	}))
	defer upstream.Close()
	cfg := serverTestConfig()
	cfg.prefetch = 2
	_, server := serverTestRelay(t, upstream, nil, cfg)
	response, body := serverTestRequest(t, server, http.MethodGet, "/live.m3u8", nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("playlist status=%d body=%s", response.StatusCode, body)
	}
	seen := make(map[string]bool)
	for i := 0; i < cfg.prefetch; i++ {
		select {
		case path := <-requested:
			seen[path] = true
		case <-time.After(3 * time.Second):
			t.Fatal("prefetch did not finish")
		}
	}
	for _, index := range []int{18, 19} {
		if !seen["/segment/"+strconv.Itoa(index)+".ts"] {
			t.Fatalf("prefetch did not select the tail: %v", seen)
		}
	}
	select {
	case extra := <-requested:
		t.Fatalf("prefetch exceeded configured limit: %s", extra)
	case <-time.After(100 * time.Millisecond):
	}
}
