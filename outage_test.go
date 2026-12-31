package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetcherRidesOutShortProxyOutage(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "segment") }))
	defer origin.Close()
	// Refuse connections the way a restarting proxy does.
	back := time.Now().Add(1200 * time.Millisecond)
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if time.Now().Before(back) {
			return nil, errors.New("connection refused")
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}}
	defer transport.CloseIdleConnections()
	f := newFetcher(context.Background(), &http.Client{Transport: transport}, 30*time.Second, 2, 1, 1024)
	// More objects than download slots: waiting must not occupy a slot.
	done := make(chan error, 3)
	for i := 0; i < cap(done); i++ {
		u := fetcherTestURL(t, fmt.Sprintf("%s/%d.ts", origin.URL, i))
		go func() { _, err := f.get(context.Background(), u, false); done <- err }()
	}
	for i := 0; i < cap(done); i++ {
		if err := <-done; err != nil {
			t.Errorf("short outage reached the player: %v", err)
		}
	}
}

func TestFetcherGivesUpAfterRetryWindow(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer origin.Close()
	f := newFetcher(context.Background(), origin.Client(), 30*time.Second, 1, 1, 1024)
	f.retryWindow = time.Second
	start := time.Now()
	_, err := f.get(context.Background(), fetcherTestURL(t, origin.URL+"/a.ts"), false)
	var status *upstreamError
	if !errors.As(err, &status) || time.Since(start) > 2*time.Second || f.requests.Load() < 3 {
		t.Fatalf("err=%v after %s and %d requests", err, time.Since(start), f.requests.Load())
	}
	if stats := f.stats(); stats["last_error"] != "upstream HTTP 502" || stats["last_error_at"] == "" || stats["last_success"] != "" {
		t.Fatalf("stats = %v", stats)
	}
}

func TestFetcherReplacesStalledDownload(t *testing.T) {
	var calls atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1: // Never answers.
			<-r.Context().Done()
		case 2: // Stops halfway.
			w.Header().Set("Content-Length", "10")
			fmt.Fprint(w, "half")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default: // Slow, but it keeps moving for longer than the stall limit.
			for i := 0; i < 10; i++ {
				fmt.Fprint(w, i)
				w.(http.Flusher).Flush()
				time.Sleep(50 * time.Millisecond)
			}
		}
	}))
	defer origin.Close()
	f := newFetcher(context.Background(), origin.Client(), 30*time.Second, 2, 1, 1024)
	f.headerTimeout, f.stallTimeout = 300*time.Millisecond, 300*time.Millisecond
	result, err := f.get(context.Background(), fetcherTestURL(t, origin.URL+"/a.ts"), false)
	if err != nil || string(result.body) != "0123456789" || calls.Load() != 3 {
		t.Fatalf("result=%v err=%v calls=%d", result, err, calls.Load())
	}
}

func outageResolver(t *testing.T, healthy *atomic.Bool, calls *atomic.Int32) *SourceResolver {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if !healthy.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		writeSourceResponse(w, fmt.Sprintf("https://cdn.example/live.m3u8?n=%d", n))
	}))
	t.Cleanup(api.Close)
	r := NewSourceResolver(api.Client(), api.URL+"/tc/live/C", "")
	r.retryDelays = []time.Duration{time.Millisecond}
	return r
}

func waitForRefresh(t *testing.T, r *SourceResolver) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		r.mu.Lock()
		idle := r.flight == nil
		r.mu.Unlock()
		if idle {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("refresh did not finish")
		}
	}
}

func TestSourceResolverKeepsWorkingAddressDuringAPIOutage(t *testing.T) {
	var healthy atomic.Bool
	var calls atomic.Int32
	healthy.Store(true)
	r := outageResolver(t, &healthy, &calls)
	get := func() (*url.URL, error) { return r.Resolve(context.Background(), false) }
	if _, err := get(); err != nil {
		t.Fatal(err)
	}
	healthy.Store(false)
	r.mu.Lock()
	r.expires = time.Now()
	r.mu.Unlock()
	for i := 0; i < 5; i++ {
		if u, err := get(); err != nil || u.Query().Get("n") != "1" {
			t.Fatalf("working address lost: %v, %v", u, err)
		}
		waitForRefresh(t, r)
	}
	if calls.Load() != 3 {
		t.Fatalf("API calls = %d, want 1 and a single failed refresh with one retry", calls.Load())
	}
	if stats := r.stats(); stats["refresh_failures"] != uint64(1) || stats["last_error"] == "" {
		t.Fatalf("stats = %v", stats)
	}
	// An address that has really expired is never handed out.
	r.mu.Lock()
	r.validUntil = time.Now()
	r.mu.Unlock()
	if _, err := get(); err == nil {
		t.Fatal("expired address was used")
	}
	healthy.Store(true)
	if u, err := get(); err != nil || u.Query().Get("n") == "1" {
		t.Fatalf("no recovery: %v, %v", u, err)
	}
}

func TestSourceResolverSurvivesDepartingViewer(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		writeSourceResponse(w, "https://cdn.example/live.m3u8")
	}))
	defer api.Close()
	r := NewSourceResolver(api.Client(), api.URL+"/tc/live/C", "")
	leaving, leave := context.WithCancel(context.Background())
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { _, err := r.Resolve(leaving, false); first <- err }()
	<-entered
	go func() { _, err := r.Resolve(context.Background(), false); second <- err }()
	leave()
	if err := <-first; err != context.Canceled {
		t.Errorf("departing viewer: %v", err)
	}
	close(release)
	if err := <-second; err != nil {
		t.Errorf("remaining viewer lost the stream: %v", err)
	}
}
