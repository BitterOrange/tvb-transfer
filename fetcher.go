package main

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sync"
	"sync/atomic"
	"time"
)

var diagnosticURLPattern = regexp.MustCompile(`(?i)https?://[^\s"'<>]+`)

func upstreamConnectionError(err error) error {
	// Client.Do wraps errors with the full requested URL, which can contain
	// CDN signatures. Keep the underlying TLS/proxy diagnostic, not that URL.
	for {
		wrapped, ok := err.(*url.Error)
		if !ok {
			break
		}
		err = wrapped.Err
	}
	detail := diagnosticURLPattern.ReplaceAllString(err.Error(), "[redacted URL]")
	return fmt.Errorf("upstream connection failed: %s", detail)
}

const userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36"

func applyUpstreamHeaders(req *http.Request) {
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", "https://news.tvb.com/")
	req.Header.Set("Origin", "https://news.tvb.com")
}

type fetchResult struct {
	body        []byte
	contentType string
	finalURL    *url.URL
	loaded      time.Time
}

type upstreamError struct{ status int }

func (e *upstreamError) Error() string { return fmt.Sprintf("upstream HTTP %d", e.status) }

type cacheItem struct {
	key     string
	value   *fetchResult
	expires time.Time
}
type flight struct {
	done  chan struct{}
	value *fetchResult
	err   error
}

type fetcher struct {
	client   *http.Client
	timeout  time.Duration
	retries  int
	maxBytes int64
	// Limits for a temporary outage, response headers and gaps in a body.
	retryWindow, playlistWindow, headerTimeout, stallTimeout time.Duration
	capacity                                                 int64
	ctx                                                      context.Context
	slots                                                    chan struct{}
	mu                                                       sync.Mutex
	cache                                                    map[string]*list.Element
	lru                                                      *list.List
	used                                                     int64
	flights                                                  map[string]*flight
	requests                                                 atomic.Uint64
	hits                                                     atomic.Uint64
	errors                                                   atomic.Uint64
	retryCount                                               atomic.Uint64
	bytes                                                    atomic.Uint64
	elapsedMS                                                atomic.Uint64
	// Guarded by mu.
	lastSuccess, lastErrorAt time.Time
	lastError                string
}

func newFetcher(ctx context.Context, client *http.Client, timeout time.Duration, retries, concurrency int, capacity int64) *fetcher {
	return &fetcher{client: client, timeout: timeout, retries: retries, maxBytes: 32 << 20,
		// Players retry playlists themselves; retrying long here as well would
		// only delay their error message.
		retryWindow: min(12*time.Second, timeout*2/5), playlistWindow: min(4*time.Second, timeout*2/5),
		headerTimeout: 10 * time.Second, stallTimeout: 5 * time.Second,
		capacity: capacity, ctx: ctx, slots: make(chan struct{}, concurrency),
		cache: make(map[string]*list.Element), lru: list.New(), flights: make(map[string]*flight)}
}

// Shared downloads belong to the service, so one disconnected player cannot
// cancel the segment that another player (or prefetch worker) is waiting for.
func (f *fetcher) get(ctx context.Context, u *url.URL, playlist bool) (*fetchResult, error) {
	if u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, errors.New("invalid upstream HTTP URL")
	}
	key := u.String()
	if playlist {
		key = "playlist:" + key
	}
	f.mu.Lock()
	if el := f.cache[key]; el != nil {
		item := el.Value.(*cacheItem)
		if time.Now().Before(item.expires) {
			f.lru.MoveToFront(el)
			f.hits.Add(1)
			f.mu.Unlock()
			return item.value, nil
		}
		f.remove(el)
	}
	pending := f.flights[key]
	if pending == nil {
		pending = &flight{done: make(chan struct{})}
		f.flights[key] = pending
		go f.fill(key, u, playlist, pending)
	}
	f.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-pending.done:
		return pending.value, pending.err
	}
}

func (f *fetcher) remove(el *list.Element) {
	item := el.Value.(*cacheItem)
	delete(f.cache, item.key)
	f.used -= int64(len(item.value.body))
	f.lru.Remove(el)
}

