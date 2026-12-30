package main

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestRewritePlaylistResourcesAndTimeline(t *testing.T) {
	base, _ := url.Parse("https://cdn.example/live/channel/index.m3u8?token=parent")
	input := "#EXTM3U\r\n#EXT-X-TARGETDURATION:6\r\n#EXT-X-MEDIA-SEQUENCE:72\r\n" +
		"#EXT-X-KEY:METHOD=AES-128,URI=\"../keys/key.bin?sig=a%2Bb\",IV=0x01\r\n" +
		"#EXT-X-MAP:URI=\"//media.example/init.mp4\"\r\n" +
		"#EXTINF:6.0,\r\nseg72.ts?sig=x%2Fy\r\n#EXT-X-DISCONTINUITY\r\n" +
		"#EXTINF:6.0,\r\nhttps://other.example/seg73.ts\r\n#EXTINF:6.0,\r\n?segment=74\r\n"
	var resources []string
	out, prefetch, err := rewritePlaylist([]byte(input), base, func(u *url.URL, playlist bool) string {
		if playlist {
			t.Error("media resource classified as playlist")
		}
		resources = append(resources, u.String())
		return "/resource/" + u.Host + u.EscapedPath() + "?" + u.RawQuery
	}, 0, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"https://cdn.example/live/keys/key.bin?sig=a%2Bb",
		"https://media.example/init.mp4",
		"https://cdn.example/live/channel/seg72.ts?sig=x%2Fy",
		"https://other.example/seg73.ts",
		"https://cdn.example/live/channel/index.m3u8?segment=74",
	}
	if strings.Join(resources, "\n") != strings.Join(want, "\n") {
		t.Fatalf("resources = %v; want %v", resources, want)
	}
	if len(prefetch) != 3 {
		t.Fatalf("prefetch count = %d; want 3 segments", len(prefetch))
	}
	for _, preserved := range []string{"#EXT-X-MEDIA-SEQUENCE:72", "#EXT-X-DISCONTINUITY", "IV=0x01", "#EXT-X-START:TIME-OFFSET=-18.000,PRECISE=NO"} {
		if !strings.Contains(string(out), preserved) {
			t.Errorf("output missing %q:\n%s", preserved, out)
		}
	}
}

func TestRewritePlaylistMasterBandwidthAndRenditions(t *testing.T) {
	base, _ := url.Parse("https://cdn.example/master.m3u8")
	input := "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"a,b\",URI=\"audio/list\"\n" +
		"#EXT-X-I-FRAME-STREAM-INF:BANDWIDTH=100000,URI=\"iframe/list\"\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=3000000,AUDIO=\"a\"\nhigh/list\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=600000,AUDIO=\"a\"\nlow/list\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=1200000,AUDIO=\"a\"\nmid/list\n"
	for _, tc := range []struct {
		name string
		cap  int64
		want []string
		omit []string
	}{
		{"cap", 1500000, []string{"low/list", "mid/list"}, []string{"high/list", "BANDWIDTH=3000000"}},
		{"below lowest", 300000, []string{"low/list"}, []string{"mid/list", "high/list", "BANDWIDTH=1200000"}},
		{"unlimited", 0, []string{"low/list", "mid/list", "high/list"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, prefetch, err := rewritePlaylist([]byte(input), base, func(u *url.URL, playlist bool) string {
				if !playlist {
					t.Errorf("%s not classified as playlist", u)
				}
				return "/relay" + u.Path
			}, tc.cap, 30*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if len(prefetch) != 0 {
				t.Fatal("master playlists must not prefetch assets")
			}
			for _, value := range append(tc.want, "audio/list", "iframe/list", "NAME=\"a,b\"") {
				if !strings.Contains(string(out), value) {
					t.Errorf("missing %q in %s", value, out)
				}
			}
			for _, value := range append(tc.omit, "#EXT-X-START") {
				if strings.Contains(string(out), value) {
					t.Errorf("unexpected %q in %s", value, out)
				}
			}
		})
	}
}

func TestRewritePlaylistLiveDelay(t *testing.T) {
	base, _ := url.Parse("https://cdn.example/live.m3u8")
	input := "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXT-X-START:TIME-OFFSET=-2\n" + strings.Repeat("#EXTINF:4,\nsegment.ts\n", 5)
	for _, tc := range []struct {
		name, suffix, want string
		delay              time.Duration
	}{
		{"minimum", "", "TIME-OFFSET=-12.000", time.Second},
		{"requested", "", "TIME-OFFSET=-16.000", 16 * time.Second},
		{"bounded", "", "TIME-OFFSET=-20.000", time.Minute},
		{"disabled", "", "TIME-OFFSET=-2\n", 0},
		{"vod", "#EXT-X-PLAYLIST-TYPE:VOD\n", "TIME-OFFSET=-2\n", time.Minute},
		{"ended", "#EXT-X-ENDLIST\n", "TIME-OFFSET=-2\n", time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := rewritePlaylist([]byte(input+tc.suffix), base, func(u *url.URL, _ bool) string { return u.String() }, 0, tc.delay)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(out), tc.want) || strings.Count(string(out), "#EXT-X-START:") != 1 {
				t.Fatalf("wrong start tag: %s", out)
			}
		})
	}
}

