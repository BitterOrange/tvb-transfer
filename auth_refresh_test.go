package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestUpstreamConnectionErrorRetainsCauseWithoutSignedURLs(t *testing.T) {
	problem := &url.Error{Op: "Get", URL: "https://cdn.example/master?secret=private-token",
		Err: errors.New("TLS handshake failed while contacting https://redirect.example/live?secret=private-token")}
	got := upstreamConnectionError(problem).Error()
	if !strings.Contains(got, "TLS handshake failed") || strings.Contains(got, "private-token") || strings.Contains(got, "https://") {
		t.Fatalf("unexpected sanitized diagnostic: %s", got)
	}
}

// Hold the fixture's master in cache to make refresh behavior independent of
// machine speed: the test must exercise invalidation, not normal TTL expiry.
func retainAuthTestRoot(t *testing.T, r *relay, root *url.URL) {
	t.Helper()
	r.fetch.mu.Lock()
	defer r.fetch.mu.Unlock()
	entry := r.fetch.cache["playlist:"+root.String()]
	if entry == nil {
		t.Fatal("fixture master was not cached")
	}
	entry.Value.(*cacheItem).expires = time.Now().Add(time.Hour)
}

func TestRelaySameSourceURLRefreshesCachedMasterCookie(t *testing.T) {
	var apiCalls, masterCalls, rejected atomic.Int32
	var upstreamURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/app/public/live/stream/C":
			apiCalls.Add(1)
			// Real source APIs can reissue exactly the same signed master URL.
			writeSourceResponse(w, upstreamURL+"/master.m3u8")
		case "/master.m3u8":
			masterCalls.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "hdntl", Value: "valid", Path: "/"})
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=2000000\nmedia.m3u8\n")
		case "/media.m3u8":
			cookie, err := req.Cookie("hdntl")
			if err != nil || cookie.Value != "valid" {
				rejected.Add(1)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:8\n#EXTINF:8,\nsegment.ts\n")
		default:
			http.NotFound(w, req)
		}
	}))
	defer upstream.Close()
	upstreamURL = upstream.URL
	resolver := NewSourceResolver(upstream.Client(), upstream.URL+"/tc/live/C", "")
	r, server := serverTestRelay(t, upstream, resolver, serverTestConfig())
	response, master := serverTestRequest(t, server, http.MethodGet, "/live.m3u8", nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("initial master: %d %s", response.StatusCode, master)
	}
	root, _ := url.Parse(upstream.URL + "/master.m3u8")
	retainAuthTestRoot(t, r, root)
	r.fetch.client.Jar.SetCookies(root, []*http.Cookie{{Name: "hdntl", Path: "/", MaxAge: -1}})
	// Clock discovery may warm this child; force a new upstream request.
	child, _ := url.Parse(upstream.URL + "/media.m3u8")
	r.fetch.invalidate(child, true)
	response, body := serverTestRequest(t, server, http.MethodGet, serverTestPlainURI(t, master), nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("cached root did not renew cookie after same-URL refresh: %d %s", response.StatusCode, body)
	}
	if apiCalls.Load() != 2 || masterCalls.Load() != 2 || rejected.Load() != 1 {
		t.Fatalf("expected one source+master renewal: API=%d master=%d rejected=%d", apiCalls.Load(), masterCalls.Load(), rejected.Load())
	}
}

func TestRelayAssetRefreshesCookieOnceForFixedSource(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		alwaysReject  bool
		invalidMaster bool
		wantStatus    int
		wantAssets    int32
	}{
		{"recover403", http.StatusForbidden, false, false, http.StatusOK, 2},
		{"recover401", http.StatusUnauthorized, false, false, http.StatusOK, 2},
		{"permanent403", http.StatusForbidden, true, false, http.StatusBadGateway, 2},
		{"invalidMaster", http.StatusForbidden, false, true, http.StatusBadGateway, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var masterCalls, assetCalls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/master.m3u8" {
					if masterCalls.Add(1) > 1 && tc.invalidMaster {
						fmt.Fprint(w, "<html>unavailable</html>")
						return
					}
					http.SetCookie(w, &http.Cookie{Name: "hdntl", Value: "valid", Path: "/"})
					fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:8\n#EXTINF:8,\nsegment.ts\n")
					return
				}
				assetCalls.Add(1)
				cookie, err := req.Cookie("hdntl")
				if err != nil || cookie.Value != "valid" || tc.alwaysReject {
					w.WriteHeader(tc.status)
					return
				}
				fmt.Fprint(w, "whole segment")
			}))
			defer upstream.Close()
			// A fixed -source URL must still be able to renew CDN cookies.
			r, server := serverTestRelay(t, upstream, nil, serverTestConfig())
			response, master := serverTestRequest(t, server, http.MethodGet, "/live.m3u8", nil)
			if response.StatusCode != http.StatusOK {
				t.Fatalf("initial master: %d %s", response.StatusCode, master)
			}
			root, _ := url.Parse(upstream.URL + "/master.m3u8")
			retainAuthTestRoot(t, r, root)
			r.fetch.client.Jar.SetCookies(root, []*http.Cookie{{Name: "hdntl", Path: "/", MaxAge: -1}})
			response, body := serverTestRequest(t, server, http.MethodGet, serverTestPlainURI(t, master), nil)
			if response.StatusCode != tc.wantStatus {
				t.Fatalf("asset status=%d body=%s; want %d", response.StatusCode, body, tc.wantStatus)
			}
			if response.StatusCode == http.StatusOK && body != "whole segment" {
				t.Fatalf("bad segment: %q", body)
			}
			if masterCalls.Load() != 2 || assetCalls.Load() != tc.wantAssets {
				t.Fatalf("refresh must retry at most once: master=%d asset=%d", masterCalls.Load(), assetCalls.Load())
			}
		})
	}
}
