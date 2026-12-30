package main

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type clockSegment struct {
	start            time.Time
	offset, duration time.Duration
}

type mediaClock struct {
	segments []clockSegment
	end      time.Time
	target   time.Duration
}

// A program-date-time maps presentation time, not a media sequence number.
// A discontinuity without a fresh time anchor cannot safely be extrapolated.
func playlistClock(body []byte) (mediaClock, bool) {
	var clock mediaClock
	var cursor time.Time
	var duration, offset time.Duration
	for _, raw := range strings.Split(string(body), "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:"), line == "#EXT-X-ENDLIST", line == "#EXT-X-PLAYLIST-TYPE:VOD":
			return mediaClock{}, false
		case strings.HasPrefix(line, "#EXT-X-TARGETDURATION:"):
			clock.target = time.Duration(hlsPositiveFloat(strings.TrimPrefix(line, "#EXT-X-TARGETDURATION:")) * float64(time.Second))
		case strings.HasPrefix(line, "#EXT-X-PROGRAM-DATE-TIME:"):
			parsed, err := time.Parse(time.RFC3339Nano, strings.TrimPrefix(line, "#EXT-X-PROGRAM-DATE-TIME:"))
			if err != nil {
				return mediaClock{}, false
			}
			cursor = parsed
		case line == "#EXT-X-DISCONTINUITY":
			cursor = time.Time{}
		case strings.HasPrefix(line, "#EXTINF:"):
			value, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			duration = time.Duration(hlsPositiveFloat(value) * float64(time.Second))
		case line != "" && !strings.HasPrefix(line, "#"):
			if duration <= 0 || cursor.IsZero() {
				return mediaClock{}, false
			}
			clock.segments = append(clock.segments, clockSegment{cursor, offset, duration})
			cursor = cursor.Add(duration)
			offset += duration
			clock.end, duration = cursor, 0
		}
	}
	return clock, len(clock.segments) > 0 && clock.target > 0
}

func preciseStart(body []byte, anchor time.Time) []byte {
	if anchor.IsZero() {
		return body
	}
	clock, ok := playlistClock(body)
	if !ok {
		return body
	}
	var offset time.Duration
	found := false
	for _, segment := range clock.segments {
		if !anchor.Before(segment.start) && anchor.Before(segment.start.Add(segment.duration)) {
			offset = segment.offset + anchor.Sub(segment.start)
			found = true
			break
		}
	}
	if !found {
		return body
	} // Never independently clamp expired anchors.
	var out strings.Builder
	for i, line := range strings.Split(strings.TrimSuffix(string(body), "\n"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#EXT-X-START:") {
			continue
		}
		out.WriteString(line)
		out.WriteByte('\n')
		if i == 0 {
			fmt.Fprintf(&out, "#EXT-X-START:TIME-OFFSET=%.6f,PRECISE=YES\n", offset.Seconds())
		}
	}
	return []byte(out.String())
}

func parseStartQuery(query url.Values) (time.Time, error) {
	values, exists := query["start"]
	if !exists {
		return time.Time{}, nil
	}
	if len(values) != 1 || len(values[0]) > 16 {
		return time.Time{}, fmt.Errorf("invalid start timestamp")
	}
	ms, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || ms <= 0 || ms > 253402300799999 {
		return time.Time{}, fmt.Errorf("invalid start timestamp")
	}
	return time.UnixMilli(ms).UTC(), nil
}

func playlistStartPath(indices []int, anchor time.Time) string {
	result := playlistPath(indices)
	if !anchor.IsZero() {
		result += "?start=" + strconv.FormatInt(anchor.UnixMilli(), 10)
	}
	return result
}

// Select the first advertised video and its default external audio. Both must
// provide wall-clock anchors; source-clock time is used instead of host time.
func startReferences(body []byte, base *url.URL) ([]*url.URL, bool) {
	var video, group string
	var audio []map[string]string
	pending := false
	for _, raw := range strings.Split(string(body), "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "#EXT-X-MEDIA:"):
			a := hlsAttributes(strings.TrimPrefix(line, "#EXT-X-MEDIA:"))
			if a["TYPE"] == "AUDIO" {
				audio = append(audio, a)
			}
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:") && video == "":
			group = hlsAttributes(strings.TrimPrefix(line, "#EXT-X-STREAM-INF:"))["AUDIO"]
			pending = true
		case pending && line != "" && !strings.HasPrefix(line, "#"):
			video, pending = line, false
		}
	}
	if video == "" {
		return nil, false
	}
	u, err := resolveHLSURL(base, video)
	if err != nil || u == nil {
		return nil, false
	}
	refs := []*url.URL{u}
	if group == "" {
		return refs, true
	}
	var chosen map[string]string
	for _, a := range audio {
		if a["GROUP-ID"] == group && (chosen == nil || a["DEFAULT"] == "YES") {
			chosen = a
		}
		if chosen != nil && chosen["DEFAULT"] == "YES" {
			break
		}
	}
	if chosen == nil {
		return nil, false
	}
	if chosen["URI"] == "" {
		return refs, true
	} // Muxed audio.
	u, err = resolveHLSURL(base, chosen["URI"])
	if err != nil || u == nil {
		return nil, false
	}
	return append(refs, u), true
}

func (r *relay) startAnchor(ctx context.Context, body []byte, base *url.URL) time.Time {
	if r.cfg.delay <= 0 {
		return time.Time{}
	}
	if clock, ok := playlistClock(body); ok {
		delay := max(r.cfg.delay, 3*clock.target)
		return clock.end.Add(-delay).Truncate(time.Millisecond)
	}
	refs, ok := startReferences(body, base)
	if !ok {
		return time.Time{}
	}
	ctx, cancel := context.WithTimeout(ctx, min(r.cfg.timeout, 8*time.Second))
	defer cancel()
	clocks := make([]mediaClock, len(refs))
	valid := make([]bool, len(refs))
	var workers sync.WaitGroup
	for i, ref := range refs {
		workers.Add(1)
		go func(i int, ref *url.URL) {
			defer workers.Done()
			result, err := r.fetch.get(ctx, ref, true)
			if err == nil {
				clocks[i], valid[i] = playlistClock(result.body)
			}
		}(i, ref)
	}
	workers.Wait()
	var end time.Time
	delay := r.cfg.delay
	for i, clock := range clocks {
		if !valid[i] {
			return time.Time{}
		}
		if end.IsZero() || clock.end.Before(end) {
			end = clock.end
		}
		delay = max(delay, 3*clock.target)
	}
	anchor := end.Add(-delay).Truncate(time.Millisecond)
	for _, clock := range clocks {
		inside := false
		for _, segment := range clock.segments {
			if !anchor.Before(segment.start) && anchor.Before(segment.start.Add(segment.duration)) {
				inside = true
				break
			}
		}
		if !inside {
			return time.Time{}
		}
	}
	return anchor
}