func TestRewritePlaylistPrefetchExcludesRangesHintsGapsAndKeys(t *testing.T) {
	base, _ := url.Parse("https://cdn.example/live/index")
	input := "#EXTM3U\n#EXT-X-TARGETDURATION:4\n" +
		"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://key-id\"\n" +
		"#EXT-X-SESSION-KEY:METHOD=AES-128,URI=\"data:application/octet-stream;base64,AA==\"\n" +
		"#EXT-X-PRELOAD-HINT:TYPE=PART,URI=\"future.mp4\"\n" +
		"#EXT-X-RENDITION-REPORT:URI=\"alternate/index\",LAST-MSN=12\n" +
		"#EXTINF:4,\n#EXT-X-BYTERANGE:100@0\nlarge.mp4\n" +
		"#EXTINF:4,\n#EXT-X-BYTERANGE:100\nlarge.mp4\n" +
		"#EXTINF:4,\n#EXT-X-GAP\ngap.ts\n" +
		"#EXTINF:4,\nnormal.ts\n#EXTINF:4,\nnormal.ts\n"
	out, prefetch, err := rewritePlaylist([]byte(input), base, func(u *url.URL, playlist bool) string {
		if strings.Contains(u.Path, "alternate") != playlist {
			t.Errorf("wrong playlist classification for %s: %v", u, playlist)
		}
		return "/relay" + u.Path
	}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(prefetch) != 1 || prefetch[0].String() != "https://cdn.example/live/normal.ts" {
		t.Fatalf("unexpected prefetch: %v", prefetch)
	}
	for _, value := range []string{"skd://key-id", "data:application/octet-stream;base64,AA==", "URI=\"/relay/live/future.mp4\"", "#EXT-X-BYTERANGE:100@0"} {
		if !strings.Contains(string(out), value) {
			t.Errorf("missing %q in %s", value, out)
		}
	}
}

func TestRewritePlaylistRejectsInvalidInput(t *testing.T) {
	base, _ := url.Parse("https://cdn.example/live.m3u8")
	for _, input := range []string{
		"<html>not a playlist</html>",
		"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\n",
		"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=invalid\nvideo.m3u8\n",
		"#EXTM3U\n#EXTINF:4,\nhttps://cdn.example/%zz\n",
	} {
		if _, _, err := rewritePlaylist([]byte(input), base, func(u *url.URL, _ bool) string { return u.String() }, 0, 0); err == nil {
			t.Errorf("accepted invalid input %q", input)
		}
	}
}
