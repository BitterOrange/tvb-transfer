package main

import (
	"fmt"
	"strconv"
	"strings"
)

type qualityVariant struct {
	tagLine   int
	uriLine   int
	height    int
	bandwidth int64
}

// selectQuality chooses an advertised video resolution without changing media
// bytes or guessing resolution from bitrate. Audio and subtitle group tags are
// retained so the chosen video variant keeps its original rendition mapping.
// Missing requested resolutions fall back to the closest lower resolution, or
// the lowest offered resolution when every available height exceeds the goal.
func selectQuality(body []byte, quality string) ([]byte, error) {
	quality = strings.ToLower(strings.TrimSpace(quality))
	if quality == "" || quality == "auto" {
		return body, nil
	}
	var target int
	switch quality {
	case "720p":
		target = 720
	case "1080p":
		target = 1080
	default:
		return nil, fmt.Errorf("quality must be auto, 720p, or 1080p")
	}

	text := strings.TrimPrefix(string(body), "\ufeff")
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "#EXTM3U" {
		return nil, fmt.Errorf("quality: missing #EXTM3U header")
	}
	var variants []qualityVariant
	pending := -1
	for i, original := range lines {
		line := strings.TrimSpace(original)
		switch {
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:"):
			if pending >= 0 {
				return nil, fmt.Errorf("quality: variant missing URI")
			}
			attrs := hlsAttributes(strings.TrimPrefix(line, "#EXT-X-STREAM-INF:"))
			bandwidth, err := strconv.ParseInt(attrs["BANDWIDTH"], 10, 64)
			if err != nil || bandwidth <= 0 {
				return nil, fmt.Errorf("quality: invalid variant BANDWIDTH")
			}
			height := 0
			if resolution := attrs["RESOLUTION"]; resolution != "" {
				widthText, heightText, ok := strings.Cut(resolution, "x")
				width, widthErr := strconv.Atoi(widthText)
				parsedHeight, heightErr := strconv.Atoi(heightText)
				if !ok || widthErr != nil || heightErr != nil || width <= 0 || parsedHeight <= 0 {
					return nil, fmt.Errorf("quality: invalid variant RESOLUTION")
				}
				height = parsedHeight
			}
			variants = append(variants, qualityVariant{tagLine: i, uriLine: -1, height: height, bandwidth: bandwidth})
			pending = len(variants) - 1
		case line != "" && !strings.HasPrefix(line, "#"):
			if pending >= 0 {
				variants[pending].uriLine = i
				pending = -1
			}
		}
	}
	if pending >= 0 {
		return nil, fmt.Errorf("quality: variant missing URI")
	}
	if len(variants) == 0 {
		// A source can already be a media playlist, including an audio leaf.
		return body, nil
	}

	chosenHeight, lowestHeight := 0, 0
	for _, variant := range variants {
		if variant.height == 0 {
			continue
		}
		if lowestHeight == 0 || variant.height < lowestHeight {
			lowestHeight = variant.height
		}
		if variant.height <= target && variant.height > chosenHeight {
			chosenHeight = variant.height
		}
	}
	if lowestHeight == 0 {
		return nil, fmt.Errorf("quality: master playlist has no RESOLUTION metadata; set quality to auto")
	}
	if chosenHeight == 0 {
		chosenHeight = lowestHeight
	}
	chosen := -1
	for i, variant := range variants {
		if variant.height == chosenHeight && (chosen < 0 || variant.bandwidth > variants[chosen].bandwidth) {
			chosen = i
		}
	}

	omit := make(map[int]bool)
	for i, variant := range variants {
		if i != chosen {
			omit[variant.tagLine] = true
			omit[variant.uriLine] = true
		}
	}
	var out strings.Builder
	for i, line := range lines {
		if omit[i] || (i == len(lines)-1 && line == "") {
			continue
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return []byte(out.String()), nil
}
