package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultPageURL = "https://news.tvb.com/tc/live/C"

// SourceResolver follows the public endpoint used by the official TVB player.
// The shared client must have a CookieJar: the HLS master response sets hdntl,
// which is required for subsequent relative playlist and segment requests.
type SourceResolver struct {
	client    *http.Client
	pageURL   string
	sourceURL string
	mu        sync.Mutex
	cached    *url.URL
	expires   time.Time
	flight    *sourceFlight
}

type sourceFlight struct {
	done chan struct{}
	u    *url.URL
	err  error
}

func NewSourceResolver(client *http.Client, pageURL, sourceURL string) *SourceResolver {
	if pageURL == "" {
		pageURL = defaultPageURL
	}
	return &SourceResolver{client: client, pageURL: pageURL, sourceURL: sourceURL}
}

// Resolve refreshes signed URLs on expiry, or when force is requested following
// an upstream 401/403. Concurrent refresh callers share one API request.
func (r *SourceResolver) Resolve(ctx context.Context, force bool) (*url.URL, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.sourceURL != "" {
		return parseSourceURL(r.sourceURL)
	}
	r.mu.Lock()
	if f := r.flight; f != nil {
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-f.done:
			return cloneSourceURL(f.u), f.err
		}
	}
	if !force && r.cached != nil && time.Now().Before(r.expires) {
		u := cloneSourceURL(r.cached)
		r.mu.Unlock()
		return u, nil
	}
	f := &sourceFlight{done: make(chan struct{})}
	r.flight = f
	r.mu.Unlock()

	u, expiry, err := r.resolve(ctx)
	r.mu.Lock()
	if err == nil {
		r.cached, r.expires = u, expiry
	}
	f.u, f.err = u, err
	r.flight = nil
	close(f.done)
	r.mu.Unlock()
	return cloneSourceURL(u), err
}

var channelIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
var tokenExpiryPattern = regexp.MustCompile(`(?:^|~)exp=([0-9]+)(?:~|$)`)

func (r *SourceResolver) resolve(ctx context.Context) (*url.URL, time.Time, error) {
	if r.client == nil {
		return nil, time.Time{}, errors.New("source resolver requires an HTTP client")
	}
	page, err := parseSourceURL(r.pageURL)
	if err != nil {
		return nil, time.Time{}, errors.New("invalid TVB page URL")
	}
	parts := strings.Split(strings.Trim(page.Path, "/"), "/")
	if len(parts) < 2 || parts[len(parts)-2] != "live" || !channelIDPattern.MatchString(parts[len(parts)-1]) {
		return nil, time.Time{}, errors.New("TVB page must end with /live/<channel>; alternatively set -source to an HLS URL")
	}
	endpoint := &url.URL{Scheme: page.Scheme, Host: page.Host, Path: "/app/public/live/stream/" + parts[len(parts)-1]}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), nil)
	if err != nil {
		return nil, time.Time{}, errors.New("could not construct TVB source request")
	}
	applyUpstreamHeaders(req)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", page.String())
	req.Header.Set("Origin", page.Scheme+"://"+page.Host)
	resp, err := r.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, time.Time{}, ctx.Err()
		}
		// net/url errors include request URLs; keep signed URLs out of logs.
		return nil, time.Time{}, errors.New("TVB source request failed; check HTTP proxy connectivity")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, time.Time{}, fmt.Errorf("TVB source API returned HTTP %d", resp.StatusCode)
	}
	const maxSourceBody = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSourceBody+1))
	if err != nil {
		return nil, time.Time{}, errors.New("could not read TVB source response")
	}
	if len(body) > maxSourceBody {
		return nil, time.Time{}, errors.New("TVB source response exceeds 1 MiB")
	}
	var result struct {
		Code int `json:"code"`
		Data struct {
			StreamURL       string          `json:"stream_url"`
			StreamType      string          `json:"stream_type"`
			Protocol        string          `json:"protocol"`
			ExpireTime      int64           `json:"expire_time"`
			RefreshInterval int64           `json:"refresh_interval"`
			GeoBlocked      bool            `json:"geo_blocked"`
			AudioOnly       json.RawMessage `json:"is_audio_only"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, time.Time{}, errors.New("TVB source API returned invalid JSON; the endpoint may have changed, use -source if needed")
	}
	if result.Code != 200 {
		return nil, time.Time{}, fmt.Errorf("TVB source API returned code %d", result.Code)
	}
	if result.Data.GeoBlocked {
		return nil, time.Time{}, errors.New("TVB reports this stream is unavailable in the current proxy egress region")
	}
	if strings.Contains(strings.ToLower(result.Data.StreamType), "audio") || string(result.Data.AudioOnly) == "true" || string(result.Data.AudioOnly) == "1" {
		return nil, time.Time{}, errors.New("TVB supplied an audio-only stream; video is unavailable for the current proxy connection")
	}
	if result.Data.Protocol != "" && !strings.EqualFold(result.Data.Protocol, "hls") {
		return nil, time.Time{}, errors.New("TVB supplied a non-HLS stream; use -source with an available HLS URL")
	}
	u, err := parseSourceURL(result.Data.StreamURL)
	if err != nil {
		return nil, time.Time{}, errors.New("TVB source response has no valid HTTP(S) stream_url; use -source if the endpoint has changed")
	}
	now := time.Now()
	expiry := now.Add(5 * time.Minute)
	if interval := result.Data.RefreshInterval; interval > 0 && interval < 300 {
		expiry = now.Add(time.Duration(interval) * time.Second)
	}
	if result.Data.ExpireTime > 0 {
		expiry = earlierSourceTime(expiry, time.Unix(result.Data.ExpireTime, 0).Add(-30*time.Second))
	}
	for _, key := range []string{"hdnea", "hdnts", "hdntl"} {
		if m := tokenExpiryPattern.FindStringSubmatch(u.Query().Get(key)); len(m) == 2 {
			if seconds, err := strconv.ParseInt(m[1], 10, 64); err == nil {
				expiry = earlierSourceTime(expiry, time.Unix(seconds, 0).Add(-30*time.Second))
			}
		}
	}
	return u, expiry, nil
}

func parseSourceURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" {
		return nil, errors.New("source URL must be an absolute HTTP(S) URL without credentials or fragment")
	}
	return u, nil
}

func cloneSourceURL(u *url.URL) *url.URL {
	if u == nil {
		return nil
	}
	copy := *u
	return &copy
}

func earlierSourceTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
