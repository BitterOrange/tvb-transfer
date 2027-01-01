package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	placeholderServerName = "tvb.example.com"
	defaultDNSResolvers   = "223.5.5.5:53"
)

type config struct {
	listen       string
	proxy        string
	page         string
	source       string
	quality      string
	maxBandwidth int64
	delay        time.Duration
	cacheBytes   int64
	timeout      time.Duration
	retries      int
	concurrency  int
	prefetch     int
	configPath   string
	baseDir      string // relative paths and certificate state live here
	tls          tlsOptions
	auth         authOptions
}

type tlsFileConfig struct {
	Enabled    bool   `json:"enabled"`
	CertFile   string `json:"cert_file"`
	KeyFile    string `json:"key_file"`
	ServerName string `json:"server_name"`
	// AutoRenew only takes effect once "cert setup" stored credentials.
	AutoRenew    bool   `json:"auto_renew"`
	DNSResolvers string `json:"dns_resolvers"`
}

type authFileConfig struct {
	Enabled   bool   `json:"enabled"`
	UsersFile string `json:"users_file"`
}

// Decoding into populated defaults preserves omitted fields and intentional
// zero values, such as prefetch=0, retries=0, and max_bandwidth=0.
type fileConfig struct {
	ListenHost   string         `json:"listen_host"`
	ListenPort   int            `json:"listen_port"`
	Proxy        string         `json:"proxy"`
	Page         string         `json:"page"`
	Source       string         `json:"source"`
	Quality      string         `json:"quality"`
	MaxBandwidth int64          `json:"max_bandwidth"`
	LiveDelay    string         `json:"live_delay"`
	CacheMB      int64          `json:"cache_mb"`
	Timeout      string         `json:"timeout"`
	Retries      int            `json:"retries"`
	Connections  int            `json:"connections"`
	Prefetch     int            `json:"prefetch"`
	TLS          tlsFileConfig  `json:"tls"`
	Auth         authFileConfig `json:"auth"`
	listen       string
	listenSet    bool
}

func defaultFileConfig() fileConfig {
	return fileConfig{ListenHost: "0.0.0.0", ListenPort: 18080,
		Proxy: "http://127.0.0.1:7897", Page: defaultPageURL, Quality: "720p",
		LiveDelay: "30s", CacheMB: 64, Timeout: "30s", Retries: 2, Connections: 6, Prefetch: 4,
		TLS: tlsFileConfig{Enabled: true, CertFile: ".certs/fullchain.pem", KeyFile: ".certs/privkey.pem", ServerName: placeholderServerName,
			AutoRenew: true, DNSResolvers: defaultDNSResolvers},
		Auth: authFileConfig{Enabled: true, UsersFile: ".users.json"}}
}

type configFlags struct {
	path          string
	explicitPath  bool
	probe         bool
	probeSegments int
}

