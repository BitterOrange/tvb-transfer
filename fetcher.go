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
	client     *http.Client
	timeout    time.Duration
	retries    int
	maxBytes   int64
	capacity   int64
	ctx        context.Context
	slots      chan struct{}
	mu         sync.Mutex
	cache      map[string]*list.Element
	lru        *list.List
	used       int64
	flights    map[string]*flight
	requests   atomic.Uint64
	hits       atomic.Uint64
	errors     atomic.Uint64
	retryCount atomic.Uint64
	bytes      atomic.Uint64
	elapsedMS  atomic.Uint64
}

func newFetcher(ctx context.Context, client *http.Client, timeout time.Duration, retries, concurrency int, capacity int64) *fetcher {
	return &fetcher{client: client, timeout: timeout, retries: retries, maxBytes: 32 << 20,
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
	select {
	case f.slots <- struct{}{}:
		pending.value, pending.err = f.download(ctx, u, playlist)
		<-f.slots
	case <-ctx.Done():
		pending.err = ctx.Err()
	}
	if pending.err != nil {
		f.errors.Add(1)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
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

func (f *fetcher) download(ctx context.Context, u *url.URL, playlist bool) (*fetchResult, error) {
	var last error
	for attempt := 0; attempt <= f.retries; attempt++ {
		if attempt > 0 {
			f.retryCount.Add(1)
			timer := time.NewTimer(time.Duration(150*(1<<uint(attempt-1))) * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, errors.New("cannot construct upstream request")
		}
		applyUpstreamHeaders(request)
		start := time.Now()
		f.requests.Add(1)
		response, err := f.client.Do(request)
		if err != nil {
			last = upstreamConnectionError(err)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			last = &upstreamError{status: response.StatusCode}
			if response.StatusCode != 408 && response.StatusCode != 429 && response.StatusCode < 500 {
				return nil, last
			}
			continue
		}
		limit := f.maxBytes
		if playlist {
			limit = 2 << 20
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, limit+1))
		response.Body.Close()
		f.elapsedMS.Add(uint64(time.Since(start).Milliseconds()))
		if int64(len(body)) > limit {
			return nil, errors.New("upstream object exceeds configured size limit")
		}
		if readErr != nil {
			last = errors.New("upstream returned an incomplete object")
			continue
		}
		f.bytes.Add(uint64(len(body)))
		return &fetchResult{body: body, contentType: response.Header.Get("Content-Type"), finalURL: response.Request.URL, loaded: time.Now()}, nil
	}
	return nil, last
}

func (f *fetcher) stats() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return map[string]any{"upstream_requests": f.requests.Load(), "cache_hits": f.hits.Load(),
		"fetch_errors": f.errors.Load(), "retries": f.retryCount.Load(), "downloaded_bytes": f.bytes.Load(),
		"download_time_ms": f.elapsedMS.Load(), "cache_bytes": f.used, "cache_entries": f.lru.Len(), "in_flight": len(f.flights)}
}
