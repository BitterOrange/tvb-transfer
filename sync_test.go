package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func syncTestPlaylist(start time.Time, count int, withPDT bool) string {
	var out strings.Builder
	fmt.Fprint(&out, "#EXTM3U\n#EXT-X-TARGETDURATION:8\n#EXT-X-MEDIA-SEQUENCE:100\n")
	if withPDT {
		fmt.Fprintf(&out, "#EXT-X-PROGRAM-DATE-TIME:%s\n", start.Format(time.RFC3339Nano))
	}
	for i := 0; i < count; i++ {
		fmt.Fprintf(&out, "#EXTINF:8,\nsegment%d.ts\n", i)
	}
	return out.String()
}

func syncTestOffset(t *testing.T, body string) time.Duration {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "#EXT-X-START:") {
			attrs := hlsAttributes(strings.TrimPrefix(line, "#EXT-X-START:"))
			if attrs["PRECISE"] != "YES" {
				t.Fatalf("start hint was not precise: %s", line)
			}
			seconds, err := strconv.ParseFloat(attrs["TIME-OFFSET"], 64)
			if err != nil {
				t.Fatal(err)
			}
			return time.Duration(seconds * float64(time.Second))
		}
	}
	t.Fatalf("missing start hint: %s", body)
	return 0
}

