package main

import (
	"net/url"
	"strings"
	"testing"
)

const qualityMasterFixture = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-INDEPENDENT-SEGMENTS\n" +
	"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio\",NAME=\"Cantonese, main\",DEFAULT=YES,URI=\"audio.m3u8\"\n" +
	"#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"subs\",NAME=\"Chinese\",URI=\"subs.m3u8\"\n" +
	"#EXT-X-STREAM-INF:BANDWIDTH=4279967,RESOLUTION=1920x1080,FRAME-RATE=50,AUDIO=\"audio\",SUBTITLES=\"subs\"\nvideo1080.m3u8\n" +
	"#EXT-X-STREAM-INF:BANDWIDTH=2747358,RESOLUTION=1280x720,FRAME-RATE=50,AUDIO=\"audio\",SUBTITLES=\"subs\"\nvideo720.m3u8\n"

func TestSelectQualityPreservesMatchingRenditions(t *testing.T) {
	for _, tc := range []struct {
		quality, keep, omit string
	}{
		{"1080p", "video1080.m3u8", "video720.m3u8"},
		{"720p", "video720.m3u8", "video1080.m3u8"},
	} {
		t.Run(tc.quality, func(t *testing.T) {
			out, err := selectQuality([]byte(qualityMasterFixture), tc.quality)
			if err != nil {
				t.Fatal(err)
			}
			text := string(out)
			if !strings.Contains(text, tc.keep) || strings.Contains(text, tc.omit) || strings.Count(text, "#EXT-X-STREAM-INF:") != 1 {
				t.Fatalf("wrong quality selection: %s", text)
			}
			for _, preserved := range []string{"#EXT-X-VERSION:3", "#EXT-X-INDEPENDENT-SEGMENTS", "NAME=\"Cantonese, main\"", "audio.m3u8", "subs.m3u8", "AUDIO=\"audio\",SUBTITLES=\"subs\""} {
				if !strings.Contains(text, preserved) {
					t.Errorf("lost rendition or global tag %q: %s", preserved, text)
				}
			}
			// The next rewrite stage can still resolve every retained playlist.
			base, _ := url.Parse("https://cdn.example/master.m3u8")
			var paths []string
			_, _, err = rewritePlaylist(out, base, func(u *url.URL, playlist bool) string {
				if !playlist {
					t.Errorf("retained rendition was not identified as a playlist: %s", u.Path)
				}
				paths = append(paths, u.Path)
				return "/local" + u.Path
			}, 0, 0)
			if err != nil || len(paths) != 3 {
				t.Fatalf("selected master does not rewrite correctly: paths=%v err=%v", paths, err)
			}
		})
	}
}

func TestSelectQualityAutoAndMediaAreUnchanged(t *testing.T) {
	for _, quality := range []string{"", "auto"} {
		input := []byte(strings.ReplaceAll(qualityMasterFixture, "\n", "\r\n"))
		out, err := selectQuality(input, quality)
		if err != nil || string(out) != string(input) {
			t.Fatalf("auto selection changed the source: quality=%q err=%v", quality, err)
		}
	}
	media := "#EXTM3U\n#EXT-X-TARGETDURATION:8\n#EXT-X-MEDIA-SEQUENCE:9\n#EXTINF:8,\nsegment.ts\n"
	for _, quality := range []string{"720p", "1080p"} {
		out, err := selectQuality([]byte(media), quality)
		if err != nil || string(out) != media {
			t.Fatalf("media playlist changed: quality=%q err=%v", quality, err)
		}
	}
}

func TestSelectQualityFallbackAndSameHeightBandwidth(t *testing.T) {
	for _, tc := range []struct {
		name, quality, input, want string
	}{
		{"fallback lower", "1080p", "#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=2560x1440\nhigh.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720\nlow.m3u8\n", "low.m3u8"},
		{"fallback lowest higher", "720p", "#EXT-X-STREAM-INF:BANDWIDTH=7000000,RESOLUTION=2560x1440\nhigh.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=1920x1080\nlow.m3u8\n", "low.m3u8"},
		{"highest bandwidth at height", "1080p", "#EXT-X-STREAM-INF:BANDWIDTH=3000000,RESOLUTION=1920x1080\nlow.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=4500000,RESOLUTION=1920x1080\nhigh.m3u8\n", "high.m3u8"},
		{"ignore unknown height", "1080p", "#EXT-X-STREAM-INF:BANDWIDTH=9000000\nunknown.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720\nknown.m3u8\n", "known.m3u8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := selectQuality([]byte("#EXTM3U\n"+tc.input), tc.quality)
			if err != nil {
				t.Fatal(err)
			}
			var uris []string
			for _, line := range strings.Split(string(out), "\n") {
				if line != "" && !strings.HasPrefix(line, "#") {
					uris = append(uris, line)
				}
			}
			if len(uris) != 1 || uris[0] != tc.want {
				t.Fatalf("wrong fallback: got %v, want %s", uris, tc.want)
			}
		})
	}
}

func TestSelectQualityRejectsMissingOrInvalidMetadata(t *testing.T) {
	for _, tc := range []struct {
		input, quality, want string
	}{
		{qualityMasterFixture, "4k", "quality must"},
		{"not a playlist", "1080p", "#EXTM3U"},
		{"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=4000000\nvideo.m3u8\n", "1080p", "set quality to auto"},
		{"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=1920x0\nvideo.m3u8\n", "1080p", "RESOLUTION"},
		{"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=invalid\nvideo.m3u8\n", "1080p", "RESOLUTION"},
		{"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=bad,RESOLUTION=1920x1080\nvideo.m3u8\n", "1080p", "BANDWIDTH"},
		{"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=1920x1080\n", "1080p", "missing URI"},
		{"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=1920x1080\n#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720\nvideo.m3u8\n", "1080p", "missing URI"},
	} {
		if _, err := selectQuality([]byte(tc.input), tc.quality); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("quality=%q expected error containing %q, got %v", tc.quality, tc.want, err)
		}
	}
}
