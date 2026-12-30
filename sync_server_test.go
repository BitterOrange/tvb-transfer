package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func syncTestAudioPaths(master string) []string {
	var paths []string
	for _, line := range strings.Split(master, "\n") {
		if strings.HasPrefix(line, "#EXT-X-MEDIA:") {
			attrs := hlsAttributes(strings.TrimPrefix(line, "#EXT-X-MEDIA:"))
			if attrs["TYPE"] == "AUDIO" && attrs["URI"] != "" {
				paths = append(paths, attrs["URI"])
			}
		}
	}
	return paths
}

func TestRelayCommonStartAlignsRenditionsAndPreservesAssets(t *testing.T) {
	start := time.Date(2026, 10, 24, 6, 0, 0, 500000000, time.UTC)
	const master = "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio\",NAME=\"main\",DEFAULT=YES,URI=\"audio.m3u8\"\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio\",NAME=\"alternate\",DEFAULT=NO,URI=\"alternate.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=1920x1080,AUDIO=\"audio\"\nvideo.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720,AUDIO=\"audio\"\nlow.m3u8\n"
	videoBytes := bytes.Repeat([]byte{0x47, 0x51, 0x19, 0xee}, 94)
	audioBytes := bytes.Repeat([]byte{0x47, 0x31, 0x91, 0xaa}, 47)
	keyBytes := []byte("0123456789abcdef")
	var advanceAudio atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/master.m3u8":
			fmt.Fprint(w, master)
		case "/video.m3u8", "/low.m3u8":
			body := syncTestPlaylist(start, 12, true)
			body = strings.Replace(body, "#EXT-X-TARGETDURATION:8", "#EXT-X-TARGETDURATION:8\n#EXT-X-KEY:METHOD=AES-128,URI=\"live.key\",IV=0x1234", 1)
			fmt.Fprint(w, strings.ReplaceAll(body, "segment", "video-segment"))
		case "/audio.m3u8", "/alternate.m3u8":
			offset := 8 * time.Second
			if advanceAudio.Load() {
				offset += 8 * time.Second
			}
			fmt.Fprint(w, strings.ReplaceAll(syncTestPlaylist(start.Add(offset), 12, true), "segment", "audio-segment"))
		case "/live.key":
			w.Write(keyBytes)
		default:
			if strings.HasPrefix(request.URL.Path, "/video-segment") {
				w.Write(videoBytes)
			} else if strings.HasPrefix(request.URL.Path, "/audio-segment") {
				w.Write(audioBytes)
			} else {
				http.NotFound(w, request)
			}
		}
	}))
	defer upstream.Close()
	cfg := serverTestConfig()
	cfg.quality, cfg.maxBandwidth = "1080p", 0
	r, local := serverTestRelay(t, upstream, nil, cfg)
	response, localMaster := serverTestRequest(t, local, http.MethodGet, "/live.m3u8", nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(localMaster, "RESOLUTION=1920x1080") || strings.Contains(localMaster, "RESOLUTION=1280x720") {
		t.Fatalf("1080p master selection failed: status=%d body=%s", response.StatusCode, localMaster)
	}
	videoPath := serverTestPlainURI(t, localMaster)
	audioPaths := syncTestAudioPaths(localMaster)
	if len(audioPaths) != 2 {
		t.Fatalf("audio renditions lost: %s", localMaster)
	}
	var sharedAnchor time.Time
	for _, path := range append([]string{videoPath}, audioPaths...) {
		parsed, err := url.Parse(path)
		if err != nil {
			t.Fatal(err)
		}
		anchor, err := parseStartQuery(parsed.Query())
		if err != nil || anchor.IsZero() {
			t.Fatalf("child has no shared anchor: %s err=%v", path, err)
		}
		if sharedAnchor.IsZero() {
			sharedAnchor = anchor
		} else if !anchor.Equal(sharedAnchor) {
			t.Fatalf("anchors differ: %s vs %s", sharedAnchor, anchor)
		}
	}
	if !sharedAnchor.Equal(start.Add(66 * time.Second)) {
		t.Fatalf("unexpected common clock start: %s", sharedAnchor)
	}
	response, video := serverTestRequest(t, local, http.MethodGet, videoPath, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("video playlist failed: %s", video)
	}
	videoStart := start.Add(syncTestOffset(t, video))
	// Advance audio between requests. The old master URL must keep its
	// original anchor even after the rendition playlist cache expires.
	advanceAudio.Store(true)
	for _, upstreamPath := range []string{"/audio.m3u8", "/alternate.m3u8"} {
		u, _ := url.Parse(upstream.URL + upstreamPath)
		r.fetch.invalidate(u, true)
	}
	for _, audioPath := range audioPaths {
		response, audio := serverTestRequest(t, local, http.MethodGet, audioPath, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("audio playlist failed: %s", audio)
		}
		audioStart := start.Add(16 * time.Second).Add(syncTestOffset(t, audio))
		if delta := audioStart.Sub(videoStart); delta < -time.Millisecond || delta > time.Millisecond {
			t.Fatalf("audio/video starts differ by %s", delta)
		}
		response, audioAsset := serverTestRequest(t, local, http.MethodGet, serverTestPlainURI(t, audio), nil)
		if response.StatusCode != http.StatusOK || !bytes.Equal([]byte(audioAsset), audioBytes) {
			t.Fatal("audio segment bytes changed")
		}
	}
	response, videoAsset := serverTestRequest(t, local, http.MethodGet, serverTestPlainURI(t, video), nil)
	if response.StatusCode != http.StatusOK || !bytes.Equal([]byte(videoAsset), videoBytes) {
		t.Fatal("video segment bytes changed")
	}
	var keyPath string
	for _, line := range strings.Split(video, "\n") {
		if strings.HasPrefix(line, "#EXT-X-KEY:") {
			attrs := hlsAttributes(strings.TrimPrefix(line, "#EXT-X-KEY:"))
			if attrs["IV"] != "0x1234" || attrs["METHOD"] != "AES-128" {
				t.Fatal("key method or IV changed")
			}
			keyPath = attrs["URI"]
		}
	}
	response, key := serverTestRequest(t, local, http.MethodGet, keyPath, nil)
	if response.StatusCode != http.StatusOK || !bytes.Equal([]byte(key), keyBytes) {
		t.Fatal("encryption key changed")
	}
}