func stripSyncStart(body string) string {
	var out strings.Builder
	for _, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		if !strings.HasPrefix(line, "#EXT-X-START:") {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func TestPlaylistClockExtrapolatesDatesAndHandlesDiscontinuity(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC()
	body := syncTestPlaylist(start, 2, true)
	clock, ok := playlistClock([]byte(body))
	if !ok || len(clock.segments) != 2 || !clock.segments[1].start.Equal(start.Add(8*time.Second)) || clock.segments[1].offset != 8*time.Second || !clock.end.Equal(start.Add(16*time.Second)) {
		t.Fatalf("invalid extrapolated clock: %+v ok=%v", clock, ok)
	}
	broken := body + "#EXT-X-DISCONTINUITY\n#EXTINF:8,\nnext.ts\n"
	if _, ok := playlistClock([]byte(broken)); ok {
		t.Fatal("discontinuity without fresh PDT was accepted")
	}
	reanchored := body + "#EXT-X-DISCONTINUITY\n#EXT-X-PROGRAM-DATE-TIME:" + start.Add(24*time.Second).Format(time.RFC3339Nano) + "\n#EXTINF:8,\nnext.ts\n"
	clock, ok = playlistClock([]byte(reanchored))
	if !ok || !clock.segments[2].start.Equal(start.Add(24*time.Second)) || clock.segments[2].offset != 16*time.Second {
		t.Fatalf("fresh discontinuity anchor lost: %+v ok=%v", clock, ok)
	}
}

func TestPlaylistClockRejectsMissingOrNonLiveTiming(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC()
	valid := syncTestPlaylist(start, 5, true)
	for _, body := range []string{
		syncTestPlaylist(start, 5, false), valid + "#EXT-X-ENDLIST\n",
		strings.Replace(valid, "#EXTM3U", "#EXTM3U\n#EXT-X-PLAYLIST-TYPE:VOD", 1),
		strings.Replace(valid, start.Format(time.RFC3339Nano), "invalid", 1),
		strings.Replace(valid, "#EXTINF:8,", "#EXTINF:0,", 1),
		strings.ReplaceAll(valid, "#EXT-X-TARGETDURATION:8\n", ""),
		"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nmedia.m3u8\n",
	} {
		if _, ok := playlistClock([]byte(body)); ok {
			t.Errorf("unsafe or non-live clock was accepted: %s", body)
		}
	}
}

func TestPreciseStartUsesDatesWithoutChangingTimeline(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC()
	body := "#EXTM3U\n#EXT-X-START:TIME-OFFSET=-7,PRECISE=NO\n#EXT-X-TARGETDURATION:8\n#EXT-X-MEDIA-SEQUENCE:42\n#EXT-X-KEY:METHOD=AES-128,URI=\"key\",IV=0x42\n#EXT-X-PROGRAM-DATE-TIME:" + start.Format(time.RFC3339Nano) + "\n#EXTINF:8,\none.ts\n#EXT-X-DISCONTINUITY\n#EXT-X-PROGRAM-DATE-TIME:" + start.Add(20*time.Second).Format(time.RFC3339Nano) + "\n#EXTINF:8,\ntwo.ts\n"
	result := string(preciseStart([]byte(body), start.Add(22500*time.Millisecond)))
	if offset := syncTestOffset(t, result); offset != 10500*time.Millisecond {
		t.Fatalf("offset=%s; want 10.5s of media despite the wall-clock gap", offset)
	}
	if strings.Count(result, "#EXT-X-START:") != 1 || stripSyncStart(result) != stripSyncStart(body) {
		t.Fatalf("precise start changed keys or timeline: %s", result)
	}
	for _, anchor := range []time.Time{time.Time{}, start.Add(-time.Second), start.Add(28 * time.Second)} {
		if got := string(preciseStart([]byte(body), anchor)); got != body {
			t.Errorf("unavailable anchor %s was independently clamped", anchor)
		}
	}
}

func TestStartReferencesUsesLinkedDefaultAudio(t *testing.T) {
	master := "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"unused\",DEFAULT=YES,URI=\"wrong.m3u8\"\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"chosen\",DEFAULT=NO,URI=\"other.m3u8\"\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"chosen\",DEFAULT=YES,URI=\"audio.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=1920x1080,AUDIO=\"chosen\"\nvideo.m3u8\n"
	base, _ := url.Parse("https://cdn.example/path/master.m3u8")
	refs, ok := startReferences([]byte(master), base)
	if !ok || len(refs) != 2 || refs[0].String() != "https://cdn.example/path/video.m3u8" || refs[1].String() != "https://cdn.example/path/audio.m3u8" {
		t.Fatalf("wrong clock references: %v ok=%v", refs, ok)
	}
}

func TestStartAnchorRequiresCommonWindow(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/video.m3u8":
			fmt.Fprint(w, syncTestPlaylist(start, 12, true))
		case "/audio.m3u8":
			fmt.Fprint(w, syncTestPlaylist(start.Add(80*time.Second), 12, true))
		default:
			http.NotFound(w, request)
		}
	}))
	defer upstream.Close()
	r, _ := serverTestRelay(t, upstream, nil, serverTestConfig())
	base, _ := url.Parse(upstream.URL + "/master.m3u8")
	master := []byte("#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio\",DEFAULT=YES,URI=\"audio.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=2000000,AUDIO=\"audio\"\nvideo.m3u8\n")
	if anchor := r.startAnchor(r.ctx, master, base); !anchor.IsZero() {
		t.Fatalf("anchor %s is outside audio window; must fall back for all renditions", anchor)
	}
	r.cfg.delay = time.Second
	if anchor := r.startAnchor(r.ctx, []byte(syncTestPlaylist(start, 20, true)), base); !anchor.Equal(start.Add(136 * time.Second)) {
		t.Fatalf("anchor %s did not reserve three target durations", anchor)
	}
}

func TestStartQueryValidationAndRoundTrip(t *testing.T) {
	anchor := time.Date(2026, 10, 24, 6, 0, 0, 123000000, time.UTC)
	path, err := url.Parse(playlistStartPath([]int{1, 2}, anchor))
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseStartQuery(path.Query())
	if err != nil || !got.Equal(anchor) || path.Path != "/hls/playlist/1/2.m3u8" {
		t.Fatalf("anchor route did not round trip: %s got=%s err=%v", path, got, err)
	}
	for _, query := range []url.Values{{"start": {""}}, {"start": {"0"}}, {"start": {"-1"}}, {"start": {"abc"}}, {"start": {"253402300800000"}}, {"start": {"12345678901234567"}}, {"start": {"1", "2"}}} {
		if _, err := parseStartQuery(query); err == nil {
			t.Errorf("invalid start accepted: %v", query)
		}
	}
	if got, err := parseStartQuery(url.Values{}); err != nil || !got.IsZero() {
		t.Fatalf("missing start should preserve HLS behavior: %s %v", got, err)
	}
}
