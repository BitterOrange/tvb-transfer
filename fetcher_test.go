package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fetcherTestURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func fetcherForTest(t *testing.T, client *http.Client, retries int, capacity int64) *fetcher {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return newFetcher(ctx, client, 3*time.Second, retries, 4, capacity)
}

func TestFetcherConcurrentDownloadsAreShared(t *testing.T) {
	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		select {
		case <-release:
			fmt.Fprint(w, "complete segment")
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	f := fetcherForTest(t, server.Client(), 0, 1024)
	u := fetcherTestURL(t, server.URL+"/segment.ts")
	const clients = 20
	start := make(chan struct{})
	errorsFound := make(chan error, clients)
	var wg sync.WaitGroup
	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			result, err := f.get(context.Background(), u, false)
			if err == nil && string(result.body) != "complete segment" {
				err = fmt.Errorf("unexpected segment: %q", result.body)
			}
			errorsFound <- err
		}()
	}
	close(start)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("upstream download did not start")
	}
	close(release)
	wg.Wait()
	close(errorsFound)
	for err := range errorsFound {
		if err != nil {
			t.Error(err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream requests = %d, want 1 shared download", got)
	}
}

func TestFetcherRetriesTransientStatusAndTruncatedBody(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			http.Error(w, "temporary failure", http.StatusInternalServerError)
		case 2:
			w.Header().Set("Content-Length", "100")
			fmt.Fprint(w, "partial")
		default:
			fmt.Fprint(w, "whole segment")
		}
	}))
	defer server.Close()
	f := fetcherForTest(t, server.Client(), 2, 1024)
	u := fetcherTestURL(t, server.URL+"/retry.ts")
	for i := 0; i < 2; i++ {
		result, err := f.get(context.Background(), u, false)
		if err != nil {
			t.Fatal(err)
		}
		if string(result.body) != "whole segment" {
			t.Fatalf("partial or error response was served: %q", result.body)
		}
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("upstream requests = %d, want 3 including two retries and a cache hit", got)
	}
	if got := f.retryCount.Load(); got != 2 {
		t.Fatalf("recorded retries = %d, want 2", got)
	}
}

func TestFetcherNeverCachesIncompleteObject(t *testing.T) {
	var healthy atomic.Bool
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !healthy.Load() {
			w.Header().Set("Content-Length", "50")
			fmt.Fprint(w, "broken")
			return
		}
		fmt.Fprint(w, "recovered")
	}))
	defer server.Close()
	f := fetcherForTest(t, server.Client(), 0, 1024)
	u := fetcherTestURL(t, server.URL+"/broken.ts")
	if _, err := f.get(context.Background(), u, false); err == nil {
		t.Fatal("truncated body was accepted")
	}
	f.mu.Lock()
	entries, used := len(f.cache), f.used
	f.mu.Unlock()
	if entries != 0 || used != 0 {
		t.Fatalf("failed download cached: entries=%d bytes=%d", entries, used)
	}
	healthy.Store(true)
	result, err := f.get(context.Background(), u, false)
	if err != nil || string(result.body) != "recovered" {
		t.Fatalf("recovery failed: result=%v error=%v", result, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected a fresh request after failure, got %d", calls.Load())
	}
}

