package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func writeSourceResponse(w http.ResponseWriter, rawURL string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"code": 200,
		"data": map[string]any{"stream_url": rawURL, "stream_type": "video", "protocol": "hls", "expire_time": time.Now().Add(time.Hour).Unix()},
	})
}

func TestSourceResolverOfficialPOSTCacheAndForce(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/app/public/live/stream/C" {
			t.Errorf("unexpected source request: %s %s", req.Method, req.URL.Path)
		}
		if req.Header.Get("Referer") == "" || req.Header.Get("Origin") == "" || req.Header.Get("User-Agent") == "" {
			t.Error("missing upstream browser headers")
		}
		n := calls.Add(1)
		writeSourceResponse(w, fmt.Sprintf("https://cdn.example/live.m3u8?token=%d", n))
	}))
	defer srv.Close()
	r := NewSourceResolver(srv.Client(), srv.URL+"/tc/live/C", "")
	u, err := r.Resolve(context.Background(), false)
	if err != nil || u.Query().Get("token") != "1" {
		t.Fatalf("initial resolve = %v, %v", u, err)
	}
	u.Host = "mutated.example"
	u, err = r.Resolve(context.Background(), false)
	if err != nil || u.Host != "cdn.example" || calls.Load() != 1 {
		t.Fatalf("cache was not isolated: %v, %v, calls=%d", u, err, calls.Load())
	}
	u, err = r.Resolve(context.Background(), true)
	if err != nil || u.Query().Get("token") != "2" || calls.Load() != 2 {
		t.Fatalf("force refresh = %v, %v, calls=%d", u, err, calls.Load())
	}
}

func TestSourceResolverConcurrentRefreshAndCanceledWaiter(t *testing.T) {
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-release
		writeSourceResponse(w, "https://cdn.example/live.m3u8")
	}))
	defer srv.Close()
	r := NewSourceResolver(srv.Client(), srv.URL+"/tc/live/C", "")
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := r.Resolve(context.Background(), true); err != nil {
			t.Errorf("first resolve: %v", err)
		}
	}()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Resolve(ctx, true); err != context.Canceled {
		t.Errorf("canceled waiter = %v", err)
	}
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.Resolve(context.Background(), false); err != nil {
				t.Errorf("concurrent resolve: %v", err)
			}
		}()
	}
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Errorf("concurrent lookups made %d API requests", calls.Load())
	}
}

func TestSourceResolverRespectsTokenExpiry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		writeSourceResponse(w, fmt.Sprintf("https://cdn.example/live.m3u8?hdnea=st=1~exp=%d~hmac=private", time.Now().Add(80*time.Second).Unix()))
	}))
	defer srv.Close()
	r := NewSourceResolver(srv.Client(), srv.URL+"/tc/live/C", "")
	if _, err := r.Resolve(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if remaining := time.Until(r.expires); remaining < 45*time.Second || remaining > 51*time.Second {
		t.Fatalf("token refresh margin is incorrect: %s", remaining)
	}
}

func TestSourceResolverRejectsAPIProblemsWithoutLeakingSecrets(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"HTTP", "private-token", "HTTP 403", http.StatusForbidden},
		{"application", `{"code":10005,"message":"private-token"}`, "code 10005", http.StatusOK},
		{"invalidJSON", `private-token`, "invalid JSON", http.StatusOK},
		{"missingURL", `{"code":200,"data":{}}`, "stream_url", http.StatusOK},
		{"invalidURL", `{"code":200,"data":{"stream_url":"ftp://private-token/path"}}`, "stream_url", http.StatusOK},
		{"geo", `{"code":200,"data":{"geo_blocked":true,"stream_url":"https://cdn.example/private-token"}}`, "unavailable", http.StatusOK},
		{"audio", `{"code":200,"data":{"stream_type":"audio","stream_url":"https://cdn.example/private-token"}}`, "audio-only", http.StatusOK},
		{"audioFlag", `{"code":200,"data":{"is_audio_only":1,"stream_url":"https://cdn.example/private-token"}}`, "audio-only", http.StatusOK},
		{"protocol", `{"code":200,"data":{"protocol":"dash","stream_url":"https://cdn.example/private-token"}}`, "non-HLS", http.StatusOK},
		{"tooLarge", strings.Repeat("private-token", 100000), "exceeds", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			r := NewSourceResolver(srv.Client(), srv.URL+"/tc/live/C", "")
			_, err := r.Resolve(context.Background(), false)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private-token") {
				t.Fatalf("error = %v, want %q without secret", err, tc.want)
			}
		})
	}
}

func TestSourceResolverOverrideAndValidation(t *testing.T) {
	r := NewSourceResolver(nil, "", "https://cdn.example/live.m3u8?token=keep")
	for _, force := range []bool{false, true} {
		u, err := r.Resolve(context.Background(), force)
		if err != nil || u.Query().Get("token") != "keep" {
			t.Fatalf("override = %v, %v", u, err)
		}
	}
	for _, raw := range []string{"", "/relative.m3u8", "ftp://cdn.example/live", "https://user:private-token@cdn.example/live", "https://cdn.example/live#fragment"} {
		if _, err := parseSourceURL(raw); err == nil {
			t.Errorf("accepted invalid source %q", raw)
		}
	}
}

func TestSourceResolverRefreshFailureDoesNotReplaceCachedURL(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if calls.Add(1) > 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeSourceResponse(w, "https://cdn.example/live.m3u8")
	}))
	defer srv.Close()
	r := NewSourceResolver(srv.Client(), srv.URL+"/tc/live/C", "")
	if _, err := r.Resolve(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve(context.Background(), true); err == nil {
		t.Fatal("expected failed force refresh")
	}
	if u, err := r.Resolve(context.Background(), false); err != nil || u.Host != "cdn.example" {
		t.Fatalf("previous valid source lost after refresh failure: %v, %v", u, err)
	}
}
