package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestProbeCurrentHLSRoutesFetchKeysInitAndSegments(t *testing.T) {
	var mu sync.Mutex
	calls := make(map[string]int)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		mu.Lock()
		calls[request.URL.Path]++
		mu.Unlock()
		switch request.URL.Path {
		case "/master.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio\",NAME=\"main\",DEFAULT=YES,URI=\"audio.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720,AUDIO=\"audio\"\nvideo.m3u8\n")
		case "/video.m3u8", "/audio.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:8\n#EXT-X-PROGRAM-DATE-TIME:2026-10-24T10:00:00Z\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n#EXT-X-MAP:URI=\"init.mp4\"\n")
			for i := 1; i <= 5; i++ {
				fmt.Fprintf(w, "#EXTINF:8,\nsegment%d.m4s\n", i)
			}
		case "/key.bin":
			fmt.Fprint(w, "0123456789abcdef")
		case "/init.mp4":
			fmt.Fprint(w, "fixture initialization bytes")
		case "/segment4.m4s", "/segment5.m4s":
			fmt.Fprint(w, "fixture segment bytes")
		default:
			t.Errorf("unexpected probe request: %s", request.URL.Path)
			http.NotFound(w, request)
		}
	}))
	defer upstream.Close()
	r, _ := serverTestRelay(t, upstream, nil, serverTestConfig())
	var output bytes.Buffer
	if err := r.probe(r.ctx, 2, &output); err != nil {
		t.Fatalf("probe with generated /hls/ assets failed: %v\n%s", err, output.String())
	}
	for _, fragment := range []string{"resolution=1280x720", "Key/init resource: OK (16 bytes)", "Segment 1/2:", "Segment 2/2:", "Sample: 16.0s media"} {
		if !strings.Contains(output.String(), fragment) {
			t.Errorf("probe omitted %q: %s", fragment, output.String())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, path := range []string{"/master.m3u8", "/video.m3u8", "/audio.m3u8", "/key.bin", "/init.mp4", "/segment4.m4s", "/segment5.m4s"} {
		if calls[path] != 1 {
			t.Errorf("%s fetched %d times; want one fetch", path, calls[path])
		}
	}
}

func TestProbeAssetTargetSupportsLegacyAndCurrentRoutes(t *testing.T) {
	r := &relay{}
	target, err := url.Parse("https://cdn.example.test/video/segment.ts?token=fixture")
	if err != nil {
		t.Fatal(err)
	}
	canonical := r.assetURL(target)
	if !strings.HasPrefix(canonical, "/hls/asset?") {
		t.Fatalf("unexpected canonical route: %s", canonical)
	}
	for _, local := range []string{canonical, strings.TrimPrefix(canonical, "/hls")} {
		got, err := r.probeAssetTarget(local)
		if err != nil || got.String() != target.String() {
			t.Errorf("accepted asset route failed: target=%v err=%v", got, err)
		}
	}
	u, _ := url.Parse(canonical)
	for _, local := range []string{
		"/assets?" + u.RawQuery,
		"/hls/assets?" + u.RawQuery,
		"/hls/playlist/0.m3u8?" + u.RawQuery,
		"https://other.example.test" + canonical,
		"//other.example.test" + canonical,
		canonical + "#fragment",
		"/asset?u=unsigned&sig=missing",
		"/hls/asset?u=unsigned&sig=missing",
		"data:application/octet-stream,bytes",
		"%invalid",
	} {
		if _, err := r.probeAssetTarget(local); err == nil {
			t.Errorf("unsupported or unsigned asset accepted: %s", local)
		}
	}
}