func TestFetcherPreservesRedirectBaseAndRequiredHeaders(t *testing.T) {
	var finalHeaders http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/nested/live.m3u8?token=opaque", http.StatusFound)
			return
		}
		finalHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		fmt.Fprint(w, "#EXTM3U\nsegment.ts\n")
	}))
	defer server.Close()
	f := fetcherForTest(t, server.Client(), 0, 1024)
	result, err := f.get(context.Background(), fetcherTestURL(t, server.URL+"/start"), true)
	if err != nil {
		t.Fatal(err)
	}
	if want := server.URL + "/nested/live.m3u8?token=opaque"; result.finalURL.String() != want {
		t.Fatalf("base URL = %q, want redirected URL %q", result.finalURL, want)
	}
	if result.contentType != "application/vnd.apple.mpegurl" {
		t.Fatalf("content type = %q", result.contentType)
	}
	for key, want := range map[string]string{
		"User-Agent": userAgent,
		"Referer":    "https://news.tvb.com/",
		"Origin":     "https://news.tvb.com",
	} {
		if got := finalHeaders.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestFetcherRejectsOversizedObjectsWithoutCaching(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, "12345")
	}))
	defer server.Close()
	f := fetcherForTest(t, server.Client(), 2, 1024)
	f.maxBytes = 4
	_, err := f.get(context.Background(), fetcherTestURL(t, server.URL), false)
	if err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("oversized object error = %v", err)
	}
	f.mu.Lock()
	entries, used := len(f.cache), f.used
	f.mu.Unlock()
	if entries != 0 || used != 0 {
		t.Fatalf("oversized object cached: entries=%d bytes=%d", entries, used)
	}
	if calls.Load() != 1 {
		t.Fatalf("permanent size-limit error retried %d times", calls.Load())
	}
}

func TestFetcherCanceledWaiterDoesNotCancelSharedDownload(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			fmt.Fprint(w, "shared segment")
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	f := fetcherForTest(t, server.Client(), 0, 1024)
	u := fetcherTestURL(t, server.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan error, 1)
	go func() {
		_, err := f.get(ctx, u, false)
		first <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("upstream download did not start")
	}
	second := make(chan error, 1)
	go func() {
		result, err := f.get(context.Background(), u, false)
		if err == nil && string(result.body) != "shared segment" {
			err = fmt.Errorf("second waiter received %q", result.body)
		}
		second <- err
	}()
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Errorf("canceled waiter error = %v", err)
	}
	close(release)
	if err := <-second; err != nil {
		t.Fatalf("remaining waiter lost its shared download: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("shared download restarted after cancellation: %d requests", calls.Load())
	}
}

func TestFetcherCacheEvictsLeastRecentlyUsedToStayBounded(t *testing.T) {
	var mu sync.Mutex
	calls := make(map[string]int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls[r.URL.Path]++
		mu.Unlock()
		fmt.Fprint(w, "1234")
	}))
	defer server.Close()
	f := fetcherForTest(t, server.Client(), 0, 8)
	for _, name := range []string{"a", "b", "a", "c"} {
		if _, err := f.get(context.Background(), fetcherTestURL(t, server.URL+"/"+name), false); err != nil {
			t.Fatal(err)
		}
	}
	f.mu.Lock()
	entries, used := len(f.cache), f.used
	_, aPresent := f.cache[server.URL+"/a"]
	_, bPresent := f.cache[server.URL+"/b"]
	f.mu.Unlock()
	if entries != 2 || used != 8 || !aPresent || bPresent {
		t.Fatalf("LRU state: entries=%d bytes=%d a=%v b=%v", entries, used, aPresent, bPresent)
	}
	if _, err := f.get(context.Background(), fetcherTestURL(t, server.URL+"/b"), false); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	bCalls := calls["/b"]
	mu.Unlock()
	if bCalls != 2 {
		t.Fatalf("evicted segment fetched %d times, want 2", bCalls)
	}
}

func TestFetcherLivePlaylistExpiresQuickly(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:%d\n", calls.Add(1))
	}))
	defer server.Close()
	f := fetcherForTest(t, server.Client(), 0, 1024)
	u := fetcherTestURL(t, server.URL+"/live.m3u8")
	first, err := f.get(context.Background(), u, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.get(context.Background(), u, true); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("playlist was not briefly shared from cache")
	}
	f.mu.Lock()
	entry := f.cache["playlist:"+u.String()].Value.(*cacheItem)
	ttl := entry.expires.Sub(first.loaded)
	entry.expires = time.Now().Add(-time.Millisecond)
	f.mu.Unlock()
	if ttl <= 0 || ttl > time.Second {
		t.Fatalf("playlist TTL = %s, want at most one second", ttl)
	}
	second, err := f.get(context.Background(), u, true)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || string(first.body) == string(second.body) {
		t.Fatalf("expired playlist was not refreshed: calls=%d body=%q", calls.Load(), second.body)
	}
}
