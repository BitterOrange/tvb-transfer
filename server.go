package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

type relay struct {
	ctx             context.Context
	resolver        *SourceResolver
	fetch           *fetcher
	guard           *clientGuard // nil without the public listener
	certificates    *certManager // nil when the program does not renew the certificate
	releases        *releaseClient
	cfg             config
	secret          [32]byte
	prefetchQueue   chan *url.URL
	prefetchMu      sync.Mutex
	prefetchPending map[string]bool
}

func newRelay(ctx context.Context, client *http.Client, resolver *SourceResolver, cfg config) *relay {
	r := &relay{ctx: ctx, resolver: resolver, cfg: cfg,
		fetch:         newFetcher(ctx, client, cfg.timeout, cfg.retries, cfg.concurrency, cfg.cacheBytes),
		prefetchQueue: make(chan *url.URL, 16), prefetchPending: make(map[string]bool)}
	if _, err := rand.Read(r.secret[:]); err != nil {
		panic("could not initialize relay URL signing")
	}
	if cfg.prefetch > 0 {
		workers := 2
		if cfg.concurrency < 4 {
			workers = 1
		}
		for i := 0; i < workers; i++ {
			go r.prefetchWorker()
		}
	}
	return r
}

func (r *relay) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	localPath := request.URL.Path
	if strings.HasPrefix(localPath, "/hls/") {
		localPath = strings.TrimPrefix(localPath, "/hls")
	}
	switch {
	case localPath == "/":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, "TVB HLS relay\n\nOpen /hls/live.m3u8 in VLC or mpv.\n/stats: transfer counters\n/healthz: process health (not upstream availability)")
	case localPath == "/healthz":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, "ok")
	case localPath == "/stats":
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(r.stats())
	case localPath == "/live.m3u8" || strings.HasPrefix(localPath, "/playlist/"):
		indices, err := playlistIndices(localPath)
		if err != nil {
			http.Error(w, "invalid playlist path", http.StatusBadRequest)
			return
		}
		anchor, err := parseStartQuery(request.URL.Query())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body, prefetch, err := r.manifestWithStart(request.Context(), indices, anchor)
		if err != nil {
			r.fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if request.Method == http.MethodGet {
			r.enqueuePrefetch(prefetch)
			w.Write(body)
		}
	case localPath == "/asset":
		u, err := r.verifyAsset(request.URL.Query())
		if err != nil {
			http.Error(w, "invalid asset signature", http.StatusForbidden)
			return
		}
		result, err := r.getAsset(request.Context(), u)
		if err != nil {
			r.fail(w, err)
			return
		}
		if result.contentType != "" {
			w.Header().Set("Content-Type", result.contentType)
		} else {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		// ServeContent implements HEAD and Range correctly from the complete
		// cached object; a truncated upstream object is never sent to a player.
		w.Header().Set("Cache-Control", "private, max-age=60")
		http.ServeContent(w, request, path.Base(u.Path), time.Time{}, bytes.NewReader(result.body))
	default:
		http.NotFound(w, request)
	}
}

// Challenge at a shared directory so VLC can reuse the master credentials for
// child playlists, keys and segments. The legacy entry exposes only a fixed
// redirect, never a manifest, upstream URL or caller-controlled destination.
func hlsEntryRedirect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.TLS != nil && request.URL.Path == "/live.m3u8" && (request.Method == http.MethodGet || request.Method == http.MethodHead) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.Redirect(w, request, "/hls/live.m3u8", http.StatusFound)
			return
		}
		next.ServeHTTP(w, request)
	})
}

func (r *relay) stats() map[string]any {
	result := r.fetch.stats()
	result["source"] = r.resolver.stats()
	if r.guard != nil {
		result["rejected_clients"] = r.guard.stats()
	}
	result["version"] = version
	if r.certificates != nil {
		result["certificate"] = r.certificates.stats()
	}
	if r.releases != nil {
		if newer := r.releases.available(); newer != "" {
			result["update_available"] = newer
		}
	}
	return result
}

func (r *relay) fail(w http.ResponseWriter, err error) {
	// A player that left is not a failure.
	if !errors.Is(err, context.Canceled) {
		log.Printf("relay request failed: %v", err)
	}
	http.Error(w, "upstream unavailable: "+err.Error(), http.StatusBadGateway)
}

func playlistIndices(localPath string) ([]int, error) {
	if strings.HasPrefix(localPath, "/hls/") {
		localPath = strings.TrimPrefix(localPath, "/hls")
	}
	if localPath == "/live.m3u8" {
		return nil, nil
	}
	if !strings.HasPrefix(localPath, "/playlist/") || !strings.HasSuffix(localPath, ".m3u8") {
		return nil, errors.New("invalid playlist path")
	}
	parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(localPath, "/playlist/"), ".m3u8"), "/")
	if len(parts) > 4 {
		return nil, errors.New("playlist nesting exceeds 4")
	}
	indices := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 255 {
			return nil, errors.New("invalid playlist index")
		}
		indices[i] = n
	}
	return indices, nil
}

func playlistPath(indices []int) string {
	if len(indices) == 0 {
		return "/hls/live.m3u8"
	}
	parts := make([]string, len(indices))
	for i, n := range indices {
		parts[i] = strconv.Itoa(n)
	}
	return "/hls/playlist/" + strings.Join(parts, "/") + ".m3u8"
}

// Playlist routes describe a path through the current master, rather than
// embedding a signed CDN URL. A player thus keeps its local URL when a token
// expires. Both root and child fetches share short-lived playlist caches.
func (r *relay) manifest(ctx context.Context, indices []int) ([]byte, []*url.URL, error) {
	return r.manifestWithStart(ctx, indices, time.Time{})
}

