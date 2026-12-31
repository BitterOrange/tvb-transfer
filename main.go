package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	// When started by the Windows service control manager, the SCM owns the
	// process lifecycle; everywhere else the console/systemd path below runs.
	handled, err := runPlatformService(os.Args[1:])
	if !handled && err == nil {
		err = run(os.Args[1:])
	}
	if err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

// notifyContext is signal.NotifyContext; a variable so tests can check that
// only the relay installs signal handlers.
var notifyContext = signal.NotifyContext

// run executes a subcommand, or serves the relay until SIGINT/SIGTERM
// (Ctrl+C, systemctl stop) cancels it. Subcommands such as "users add" must
// keep the default signal behaviour so Ctrl+C still aborts a password prompt.
func run(args []string) error {
	if handled, err := runSubcommand(args); handled {
		return err
	}
	ctx, cancel := notifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return runWithContext(ctx, args, nil)
}

// runSubcommand runs the non-relay subcommands and reports whether args
// named one.
func runSubcommand(args []string) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "users":
		return true, runUsersCLI(args[1:])
	case "devices":
		return true, runDevicesCLI(args[1:], os.Stdout)
	case "tls-check":
		return true, runTLSCheck(args[1:], os.Stdout)
	case "service":
		return true, runServiceCLI(args[1:], os.Stdout)
	case "cert":
		return true, runCertCLI(args[1:], os.Stdout)
	case "check":
		return true, runCheck(args[1:], os.Stdout)
	case "setup":
		return true, runSetupCLI(args[1:], os.Stdout)
	case "update":
		return true, runUpdateCLI(args[1:], os.Stdout)
	case "version":
		fmt.Println(version)
		return true, nil
	}
	return false, nil
}

// newConfiguredRelay connects a relay to the upstream through cfg.proxy.
func newConfiguredRelay(ctx context.Context, cfg config) (handler *relay, closeUpstream func(), err error) {
	proxyURL, err := url.Parse(cfg.proxy)
	if err != nil {
		return nil, nil, err
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, nil, fmt.Errorf("create upstream cookie jar: %w", err)
	}
	transport := newTVBTransport(newUpstreamTransport(proxyURL))
	client := &http.Client{Transport: transport, Jar: jar, Timeout: cfg.timeout}
	resolver := NewSourceResolver(client, cfg.page, cfg.source)
	resolver.ctx = ctx
	return newRelay(ctx, client, resolver, cfg), transport.CloseIdleConnections, nil
}