func parseConfig(args []string) (config, bool, int, error) {
	executable, err := os.Executable()
	if err != nil {
		return config{}, false, 0, fmt.Errorf("locate executable for config discovery: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return config{}, false, 0, fmt.Errorf("locate working directory for config discovery: %w", err)
	}
	return parseConfigAt(args, executable, cwd)
}

// Explicit -config wins. Otherwise the executable's neighboring config.json
// wins over the current directory, so a distributed program can be launched
// from any directory. The current-directory fallback supports `go run .`.
func parseConfigAt(args []string, executable, cwd string) (config, bool, int, error) {
	initial := defaultFileConfig()
	options, err := parseConfigFlags(args, &initial)
	if err != nil {
		// In particular, -h works even when a discovered config is malformed.
		return config{}, false, 0, err
	}
	configPath, err := findConfigPath(options.path, options.explicitPath, executable, cwd)
	if err != nil {
		return config{}, false, 0, err
	}
	values := defaultFileConfig()
	if configPath != "" {
		if err := readConfigFile(configPath, &values); err != nil {
			return config{}, false, 0, err
		}
	}
	// Reapply the original command line after loading the file. CLI options
	// retain their original syntax and always override their file counterpart.
	options, err = parseConfigFlags(args, &values)
	if err != nil {
		return config{}, false, 0, err
	}
	cfg, err := validateConfig(values, options.probeSegments)
	cfg.configPath = configPath
	baseDirectory := filepath.Dir(executable)
	if configPath != "" {
		baseDirectory = filepath.Dir(configPath)
	}
	cfg.baseDir = baseDirectory
	cfg.resolvePaths()
	return cfg, options.probe, options.probeSegments, err
}

// resolvePaths makes the certificate and account paths absolute.
func (c *config) resolvePaths() {
	for _, path := range []*string{&c.tls.certFile, &c.tls.keyFile, &c.auth.usersFile} {
		if !filepath.IsAbs(*path) {
			*path = filepath.Join(c.baseDir, *path)
		}
		*path = filepath.Clean(*path)
	}
	c.auth.devicesFile = filepath.Join(c.baseDir, ".devices.json")
}

func parseConfigFlags(args []string, values *fileConfig) (configFlags, error) {
	flags := flag.NewFlagSet("tvb-transfer", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: tvb-transfer [options]\n       tvb-transfer setup\n       tvb-transfer users [-config file] add|passwd|disable|enable <username>\n       tvb-transfer users [-config file] list\n       tvb-transfer devices [-config file] invite|add|revoke|list\n       tvb-transfer tls-check -cert chain.pem -key key.pem -server-name hostname\n       tvb-transfer service install|uninstall|start|stop|restart|status|print-unit [service options]\n\nHTTPS and account authentication are enabled by default; see README.md and CERTIFICATES.md.\n\nOptions:")
		flags.PrintDefaults()
	}
	var options configFlags
	flags.StringVar(&options.path, "config", "", "JSON config path; defaults to config.json next to executable, then current directory")
	flags.StringVar(&values.listen, "listen", "", "override configured bind address with host:port")
	flags.StringVar(&values.Proxy, "proxy", values.Proxy, "HTTP(S) proxy for all upstream requests")
	flags.StringVar(&values.Page, "page", values.Page, "official TVB live page")
	flags.StringVar(&values.Source, "source", values.Source, "optional explicit upstream HLS URL")
	flags.StringVar(&values.Quality, "quality", values.Quality, "video quality: auto, 720p, or 1080p")
	flags.Int64Var(&values.MaxBandwidth, "max-bandwidth", values.MaxBandwidth, "maximum advertised variant bandwidth in bits/s; 0 disables the cap")
	flags.StringVar(&values.LiveDelay, "live-delay", values.LiveDelay, "preferred live playback delay; 0s preserves upstream setting")
	flags.Int64Var(&values.CacheMB, "cache-mb", values.CacheMB, "segment cache capacity in MiB")
	flags.StringVar(&values.Timeout, "timeout", values.Timeout, "total timeout for an upstream download including retries")
	flags.IntVar(&values.Retries, "retries", values.Retries, "retries for temporary upstream failures")
	flags.IntVar(&values.Connections, "connections", values.Connections, "maximum simultaneous upstream downloads")
	flags.IntVar(&values.Prefetch, "prefetch", values.Prefetch, "segments to prefetch from a media playlist; 0 disables prefetch")
	flags.BoolVar(&options.probe, "probe", false, "measure upstream playlist and segment download performance, then exit")
	flags.IntVar(&options.probeSegments, "probe-segments", 6, "number of segments to measure in probe mode")
	if err := flags.Parse(args); err != nil {
		return options, err
	}
	if flags.NArg() != 0 {
		return options, errors.New("unexpected positional arguments; use -h for options")
	}
	flags.Visit(func(item *flag.Flag) {
		if item.Name == "config" {
			options.explicitPath = true
		}
		if item.Name == "listen" {
			values.listenSet = true
		}
	})
	return options, nil
}

func findConfigPath(explicit string, required bool, executable, cwd string) (string, error) {
	if required {
		if strings.TrimSpace(explicit) == "" {
			return "", errors.New("-config requires a nonempty file path")
		}
		if !filepath.IsAbs(explicit) {
			explicit = filepath.Join(cwd, explicit)
		}
		return filepath.Clean(explicit), nil
	}
	paths := []string{filepath.Join(filepath.Dir(executable), "config.json"), filepath.Join(cwd, "config.json")}
	for _, candidate := range paths {
		_, err := os.Stat(candidate)
		if err == nil {
			return filepath.Clean(candidate), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("inspect config file %q: %w", candidate, err)
		}
	}
	return "", nil
}

func readConfigFile(path string, values *fileConfig) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("read config file %q: %w", path, err)
	}
	defer file.Close()
	const maxConfigBytes = 1 << 20
	body, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil {
		return fmt.Errorf("read config file %q: %w", path, err)
	}
	if len(body) > maxConfigBytes {
		return fmt.Errorf("config file %q exceeds 1 MiB", path)
	}
	body = bytes.TrimSpace(bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf}))
	if len(body) == 0 || body[0] != '{' {
		return fmt.Errorf("config file %q must contain a JSON object", path)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(values); err != nil {
		return fmt.Errorf("invalid config file %q: %w", path, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("config file %q must contain exactly one JSON object", path)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return fmt.Errorf("invalid config file %q: %w", path, err)
	}
	return rejectNullConfigFields(fields, "")
}

func rejectNullConfigFields(fields map[string]json.RawMessage, prefix string) error {
	for name, value := range fields {
		value = bytes.TrimSpace(value)
		if bytes.Equal(value, []byte("null")) {
			return fmt.Errorf("config field %q cannot be null", prefix+name)
		}
		if len(value) > 0 && value[0] == '{' {
			var nested map[string]json.RawMessage
			if err := json.Unmarshal(value, &nested); err != nil {
				return err
			}
			if err := rejectNullConfigFields(nested, prefix+name+"."); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateConfig(values fileConfig, probeSegments int) (cfg config, err error) {
	host, port := values.ListenHost, values.ListenPort
	if values.listenSet {
		var rawPort string
		host, rawPort, err = net.SplitHostPort(values.listen)
		if err != nil {
			return cfg, errors.New("-listen must use host:port, for example 0.0.0.0:18080 or [::]:18080")
		}
		if strings.HasPrefix(values.listen, "[") && !strings.Contains(host, ":") {
			return cfg, errors.New("bracketed -listen host must contain an IPv6 address")
		}
		port, err = strconv.Atoi(rawPort)
		if err != nil {
			return cfg, errors.New("listen port must be an integer between 1 and 65535")
		}
	}
	host, err = normalizeBindHost(host)
	if err != nil {
		return cfg, err
	}
	if port < 1 || port > 65535 {
		return cfg, errors.New("listen port must be between 1 and 65535")
	}
	cfg.listen = net.JoinHostPort(host, strconv.Itoa(port))
	cfg.proxy, cfg.page, cfg.source = values.Proxy, values.Page, values.Source
	cfg.tls = tlsOptions{enabled: values.TLS.Enabled, certFile: values.TLS.CertFile, keyFile: values.TLS.KeyFile, serverName: strings.ToLower(strings.TrimSuffix(values.TLS.ServerName, ".")), autoRenew: values.TLS.AutoRenew}
	cfg.tls.dnsResolvers, err = parseDNSResolvers(values.TLS.DNSResolvers)
	if err != nil {
		return cfg, err
	}
	cfg.auth = authOptions{enabled: values.Auth.Enabled, usersFile: values.Auth.UsersFile, serverName: cfg.tls.serverName}
	if cfg.auth.enabled && !cfg.tls.enabled {
		return cfg, errors.New("auth.enabled requires tls.enabled; Basic credentials must not be served over plaintext HTTP")
	}
	if cfg.tls.enabled && (strings.TrimSpace(cfg.tls.certFile) == "" || strings.TrimSpace(cfg.tls.keyFile) == "" || !validTLSHostname(cfg.tls.serverName)) {
		return cfg, errors.New("TLS requires cert_file, key_file and a valid server_name without port or URL scheme")
	}
	if cfg.auth.enabled && strings.TrimSpace(cfg.auth.usersFile) == "" {
		return cfg, errors.New("auth.users_file must not be empty")
	}
	cfg.quality, cfg.maxBandwidth = values.Quality, values.MaxBandwidth
	cfg.retries, cfg.concurrency, cfg.prefetch = values.Retries, values.Connections, values.Prefetch
	cfg.delay, err = time.ParseDuration(values.LiveDelay)
	if err != nil {
		return cfg, errors.New("live_delay/-live-delay must be a duration such as 30s")
	}
	cfg.timeout, err = time.ParseDuration(values.Timeout)
	if err != nil {
		return cfg, errors.New("timeout/-timeout must be a duration such as 30s")
	}
	proxyURL, proxyErr := url.Parse(cfg.proxy)
	if proxyErr != nil || proxyURL.Hostname() == "" || (proxyURL.Scheme != "http" && proxyURL.Scheme != "https") ||
		(proxyURL.Path != "" && proxyURL.Path != "/") || proxyURL.RawQuery != "" || proxyURL.Fragment != "" {
		return cfg, errors.New("proxy must be an HTTP(S) proxy URL, for example http://127.0.0.1:7897")
	}
	if _, parseErr := parseSourceURL(cfg.page); parseErr != nil {
		return cfg, errors.New("page must be an absolute HTTP(S) URL")
	}
	if cfg.source != "" {
		if _, parseErr := parseSourceURL(cfg.source); parseErr != nil {
			return cfg, errors.New("source must be an absolute HTTP(S) URL without credentials or fragment")
		}
	}
	switch {
	case cfg.quality != "auto" && cfg.quality != "720p" && cfg.quality != "1080p":
		err = errors.New("quality must be auto, 720p, or 1080p")
	case cfg.maxBandwidth < 0 || cfg.maxBandwidth > 1000000000:
		err = errors.New("max_bandwidth must be between 0 and 1000000000 bits/s")
	case cfg.delay < 0 || cfg.delay > 5*time.Minute:
		err = errors.New("live_delay must be between 0s and 5m")
	case values.CacheMB < 1 || values.CacheMB > 2048:
		err = errors.New("cache_mb must be between 1 and 2048 MiB")
	case cfg.timeout < time.Second || cfg.timeout > 5*time.Minute:
		err = errors.New("timeout must be between 1s and 5m")
	case cfg.retries < 0 || cfg.retries > 5:
		err = errors.New("retries must be between 0 and 5")
	case cfg.concurrency < 1 || cfg.concurrency > 64:
		err = errors.New("connections must be between 1 and 64")
	case cfg.prefetch < 0 || cfg.prefetch > 16:
		err = errors.New("prefetch must be between 0 and 16")
	case cfg.concurrency == 1 && cfg.prefetch > 0:
		err = errors.New("connections=1 requires prefetch=0 to keep the download slot available for playback")
	case probeSegments < 1 || probeSegments > 60:
		err = errors.New("probe-segments must be between 1 and 60")
	}
	cfg.cacheBytes = values.CacheMB << 20
	return cfg, err
}

// parseDNSResolvers splits a comma-separated list; the port defaults to 53.
func parseDNSResolvers(list string) ([]string, error) {
	var resolvers []string
	for _, entry := range strings.Split(list, ",") {
		entry = strings.TrimSpace(entry)
		host, port, err := net.SplitHostPort(entry)
		if err != nil {
			host, port = strings.Trim(entry, "[]"), "53"
		}
		number, err := strconv.Atoi(port)
		if net.ParseIP(host) == nil || err != nil || number < 1 || number > 65535 {
			return nil, errors.New("tls.dns_resolvers must be a comma-separated list of IP or IP:port, for example 223.5.5.5:53")
		}
		resolvers = append(resolvers, net.JoinHostPort(host, port))
	}
	return resolvers, nil
}

func normalizeBindHost(host string) (string, error) {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
		if !strings.Contains(host, ":") {
			return "", errors.New("bracketed listen_host must contain an IPv6 address")
		}
	}
	if strings.ContainsAny(host, "[]/\\?#@ \t\r\n") {
		return "", errors.New("listen_host must be a local IP address or hostname without a port or URL scheme")
	}
	if strings.Contains(host, ":") {
		address, zone, hasZone := strings.Cut(host, "%")
		if net.ParseIP(address) == nil || (hasZone && (zone == "" || strings.Contains(zone, "%"))) {
			return "", errors.New("listen_host contains an invalid IPv6 address; configure the port separately")
		}
	}
	return host, nil
}