func TestRelaySyncFallbackAndDisabledDelay(t *testing.T) {
	for _, tc := range []struct {
		name          string
		pdt           bool
		delay         time.Duration
		upstreamStart string
	}{
		{"no PDT", false, 30 * time.Second, ""},
		{"delay disabled", true, 0, "#EXT-X-START:TIME-OFFSET=-12,PRECISE=NO\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				if request.URL.Path == "/master.m3u8" {
					fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720\nmedia.m3u8\n")
					return
				}
				body := syncTestPlaylist(time.Unix(1700000000, 0).UTC(), 12, tc.pdt)
				fmt.Fprint(w, strings.Replace(body, "#EXTM3U\n", "#EXTM3U\n"+tc.upstreamStart, 1))
			}))
			defer upstream.Close()
			cfg := serverTestConfig()
			cfg.delay = tc.delay
			_, local := serverTestRelay(t, upstream, nil, cfg)
			response, master := serverTestRequest(t, local, http.MethodGet, "/live.m3u8", nil)
			if response.StatusCode != http.StatusOK {
				t.Fatal(master)
			}
			child := serverTestPlainURI(t, master)
			if strings.Contains(child, "start=") {
				t.Fatalf("fallback child gained anchor: %s", child)
			}
			response, leaf := serverTestRequest(t, local, http.MethodGet, child, nil)
			if response.StatusCode != http.StatusOK {
				t.Fatal(leaf)
			}
			if tc.upstreamStart == "" && strings.Contains(leaf, "#EXT-X-START:") {
				t.Fatal("no-PDT fallback injected independent offset")
			}
			if tc.upstreamStart != "" && !strings.Contains(leaf, tc.upstreamStart) {
				t.Fatal("disabled delay altered upstream hint")
			}
		})
	}
}

func TestRelayRejectsInvalidStartQueryBeforeUpstream(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) { calls.Add(1); fmt.Fprint(w, "#EXTM3U\n") }))
	defer upstream.Close()
	_, local := serverTestRelay(t, upstream, nil, serverTestConfig())
	for _, path := range []string{"/live.m3u8?start=bad", "/playlist/0.m3u8?start=-1", "/live.m3u8?start=1&start=2", "/live.m3u8?start=253402300800000"} {
		response, body := serverTestRequest(t, local, http.MethodGet, path, nil)
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid query status=%d body=%s", response.StatusCode, body)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid queries made %d upstream requests", calls.Load())
	}
}
