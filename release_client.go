package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	mathrand "math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	releaseRepository    = "https://github.com/BitterOrange/tvb-transfer"
	releaseCheckInterval = 24 * time.Hour
	maxChecksumBytes     = 64 << 10
	maxArchiveBytes      = 128 << 20
	maxProgramBytes      = 256 << 20
)

// releaseKeyPEM is the public half of the key that signs the TV app. The
// release workflow signs SHA256SUMS.txt with it after the owner approved.
//
//go:embed release-key.pub
var releaseKeyPEM []byte

var releaseVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})$`)

// compareVersions orders versions such as 1.2.3. ok is false if either is not
// a release version.
func compareVersions(a, b string) (order int, ok bool) {
	left, right := releaseVersionPattern.FindStringSubmatch(a), releaseVersionPattern.FindStringSubmatch(b)
	if left == nil || right == nil {
		return 0, false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(left[i])
		y, _ := strconv.Atoi(right[i])
		if x != y {
			if x < y {
				return -1, true
			}
			return 1, true
		}
	}
	return 0, true
}

// releaseClient finds and downloads releases through the configured proxy.
type releaseClient struct {
	repository string
	client     *http.Client
	key        []byte
	retryDelay time.Duration

	mu     sync.Mutex
	latest string
}

func newReleaseClient(proxyURL *url.URL) *releaseClient {
	return &releaseClient{repository: releaseRepository, key: releaseKeyPEM, retryDelay: 3 * time.Second,
		client: &http.Client{Transport: newUpstreamTransport(proxyURL)}}
}

// latestVersion reads the target of the "latest release" redirect, which
// unlike the GitHub API has no low rate limit.
func (r *releaseClient) latestVersion(ctx context.Context) (string, error) {
	client := *r.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.repository+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	_, tag, found := strings.Cut(response.Header.Get("Location"), "/releases/tag/v")
	if !found || !releaseVersionPattern.MatchString(tag) {
		return "", fmt.Errorf("GitHub did not name a latest release (HTTP %d)", response.StatusCode)
	}
	return tag, nil
}

func (r *releaseClient) download(ctx context.Context, wanted, name string, limit int64) ([]byte, error) {
	var err error
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(r.retryDelay):
			}
		}
		var body []byte
		var permanent bool
		if body, permanent, err = r.downloadOnce(ctx, wanted, name, limit); err == nil {
			return body, nil
		}
		if permanent {
			break
		}
	}
	return nil, fmt.Errorf("download %s: %w", name, err)
}

func (r *releaseClient) downloadOnce(ctx context.Context, wanted, name string, limit int64) (body []byte, permanent bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	client := *r.client
	client.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if request.URL.Scheme != "https" || len(via) >= 5 {
			return errors.New("unexpected redirect")
		}
		return nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.repository+"/releases/download/v"+wanted+"/"+name, nil)
	if err != nil {
		return nil, true, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, false, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, response.StatusCode == http.StatusNotFound, fmt.Errorf("HTTP %d", response.StatusCode)
	}
	body, err = io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(body)) > limit {
		return nil, true, errors.New("the file is unexpectedly large")
	}
	return body, false, nil
}

// program downloads the program of one release for one platform. It returns
// nothing unless the signature and the checksum are right.
func (r *releaseClient) program(ctx context.Context, wanted, goos, goarch string) ([]byte, error) {
	folder := "tvb-transfer-" + goos + "-" + goarch
	archive, member := folder+".tar.gz", folder+"/tvb-transfer"
	if goos == "windows" {
		archive, member = folder+".zip", member+".exe"
	}
	sums, err := r.download(ctx, wanted, "SHA256SUMS.txt", maxChecksumBytes)
	if err != nil {
		return nil, err
	}
	signature, err := r.download(ctx, wanted, "SHA256SUMS.txt.sig", maxChecksumBytes)
	if err != nil {
		return nil, fmt.Errorf("%w (releases before 1.2.0 are not signed and cannot be installed this way)", err)
	}
	if err := verifyReleaseSignature(r.key, sums, signature); err != nil {
		return nil, err
	}
	want, err := releaseChecksum(sums, archive)
	if err != nil {
		return nil, err
	}
	body, err := r.download(ctx, wanted, archive, maxArchiveBytes)
	if err != nil {
		return nil, err
	}
	if got := sha256.Sum256(body); got != want {
		return nil, fmt.Errorf("%s is damaged: its checksum does not match the signed list", archive)
	}
	if goos == "windows" {
		return readZipMember(body, member)
	}
	return readTarMember(body, member)
}

func verifyReleaseSignature(keyPEM, message, signature []byte) error {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return errors.New("the built-in release key is damaged")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return fmt.Errorf("the built-in release key is damaged: %w", err)
	}
	key, ok := parsed.(*rsa.PublicKey)
	if !ok {
		return errors.New("the built-in release key has an unexpected type")
	}
	digest := sha256.Sum256(message)
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) != nil {
		return errors.New("the release signature is wrong; nothing was installed")
	}
	return nil
}

// releaseChecksum finds name in sha256sum output.
func releaseChecksum(sums []byte, name string) (sum [sha256.Size]byte, err error) {
	for _, line := range strings.Split(string(sums), "\n") {
		digest, file, found := strings.Cut(strings.TrimRight(line, "\r"), "  ")
		if !found || file != name {
			continue
		}
		decoded, err := hex.DecodeString(digest)
		if err != nil || len(decoded) != len(sum) {
			break
		}
		copy(sum[:], decoded)
		return sum, nil
	}
	return sum, fmt.Errorf("the signed list has no valid checksum for %s", name)
}

func readProgram(reader io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(reader, maxProgramBytes+1))
	if err == nil && (len(body) == 0 || len(body) > maxProgramBytes) {
		err = errors.New("the program in the archive has an unexpected size")
	}
	return body, err
}

func readTarMember(body []byte, name string) ([]byte, error) {
	compressed, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	archive := tar.NewReader(compressed)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("the archive does not contain %s", name)
		}
		if err != nil {
			return nil, err
		}
		if header.Name == name && header.Typeflag == tar.TypeReg {
			return readProgram(archive)
		}
	}
}

func readZipMember(body []byte, name string) ([]byte, error) {
	archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return nil, err
	}
	for _, file := range archive.File {
		if file.Name == name && file.Mode().IsRegular() {
			reader, err := file.Open()
			if err != nil {
				return nil, err
			}
			defer reader.Close()
			return readProgram(reader)
		}
	}
	return nil, fmt.Errorf("the archive does not contain %s", name)
}

// watch looks for a newer release once a day and mentions each one once.
func (r *releaseClient) watch(ctx context.Context) {
	delay := 5*time.Minute + mathrand.N(25*time.Minute)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = releaseCheckInterval
		checkCtx, cancel := context.WithTimeout(ctx, time.Minute)
		latest, err := r.latestVersion(checkCtx)
		cancel()
		if err != nil {
			continue // Not worth a log line; the next check follows tomorrow.
		}
		r.mu.Lock()
		known := r.latest == latest
		r.latest = latest
		r.mu.Unlock()
		if !known && r.available() != "" {
			log.Printf(`version %s is available (running %s); install it with "tvb-transfer update"`, latest, version)
		}
	}
}

// available returns the newer version found by watch, or "".
func (r *releaseClient) available() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if order, ok := compareVersions(version, r.latest); ok && order < 0 {
		return r.latest
	}
	return ""
}
