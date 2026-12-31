package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
)

type probeSegment struct {
	uri       string
	duration  float64
	key       string
	keyMethod string
	init      string
}

// probe measures fresh segment downloads with prefetch disabled. It is a short
// network sample, not a claim that playback or sustained throughput is proven.
func (r *relay) probe(ctx context.Context, count int, out io.Writer) error {
	_, err := r.sample(ctx, count, out)
	return err
}

// probeResult summarizes a sample; media and download are seconds.
type probeResult struct {
	variant         string
	media, download float64
}

// probeUpstream is the short form used by "setup".
func probeUpstream(ctx context.Context, cfg config) (probeResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	handler, closeUpstream, err := newConfiguredRelay(ctx, cfg)
	if err != nil {
		return probeResult{}, err
	}
	defer closeUpstream()
	return handler.sample(ctx, 3, io.Discard)
}

func (r *relay) sample(ctx context.Context, count int, out io.Writer) (result probeResult, err error) {
	if count < 1 || count > 60 {
		return result, fmt.Errorf("probe-segments must be between 1 and 60")
	}
	fmt.Fprintln(out, "Resolving TVB HLS through the configured HTTP proxy...")
	var indices []int
	var anchor time.Time
	var body []byte
	for depth := 0; depth <= 4; depth++ {
		var err error
		body, _, err = r.manifestWithStart(ctx, indices, anchor)
		if err != nil {
			return result, err
		}
		next, description := probeVariant(body)
		if next == "" {
			break
		}
		fmt.Fprintf(out, "Selected variant: %s\n", description)
		result.variant = description
		child, parseErr := url.Parse(next)
		if parseErr != nil {
			return result, parseErr
		}
		indices, err = playlistIndices(child.Path)
		if err != nil {
			return result, err
		}
		anchor, err = parseStartQuery(child.Query())
		if err != nil {
			return result, err
		}
		if depth == 4 {
			return result, fmt.Errorf("playlist nesting exceeds probe limit")
		}
	}
	segments := probeSegments(body)
	if len(segments) == 0 {
		return result, fmt.Errorf("media playlist contains no full segments")
	}
	if len(segments) > count {
		segments = segments[len(segments)-count:]
	}
	checked := make(map[string]bool)
	var totalBytes int64
	var totalDownload, totalMedia, worstRatio float64
	for i, segment := range segments {
		for _, support := range []string{segment.key, segment.init} {
			if support == "" || checked[support] {
				continue
			}
			upstream, err := r.probeAssetTarget(support)
			if err != nil {
				return result, fmt.Errorf("probe encryption or initialization URI: %w", err)
			}
			object, err := r.fetch.get(ctx, upstream, false)
			if err != nil {
				return result, fmt.Errorf("key or initialization fetch: %w", err)
			}
			if support == segment.key && segment.keyMethod == "AES-128" && len(object.body) != 16 {
				return result, fmt.Errorf("AES-128 key response is not 16 bytes")
			}
			checked[support] = true
			fmt.Fprintf(out, "Key/init resource: OK (%d bytes)\n", len(object.body))
		}
		upstream, err := r.probeAssetTarget(segment.uri)
		if err != nil {
			return result, fmt.Errorf("probe media URI: %w", err)
		}
		start := time.Now()
		object, err := r.fetch.get(ctx, upstream, false)
		if err != nil {
			return result, fmt.Errorf("segment %d: %w", i+1, err)
		}
		elapsed := time.Since(start).Seconds()
		ratio := 0.0
		if segment.duration > 0 {
			ratio = elapsed / segment.duration
		}
		if ratio > worstRatio {
			worstRatio = ratio
		}
		totalBytes += int64(len(object.body))
		totalDownload += elapsed
		totalMedia += segment.duration
		fmt.Fprintf(out, "Segment %d/%d: %d bytes, media %.2fs, download %.3fs, %.2f Mbps, time/media %.2f\n", i+1, len(segments), len(object.body), segment.duration, elapsed, float64(len(object.body))*8/elapsed/1e6, ratio)
	}
	fmt.Fprintf(out, "Sample: %.1fs media, %.3fs download, %.2f Mbps; slowest time/media %.2f\n", totalMedia, totalDownload, float64(totalBytes)*8/totalDownload/1e6, worstRatio)
	if totalDownload >= totalMedia {
		fmt.Fprintln(out, "This sample is slower than real time. Buffering cannot compensate for sustained insufficient throughput; lower the bitrate or improve the proxy connection.")
	} else if worstRatio >= 1 {
		fmt.Fprintln(out, "Average throughput exceeds real time, but at least one segment was late. Keep a playback buffer and repeat the sample.")
	} else {
		fmt.Fprintln(out, "All sampled segments downloaded faster than their playback duration. This does not guarantee long-running playback without stalls.")
	}
	return probeResult{result.variant, totalMedia, totalDownload}, nil
}

// Both resource routes are accepted by the relay. Keep key, initialization and
// segment probing on the same parser so a playback route change cannot leave
// one resource type behind. Signatures remain required for either route.
func (r *relay) probeAssetTarget(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Fragment != "" ||
		(u.Path != "/asset" && u.Path != "/hls/asset") {
		return nil, fmt.Errorf("unsupported local asset URI")
	}
	return r.verifyAsset(u.Query())
}

func probeVariant(body []byte) (string, string) {
	description := ""
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#EXT-X-STREAM-INF:") {
			attrs := hlsAttributes(strings.TrimPrefix(line, "#EXT-X-STREAM-INF:"))
			description = "bandwidth=" + attrs["BANDWIDTH"] + " resolution=" + attrs["RESOLUTION"]
		} else if description != "" && line != "" && !strings.HasPrefix(line, "#") {
			return line, description
		}
	}
	return "", ""
}

func probeSegments(body []byte) []probeSegment {
	var segments []probeSegment
	var key, keyMethod, init string
	duration := 0.0
	gap := false
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "#EXT-X-KEY:"):
			attrs := hlsAttributes(strings.TrimPrefix(line, "#EXT-X-KEY:"))
			key, keyMethod = attrs["URI"], attrs["METHOD"]
			if keyMethod == "NONE" {
				key = ""
			}
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			init = hlsAttributes(strings.TrimPrefix(line, "#EXT-X-MAP:"))["URI"]
		case strings.HasPrefix(line, "#EXTINF:"):
			value, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			duration = hlsPositiveFloat(value)
		case line == "#EXT-X-GAP":
			gap = true
		case line != "" && !strings.HasPrefix(line, "#"):
			if duration > 0 && !gap {
				segments = append(segments, probeSegment{line, duration, key, keyMethod, init})
			}
			duration, gap = 0, false
		}
	}
	return segments
}
