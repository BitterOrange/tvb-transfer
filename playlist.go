package main

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var hlsAttributePattern = regexp.MustCompile(`(?:^|,)\s*([A-Z0-9-]+)=(?:"([^"]*)"|([^,]*))`)

type hlsVariant struct {
	tagLine   int
	uriLine   int
	bandwidth int64
}

// rewritePlaylist keeps the upstream HLS timeline intact while routing HTTP
// resources through localize. The URL must be the final URL after redirects.
// A positive liveDelay suggests a safer initial playback position, at least
// three target durations behind the live edge when the playlist permits it.
func rewritePlaylist(body []byte, base *url.URL, localize func(*url.URL, bool) string, maxBandwidth int64, liveDelay time.Duration) ([]byte, []*url.URL, error) {
	if base == nil || localize == nil {
		return nil, nil, fmt.Errorf("playlist: base URL and localizer are required")
	}
	text := strings.TrimPrefix(string(body), "\ufeff")
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "#EXTM3U" {
		return nil, nil, fmt.Errorf("playlist: missing #EXTM3U header")
	}

	var variants []hlsVariant
	master, vod := false, false
	target, duration := 0.0, 0.0
	pendingVariant := -1
	for i, line := range lines {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:"):
			master = true
			if pendingVariant >= 0 {
				return nil, nil, fmt.Errorf("playlist: variant missing URI")
			}
			bandwidth, err := strconv.ParseInt(hlsAttributes(strings.TrimPrefix(line, "#EXT-X-STREAM-INF:"))["BANDWIDTH"], 10, 64)
			if err != nil || bandwidth <= 0 {
				return nil, nil, fmt.Errorf("playlist: invalid variant BANDWIDTH")
			}
			variants = append(variants, hlsVariant{tagLine: i, uriLine: -1, bandwidth: bandwidth})
			pendingVariant = len(variants) - 1
		case strings.HasPrefix(line, "#EXT-X-MEDIA:"), strings.HasPrefix(line, "#EXT-X-I-FRAME-STREAM-INF:"), strings.HasPrefix(line, "#EXT-X-IMAGE-STREAM-INF:"):
			master = true
		case line == "#EXT-X-ENDLIST", line == "#EXT-X-PLAYLIST-TYPE:VOD":
			vod = true
		case strings.HasPrefix(line, "#EXT-X-TARGETDURATION:"):
			target = hlsPositiveFloat(strings.TrimPrefix(line, "#EXT-X-TARGETDURATION:"))
		case strings.HasPrefix(line, "#EXTINF:"):
			value, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			duration += hlsPositiveFloat(value)
		case line != "" && !strings.HasPrefix(line, "#"):
			if pendingVariant >= 0 {
				variants[pendingVariant].uriLine = i
				pendingVariant = -1
			}
		}
	}
	if pendingVariant >= 0 {
		return nil, nil, fmt.Errorf("playlist: variant missing URI")
	}

	omit := make(map[int]bool)
	if maxBandwidth > 0 && len(variants) > 0 {
		lowest, withinLimit := 0, false
		for i, variant := range variants {
			if variant.bandwidth < variants[lowest].bandwidth {
				lowest = i
			}
			withinLimit = withinLimit || variant.bandwidth <= maxBandwidth
		}
		for i, variant := range variants {
			if (withinLimit && variant.bandwidth > maxBandwidth) || (!withinLimit && i != lowest) {
				omit[variant.tagLine], omit[variant.uriLine] = true, true
			}
		}
	}

	startTag := ""
	if !master && !vod && liveDelay > 0 && target > 0 && duration > 0 {
		delay := math.Min(duration, math.Max(liveDelay.Seconds(), 3*target))
		startTag = "#EXT-X-START:TIME-OFFSET=" + strconv.FormatFloat(-delay, 'f', 3, 64) + ",PRECISE=NO"
	}

	var out strings.Builder
	var prefetch []*url.URL
	seenPrefetch := make(map[string]bool)
	byteRange, gap := false, false
	for i, original := range lines {
		if omit[i] {
			continue
		}
		line := strings.TrimSpace(original)
		if i == len(lines)-1 && line == "" {
			continue
		}
		if startTag != "" && strings.HasPrefix(line, "#EXT-X-START:") {
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-BYTERANGE:") {
			byteRange = true
		}
		if line == "#EXT-X-GAP" {
			gap = true
		}
		if line != "" && !strings.HasPrefix(line, "#") {
			resolved, err := resolveHLSURL(base, line)
			if err != nil {
				return nil, nil, err
			}
			if resolved != nil {
				line = localize(resolved, master)
				if !master && !byteRange && !gap && !seenPrefetch[resolved.String()] {
					prefetch = append(prefetch, resolved)
					seenPrefetch[resolved.String()] = true
				}
			}
			byteRange, gap = false, false
		} else if strings.HasPrefix(line, "#EXT") {
			var err error
			line, err = rewriteHLSAttributes(line, base, localize)
			if err != nil {
				return nil, nil, err
			}
		}
		out.WriteString(line)
		out.WriteByte('\n')
		if i == 0 && startTag != "" {
			out.WriteString(startTag)
			out.WriteByte('\n')
		}
	}
	return []byte(out.String()), prefetch, nil
}

func hlsPositiveFloat(value string) float64 {
	number, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) || number <= 0 {
		return 0
	}
	return number
}

func hlsAttributes(value string) map[string]string {
	result := make(map[string]string)
	for _, match := range hlsAttributePattern.FindAllStringSubmatch(value, -1) {
		if match[2] != "" {
			result[match[1]] = match[2]
		} else {
			result[match[1]] = strings.TrimSpace(match[3])
		}
	}
	return result
}

// Non-HTTP schemes belong to the player (for example skd: DRM keys or data:
// inline content) and must not be turned into HTTP requests by the relay.
func resolveHLSURL(base *url.URL, raw string) (*url.URL, error) {
	reference, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("playlist: invalid resource URI")
	}
	resolved := base.ResolveReference(reference)
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return nil, nil
	}
	if resolved.Host == "" || resolved.User != nil {
		return nil, fmt.Errorf("playlist: invalid HTTP resource URI")
	}
	return resolved, nil
}

func rewriteHLSAttributes(line string, base *url.URL, localize func(*url.URL, bool) string) (string, error) {
	tag, attributes, ok := strings.Cut(line, ":")
	if !ok {
		return line, nil
	}
	playlist := tag == "#EXT-X-MEDIA" || tag == "#EXT-X-I-FRAME-STREAM-INF" || tag == "#EXT-X-IMAGE-STREAM-INF" || tag == "#EXT-X-RENDITION-REPORT"
	var out strings.Builder
	last := 0
	for _, match := range hlsAttributePattern.FindAllStringSubmatchIndex(attributes, -1) {
		if attributes[match[2]:match[3]] != "URI" {
			continue
		}
		start, end := match[4], match[5]
		if start < 0 {
			start, end = match[6], match[7]
		}
		resolved, err := resolveHLSURL(base, attributes[start:end])
		if err != nil {
			return "", err
		}
		if resolved == nil {
			continue
		}
		out.WriteString(attributes[last:start])
		out.WriteString(localize(resolved, playlist))
		last = end
	}
	if last == 0 {
		return line, nil
	}
	out.WriteString(attributes[last:])
	return tag + ":" + out.String(), nil
}