// runWithContext runs a subcommand or the relay; the relay shuts down
// gracefully when ctx is cancelled, either by a signal or by a Windows SCM
// stop request. ready, if non-nil, is called once the listener is bound.
func runWithContext(parent context.Context, args []string, ready func()) error {
	if handled, err := runSubcommand(args); handled {
		return err
	}
	cfg, probe, probeSegments, err := parseConfig(args)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if cfg.configPath == "" {
		log.Print("config: built-in defaults (no config.json found)")
	} else {
		log.Printf("config: %s", cfg.configPath)
	}
	proxyURL, _ := url.Parse(cfg.proxy)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	handler, closeUpstream, err := newConfiguredRelay(ctx, cfg)
	if err != nil {
		return err
	}
	defer closeUpstream()
	if probe {
		return handler.probe(ctx, probeSegments, os.Stdout)
	}
	var certificates *certManager
	if cfg.tls.enabled && cfg.tls.autoRenew {
		certificates, _ = newCertManager(cfg, false) // nil for names that cannot be renewed
	}
	serverTLS, err := newServerTLS(cfg.tls)
	if err != nil && certificates != nil && certificates.setUp() {
		// The computer may have been off until the certificate expired. Start
		// without one, refusing all connections, so that it can be renewed.
		log.Printf("%v; requesting a new certificate, connections are refused until then", err)
		serverTLS, err = tlsConfig(&certificateLoader{options: cfg.tls}), nil
	}
	if err != nil {
		return fmt.Errorf(`%w (to issue or renew the certificate, run "tvb-transfer setup")`, err)
	}
	authenticator, err := newAuthenticator(cfg.auth)
	if err != nil {
		return err
	}
	handler.guard = authenticator.guard
	go handler.guard.reportLoop(ctx, guardReportInterval)
	server := &http.Server{
		ErrorLog:          handler.guard.errorLog(),
		ConnContext:       handler.guard.connContext,
		Addr:              cfg.listen,
		Handler:           hlsEntryRedirect(authenticator.Wrap(handler)),
		TLSConfig:         serverTLS,
		MaxHeaderBytes:    16 << 10,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       60 * time.Second,
		WriteTimeout:      90 * time.Second,
	}
	listener, err := net.Listen("tcp", cfg.listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w (check listen_host and whether the port is already in use)", cfg.listen, err)
	}
	listener = &guardListener{Listener: listener, guard: handler.guard}
	defer listener.Close()
	if ready != nil {
		ready()
	}
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdownCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("HTTP shutdown: %v", err)
			_ = server.Close()
		}
	}()
	scheme := "http"
	if cfg.tls.enabled {
		scheme = "https"
	}
	log.Printf("version %s listening on %s://%s", version, scheme, cfg.listen)
	if cfg.tls.enabled {
		_, port, _ := net.SplitHostPort(cfg.listen)
		log.Printf("HLS (local port): https://%s/hls/live.m3u8; use the mapped public port for external access", net.JoinHostPort(cfg.tls.serverName, port))
	} else {
		log.Printf("HLS: %s://%s/hls/live.m3u8", scheme, cfg.listen)
	}
	if certificates != nil {
		handler.certificates = certificates
		go certificates.loop(ctx)
	}
	// Only a notice is given; nothing is ever installed without "update".
	if version != developmentVersion {
		releases := newReleaseClient(proxyURL)
		handler.releases = releases
		go releases.watch(ctx)
	}
	log.Printf("HTTPS=%t authentication=%t", cfg.tls.enabled, cfg.auth.enabled)
	log.Printf("proxy=%s://%s quality=%s max_bandwidth=%d live_delay=%s cache=%dMiB connections=%d prefetch=%d",
		proxyURL.Scheme, proxyURL.Host, cfg.quality, cfg.maxBandwidth, cfg.delay, cfg.cacheBytes>>20, cfg.concurrency, cfg.prefetch)
	var serveErr error
	if cfg.tls.enabled {
		serveErr = server.ServeTLS(listener, "", "")
	} else {
		serveErr = server.Serve(listener)
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		cancel()
		<-shutdownDone
		return fmt.Errorf("HTTP server: %w", serveErr)
	}
	<-shutdownDone
	return nil
}

func runUsersCLI(args []string) error {
	flags := flag.NewFlagSet("tvb-transfer users", flag.ContinueOnError)
	path := flags.String("config", "", "config file; place before add/passwd/disable/enable/list")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	var configArgs []string
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			configArgs = []string{"-config", *path}
		}
	})
	cfg, _, _, err := parseConfig(configArgs)
	if err != nil {
		return err
	}
	return runUserCommand(flags.Args(), cfg.auth.usersFile, os.Stdin, os.Stdout)
}

// runCheck validates everything the relay needs to start: configuration,
// certificate and accounts. "update" runs it with the new program first.
func runCheck(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("tvb-transfer check", flag.ContinueOnError)
	path := flags.String("config", "", "config file; defaults to config.json next to the program")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("check: unexpected arguments %q", flags.Args())
	}
	var configArgs []string
	if *path != "" {
		configArgs = []string{"-config", *path}
	}
	cfg, _, _, err := parseConfig(configArgs)
	if err != nil {
		return err
	}
	if _, err := newServerTLS(cfg.tls); err != nil {
		return err
	}
	if _, err := newAuthenticator(cfg.auth); err != nil {
		return err
	}
	fmt.Fprintln(out, "configuration, certificate and accounts are valid")
	return nil
}

func runTLSCheck(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("tvb-transfer tls-check", flag.ContinueOnError)
	cert := flags.String("cert", "", "certificate chain PEM file")
	key := flags.String("key", "", "matching private key PEM file")
	name := flags.String("server-name", "", "expected certificate hostname")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	host := strings.ToLower(strings.TrimSuffix(*name, "."))
	if flags.NArg() != 0 || *cert == "" || *key == "" || !validTLSHostname(host) {
		return fmt.Errorf("tls-check requires -cert, -key and -server-name")
	}
	pair, err := loadServerCertificate(tlsOptions{enabled: true, certFile: *cert, keyFile: *key, serverName: host}, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Certificate/key pair valid for %s; expires %s\n", host, pair.Leaf.NotAfter.UTC().Format(time.RFC3339))
	return nil
}