// invalidate forces the next lookup past the cache. In particular, reissuing
// the same master URL must still contact the CDN to renew its session cookie.
func (f *fetcher) invalidate(u *url.URL, playlist bool) {
	if u == nil {
		return
	}
	key := u.String()
	if playlist {
		key = "playlist:" + key
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if el := f.cache[key]; el != nil {
		f.remove(el)
	}
}

func (f *fetcher) fill(key string, u *url.URL, playlist bool, pending *flight) {
	ctx, cancel := context.WithTimeout(f.ctx, f.timeout)
	defer cancel()
	pending.value, pending.err = f.download(ctx, u, playlist)
	f.mu.Lock()
	defer f.mu.Unlock()
	if pending.err != nil {
		f.errors.Add(1)
		f.lastErrorAt, f.lastError = time.Now(), pending.err.Error()
	} else {
		f.lastSuccess = pending.value.loaded
	}
	if pending.err == nil && int64(len(pending.value.body)) <= f.capacity {
		ttl := 90 * time.Second
		if playlist {
			ttl = 700 * time.Millisecond
		}
		for el := f.lru.Back(); el != nil; {
			previous := el.Prev()
			if time.Now().After(el.Value.(*cacheItem).expires) {
				f.remove(el)
			}
			el = previous
		}
		for f.used+int64(len(pending.value.body)) > f.capacity && f.lru.Len() > 0 {
			f.remove(f.lru.Back())
		}
		item := &cacheItem{key: key, value: pending.value, expires: time.Now().Add(ttl)}
		f.cache[key] = f.lru.PushFront(item)
		f.used += int64(len(item.value.body))
	}
	delete(f.flights, key)
	close(pending.done)
}

// The TV app reports a playlist error after four failed loads, and its watchdog
// fires after 45 seconds. A hung proxy should be reported before that.
const playlistHeaderTimeout = 6 * time.Second

// retryDelay doubles from 150 ms up to 2 s.
func retryDelay(attempt int) time.Duration {
	return min(150*time.Millisecond<<min(attempt, 6), 2*time.Second)
}

// download retries temporary failures at least f.retries times, and longer
// while the outage is short enough for the player's buffer to hide it. For
// playlists the window is a hard limit.
func (f *fetcher) download(ctx context.Context, u *url.URL, playlist bool) (*fetchResult, error) {
	start, window := time.Now(), f.retryWindow
	if playlist {
		window = f.playlistWindow
	}
	for attempt := 0; ; attempt++ {
		result, temporary, err := f.attempt(ctx, u, playlist)
		if err == nil || !temporary || ctx.Err() != nil {
			return result, err
		}
		delay := retryDelay(attempt)
		var status *upstreamError
		limited := errors.As(err, &status) && status.status == http.StatusTooManyRequests
		late := time.Since(start)+delay >= window
		if (attempt >= f.retries && (f.retries == 0 || limited || late)) || (playlist && late) {
			return nil, err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, err
		case <-timer.C:
		}
		f.retryCount.Add(1)
	}
}

// progressReader postpones the stall timer whenever data arrives.
type progressReader struct {
	io.Reader
	timer *time.Timer
	stall time.Duration
}

func (r *progressReader) Read(buffer []byte) (int, error) {
	n, err := r.Reader.Read(buffer)
	if n > 0 {
		r.timer.Reset(r.stall)
	}
	return n, err
}

// attempt makes one request. It holds a download slot only while the request
// runs, so objects waiting for their next retry do not block the others.
func (f *fetcher) attempt(parent context.Context, u *url.URL, playlist bool) (_ *fetchResult, temporary bool, _ error) {
	select {
	case f.slots <- struct{}{}:
		defer func() { <-f.slots }()
	case <-parent.Done():
		return nil, false, parent.Err()
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	headerTimeout := f.headerTimeout
	if playlist {
		headerTimeout = min(headerTimeout, playlistHeaderTimeout)
	}
	timer := time.AfterFunc(headerTimeout, cancel)
	defer timer.Stop()
	stalled := func() bool { return ctx.Err() != nil && parent.Err() == nil }
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, false, errors.New("cannot construct upstream request")
	}
	applyUpstreamHeaders(request)
	start := time.Now()
	f.requests.Add(1)
	response, err := f.client.Do(request)
	if err != nil {
		if parent.Err() != nil {
			return nil, false, parent.Err()
		}
		if stalled() {
			return nil, true, errors.New("upstream did not answer in time")
		}
		return nil, true, upstreamConnectionError(err)
	}
	defer response.Body.Close()
	if status := response.StatusCode; status != http.StatusOK {
		return nil, status == 408 || status == 429 || status >= 500, &upstreamError{status: status}
	}
	limit := f.maxBytes
	if playlist {
		limit = 2 << 20
	}
	timer.Reset(f.stallTimeout)
	body, readErr := io.ReadAll(&progressReader{io.LimitReader(response.Body, limit+1), timer, f.stallTimeout})
	f.elapsedMS.Add(uint64(time.Since(start).Milliseconds()))
	if int64(len(body)) > limit {
		return nil, false, errors.New("upstream object exceeds configured size limit")
	}
	if readErr != nil {
		if stalled() {
			return nil, true, errors.New("upstream stopped sending data")
		}
		return nil, true, errors.New("upstream returned an incomplete object")
	}
	f.bytes.Add(uint64(len(body)))
	return &fetchResult{body: body, contentType: response.Header.Get("Content-Type"), finalURL: response.Request.URL, loaded: time.Now()}, false, nil
}

// statsTime is empty for events that have not happened yet.
func statsTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (f *fetcher) stats() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return map[string]any{"upstream_requests": f.requests.Load(), "cache_hits": f.hits.Load(),
		"fetch_errors": f.errors.Load(), "retries": f.retryCount.Load(), "downloaded_bytes": f.bytes.Load(),
		"download_time_ms": f.elapsedMS.Load(), "cache_bytes": f.used, "cache_entries": f.lru.Len(), "in_flight": len(f.flights),
		"last_success": statsTime(f.lastSuccess), "last_error_at": statsTime(f.lastErrorAt), "last_error": f.lastError}
}