func (r *relay) manifestWithStart(ctx context.Context, indices []int, anchor time.Time) ([]byte, []*url.URL, error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.timeout*2)
	defer cancel()
	for attempt := 0; attempt < 2; attempt++ {
		u, err := r.resolver.Resolve(ctx, attempt > 0)
		if err != nil {
			return nil, nil, err
		}
		if attempt > 0 {
			r.fetch.invalidate(u, true)
		}
		body, prefetch, err := r.walkManifest(ctx, u, indices, anchor)
		var upstream *upstreamError
		if attempt == 0 && errors.As(err, &upstream) && (upstream.status == 401 || upstream.status == 403) {
			continue
		}
		return body, prefetch, err
	}
	return nil, nil, errors.New("upstream authorization refresh failed")
}

// A segment or key can encounter an expired CDN cookie between playlist
// reloads. Reopen the current master to renew it, then retry the asset once.
func (r *relay) getAsset(ctx context.Context, u *url.URL) (*fetchResult, error) {
	result, err := r.fetch.get(ctx, u, false)
	var upstream *upstreamError
	if !errors.As(err, &upstream) || (upstream.status != http.StatusUnauthorized && upstream.status != http.StatusForbidden) {
		return result, err
	}
	root, err := r.resolver.Resolve(ctx, true)
	if err != nil {
		return nil, err
	}
	r.fetch.invalidate(root, true)
	master, err := r.fetch.get(ctx, root, true)
	if err != nil {
		return nil, err
	}
	header, _, _ := strings.Cut(strings.TrimPrefix(string(master.body), "\ufeff"), "\n")
	if strings.TrimSpace(header) != "#EXTM3U" {
		return nil, errors.New("upstream authorization refresh returned an invalid playlist")
	}
	return r.fetch.get(ctx, u, false)
}

func (r *relay) walkManifest(ctx context.Context, u *url.URL, indices []int, anchor time.Time) ([]byte, []*url.URL, error) {
	for depth := 0; depth <= len(indices); depth++ {
		result, err := r.fetch.get(ctx, u, true)
		if err != nil {
			return nil, nil, err
		}
		selected, err := selectQuality(result.body, r.cfg.quality)
		if err != nil {
			return nil, nil, err
		}
		cap := r.cfg.maxBandwidth
		if r.cfg.quality != "" && r.cfg.quality != "auto" {
			cap = 0
		}
		// Apply the cap before selecting the common clock and assigning child
		// indices. Preserve upstream start tags; independent leaf hints are off.
		selected, _, err = rewritePlaylist(selected, result.finalURL, func(u *url.URL, _ bool) string { return u.String() }, cap, 0)
		if err != nil {
			return nil, nil, err
		}
		if depth == 0 && len(indices) == 0 && anchor.IsZero() {
			anchor = r.startAnchor(ctx, selected, result.finalURL)
		}
		var children []*url.URL
		prefix := indices[:depth]
		localize := func(target *url.URL, playlist bool) string {
			if playlist {
				index := len(children)
				children = append(children, target)
				next := append(append([]int(nil), prefix...), index)
				return playlistStartPath(next, anchor)
			}
			return r.assetURL(target)
		}
		body, prefetch, err := rewritePlaylist(selected, result.finalURL, localize, 0, 0)
		if err != nil {
			return nil, nil, err
		}
		if depth == len(indices) {
			if r.cfg.delay > 0 {
				body = preciseStart(body, anchor)
			}
			return body, prefetch, nil
		}
		if indices[depth] >= len(children) {
			return nil, nil, errors.New("upstream playlist structure changed; reopen /hls/live.m3u8")
		}
		u = children[indices[depth]]
	}
	return nil, nil, errors.New("playlist traversal failed")
}

func (r *relay) assetURL(u *url.URL) string {
	encoded := base64.RawURLEncoding.EncodeToString([]byte(u.String()))
	mac := hmac.New(sha256.New, r.secret[:])
	mac.Write([]byte(encoded))
	return "/hls/asset?u=" + encoded + "&sig=" + hex.EncodeToString(mac.Sum(nil))
}

func (r *relay) verifyAsset(query url.Values) (*url.URL, error) {
	encoded, signature := query.Get("u"), query.Get("sig")
	if len(encoded) == 0 || len(encoded) > 16384 {
		return nil, errors.New("invalid asset URL")
	}
	provided, err := hex.DecodeString(signature)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, r.secret[:])
	mac.Write([]byte(encoded))
	if !hmac.Equal(mac.Sum(nil), provided) {
		return nil, errors.New("invalid asset signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	return parseSourceURL(string(raw))
}

func (r *relay) enqueuePrefetch(urls []*url.URL) {
	if r.cfg.prefetch <= 0 {
		return
	}
	if len(urls) > r.cfg.prefetch {
		urls = urls[len(urls)-r.cfg.prefetch:]
	}
	r.prefetchMu.Lock()
	defer r.prefetchMu.Unlock()
	for _, u := range urls {
		key := u.String()
		if r.prefetchPending[key] {
			continue
		}
		select {
		case r.prefetchQueue <- u:
			r.prefetchPending[key] = true
		default:
			return
		}
	}
}

func (r *relay) prefetchWorker() {
	for {
		select {
		case <-r.ctx.Done():
			return
		case u := <-r.prefetchQueue:
			r.getAsset(r.ctx, u)
			r.prefetchMu.Lock()
			delete(r.prefetchPending, u.String())
			r.prefetchMu.Unlock()
		}
	}
}
