package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeUpstream is an HTTP proxy that serves a short live playlist.
func fakeUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Host != "upstream.example.org":
			w.WriteHeader(http.StatusBadGateway)
		case strings.HasSuffix(request.URL.Path, ".m3u8"):
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:8\n#EXT-X-MEDIA-SEQUENCE:1\n#EXTINF:8,\n1.ts\n#EXTINF:8,\n2.ts\n#EXTINF:8,\n3.ts\n")
		default:
			_, _ = w.Write(bytes.Repeat([]byte{0x47}, 188))
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// script answers prompts in order; each prompt must contain the given text.
type script struct {
	t       *testing.T
	answers [][2]string
}

func (s *script) next(prompt string) (string, error) {
	if len(s.answers) == 0 {
		return "", fmt.Errorf("unexpected prompt %q", prompt)
	}
	want := s.answers[0]
	if !strings.Contains(prompt, want[0]) {
		return "", fmt.Errorf("prompt %q; want %q", prompt, want[0])
	}
	s.answers = s.answers[1:]
	return want[1], nil
}

func (s *script) prompter() certPrompter {
	return certPrompter{line: s.next, secret: s.next, password: func(prompt string) ([]byte, error) {
		answer, err := s.next(prompt)
		return []byte(answer), err
	}}
}

type fakeSetupSystem struct {
	calls      []string
	service    *installedService
	portUser   string
	privileged error
	accounts   accountSystem
	oldRenewal func() error
}

func (f *fakeSetupSystem) Privileged() error { return f.privileged }
func (f *fakeSetupSystem) FindService(string) (*installedService, error) {
	return f.service, nil
}
func (f *fakeSetupSystem) PortUser(int) string     { return f.portUser }
func (f *fakeSetupSystem) OtherServices() []string { return []string{"caddy"} }
func (f *fakeSetupSystem) Accounts() accountSystem { return f.accounts }
func (f *fakeSetupSystem) Check(_ context.Context, _, _, config string) (string, error) {
	return "", runCheck([]string{"-config", config}, io.Discard)
}
func (f *fakeSetupSystem) OpenFirewall(_ string, port int, local bool) (string, error) {
	f.calls = append(f.calls, fmt.Sprintf("firewall local=%t", local))
	return "", nil
}
func (f *fakeSetupSystem) OldRenewal() func() error { return f.oldRenewal }
func (f *fakeSetupSystem) LogHint(string) string    { return "the log" }

// inProcessService runs the relay itself in place of a system service.
type inProcessService struct {
	t      *testing.T
	calls  []string
	broken bool
	stop   func()
}

func (s *inProcessService) start(options serviceOptions) error {
	if s.broken {
		s.broken = false // only the new settings fail
		return errors.New("simulated start failure")
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- runWithContext(ctx, []string{"-config", options.configPath}, func() { close(ready) })
	}()
	s.stop = func() { cancel(); <-done }
	select {
	case <-ready:
		return nil
	case err := <-done:
		s.stop = nil
		cancel()
		return fmt.Errorf("relay stopped: %v", err)
	}
}
func (s *inProcessService) end() {
	if s.stop != nil {
		s.stop()
		s.stop = nil
	}
}
func (s *inProcessService) Install(o serviceOptions) error {
	s.calls = append(s.calls, "install")
	return s.start(o)
}
func (s *inProcessService) Uninstall(serviceOptions) error {
	s.calls = append(s.calls, "uninstall")
	s.end()
	return nil
}
func (s *inProcessService) Start(o serviceOptions) error {
	s.calls = append(s.calls, "start")
	return s.start(o)
}
func (s *inProcessService) Stop(serviceOptions) error {
	s.calls = append(s.calls, "stop")
	s.end()
	return nil
}
func (s *inProcessService) Restart(o serviceOptions) error {
	s.calls = append(s.calls, "restart")
	s.end()
	return s.start(o)
}
func (s *inProcessService) Status(serviceOptions) error { return nil }

type setupRig struct {
	*setupWizard
	fake    *fakeSetupSystem
	server  *inProcessService
	acme    *fakeACME
	dns     *fakeDNS
	output  *bytes.Buffer
	dir     string
	port    int
	proxy   string
	onRetry func()
}

func newSetupRig(t *testing.T) *setupRig {
	t.Helper()
	rig := &setupRig{fake: &fakeSetupSystem{}, server: &inProcessService{t: t}, output: &bytes.Buffer{}, dir: t.TempDir(), port: freePort(t)}
	t.Cleanup(rig.server.end)
	rig.proxy = fakeUpstream(t).URL
	exe := filepath.Join(rig.dir, "tvb-transfer")
	if err := os.WriteFile(exe, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	template, acme, dns := newTestCertManager(t)
	rig.acme, rig.dns = acme, dns
	roots := x509.NewCertPool()
	roots.AddCert(rig.acme.ca)
	rig.setupWizard = &setupWizard{out: rig.output, exe: exe, name: "test", system: rig.fake,
		control: func(io.Writer) serviceController { return rig.server },
		probe:   probeUpstream,
		newManager: func(cfg config) (*certManager, error) {
			manager, err := newCertManager(cfg, false)
			if err == nil {
				manager.directory, manager.client, manager.newProvider = template.directory, template.client, template.newProvider
			}
			return manager, err
		},
		healthy: func(context.Context, config) error { return nil },
		listen:  tryListen, roots: roots,
		critical: func(change func() error) error { return change() }}
	rig.writeTemplate(t, placeholderServerName)
	return rig
}

func (r *setupRig) writeTemplate(t *testing.T, domain string) {
	t.Helper()
	body := fmt.Sprintf(`{"listen_host":"127.0.0.1","listen_port":%d,"proxy":%q,"source":"http://upstream.example.org/live.m3u8","quality":"1080p","tls":{"server_name":%q}}`,
		r.port, r.proxy, domain)
	if err := os.WriteFile(filepath.Join(r.dir, "config.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *setupRig) execute(t *testing.T, answers ...[2]string) error {
	t.Helper()
	s := &script{t: t, answers: answers}
	r.prompt = s.prompter()
	if r.onRetry != nil {
		line := r.prompt.line
		r.prompt.line = func(prompt string) (string, error) {
			if strings.Contains(prompt, "AccessKey，输入 q") {
				r.onRetry()
			}
			return line(prompt)
		}
	}
	r.output.Reset()
	r.setupWizard.username, r.setupWizard.publicPort = "", 0
	err := r.run(t.Context())
	if err == nil && len(s.answers) > 0 {
		t.Fatalf("unused answers: %v\n%s", s.answers, r.output)
	}
	for _, secret := range []string{"test-secret", "a long password"} {
		if strings.Contains(r.output.String(), secret) || err != nil && strings.Contains(err.Error(), secret) {
			t.Fatal("setup printed a secret")
		}
	}
	return err
}

const setupPassword = "a long password"

var (
	setupSettings = [][2]string{{"域名", "tv.example.org"}, {"只允许本机", "n"}, {"本机端口", ""}, {"公网端口", ""}, {"代理", ""}, {"画质", "720p"}}
	setupSecrets  = [][2]string{{"AccessKey ID", "test-id"}, {"AccessKey Secret", "test-secret"}, {"yes", "yes"}}
	setupAccount  = [][2]string{{"用户名", ""}, {"密码", setupPassword}, {"再输入", setupPassword}}
)

func join(parts ...any) (all [][2]string) {
	for _, part := range parts {
		switch part := part.(type) {
		case [2]string:
			all = append(all, part)
		case [][2]string:
			all = append(all, part...)
		}
	}
	return all
}

func TestSetupFreshInstallAndRepeat(t *testing.T) {
	t.Parallel()
	rig := newSetupRig(t)
	removed := false
	rig.fake.oldRenewal = func() error { removed = true; return nil }
	err := rig.execute(t, join([2]string{"安装在这里", ""}, setupSettings, setupSecrets, setupAccount,
		[2]string{"安装并启动", ""}, [2]string{"旧的续期任务", ""})...)
	if err != nil {
		t.Fatalf("%v\n%s", err, rig.output)
	}
	if !reflect.DeepEqual(rig.server.calls, []string{"install"}) || !removed || !reflect.DeepEqual(rig.fake.calls, []string{"firewall local=false"}) {
		t.Fatalf("%v removed=%t %v", rig.server.calls, removed, rig.fake.calls)
	}
	for _, want := range []string{"本机验证通过", "https://tv.example.org:8443/hls/live.m3u8", "caddy"} {
		if !strings.Contains(rig.output.String(), want) {
			t.Fatalf("missing %q:\n%s", want, rig.output)
		}
	}
	body, err := os.ReadFile(rig.configPath)
	if err != nil {
		t.Fatal(err)
	}
	// 1.1.0 rejects the newer fields, so a rollback needs them left out.
	if strings.Contains(string(body), "auto_renew") || strings.Contains(string(body), "dns_resolvers") {
		t.Fatalf("%s", body)
	}

	// The second run changes nothing and does not restart the service.
	rig.fake.service = &installedService{exe: rig.exe, config: rig.configPath, running: true}
	rig.fake.oldRenewal = nil
	err = rig.execute(t, [2]string{"域名", ""}, [2]string{"只允许本机", "n"}, [2]string{"本机端口", ""}, [2]string{"公网端口", "0"}, [2]string{"代理", ""}, [2]string{"画质", ""},
		[2]string{"再添加", ""}, [2]string{"测试登录", "viewer"}, [2]string{"密码", setupPassword})
	if err != nil {
		t.Fatalf("%v\n%s", err, rig.output)
	}
	if len(rig.server.calls) != 1 || rig.acme.orders != 1 {
		t.Fatalf("calls=%v orders=%d", rig.server.calls, rig.acme.orders)
	}
	if again, _ := os.ReadFile(rig.configPath); !bytes.Equal(again, body) {
		t.Fatal("the configuration was rewritten")
	}

	// A wrong password is reported, but the service stays.
	err = rig.execute(t, [2]string{"域名", ""}, [2]string{"只允许本机", "n"}, [2]string{"本机端口", ""}, [2]string{"公网端口", "0"}, [2]string{"代理", ""}, [2]string{"画质", ""},
		[2]string{"再添加", ""}, [2]string{"测试登录", "viewer"}, [2]string{"密码", "wrong password"})
	if err == nil || !strings.Contains(err.Error(), "用户名或密码不对") || len(rig.server.calls) != 1 {
		t.Fatalf("err=%v calls=%v", err, rig.server.calls)
	}

	// New settings that do not start are taken back.
	rig.server.broken = true
	err = rig.execute(t, [2]string{"域名", ""}, [2]string{"只允许本机", "n"}, [2]string{"本机端口", ""}, [2]string{"公网端口", ""}, [2]string{"代理", ""}, [2]string{"画质", "auto"},
		[2]string{"再添加", ""}, [2]string{"重启服务", ""})
	if err == nil || !strings.Contains(err.Error(), "已恢复原设置，服务正在运行") {
		t.Fatalf("err=%v", err)
	}
	if again, _ := os.ReadFile(rig.configPath); !bytes.Equal(again, body) {
		t.Fatal("the old configuration was not restored")
	}
	if !reflect.DeepEqual(rig.server.calls, []string{"install", "restart", "restart"}) || rig.server.stop == nil {
		t.Fatalf("calls=%v", rig.server.calls)
	}
}

// Without a password account nobody can log in with a browser.
func TestSetupWithOnlyTVs(t *testing.T) {
	t.Parallel()
	rig := newSetupRig(t)
	inviteTestAccount(t, filepath.Join(rig.dir, ".devices.json"), "mum", time.Now(), time.Hour)
	err := rig.execute(t, join([2]string{"安装在这里", ""}, setupSettings, setupSecrets,
		[2]string{"添加一个密码账号", ""}, [2]string{"安装并启动", ""})...)
	if err != nil {
		t.Fatalf("%v\n%s", err, rig.output)
	}
	output := rig.output.String()
	if strings.Contains(output, "登录后应显示 ok") || !strings.Contains(output, "/healthz，显示 TV login required") || !strings.Contains(output, "会显示二维码") {
		t.Fatal(output)
	}
	response, err := (&http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: rig.roots, ServerName: "tv.example.org"}}}).Get(fmt.Sprintf("https://127.0.0.1:%d/healthz", rig.port))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if body, _ := io.ReadAll(response.Body); response.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "TV login required") {
		t.Fatalf("%d %q", response.StatusCode, body)
	}
}

func TestSetupRecoversFromMistakes(t *testing.T) {
	t.Parallel()
	rig := newSetupRig(t)
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	_, busy, _ := net.SplitHostPort(occupied.Addr().String())
	rig.fake.portUser = "caddy"
	rig.dns.err = errors.New("InvalidAccessKeyId")
	rig.onRetry = func() { rig.dns.err = nil }
	err = rig.execute(t, join([2]string{"安装在这里", "y"},
		[2]string{"域名", "https://tv.example.org"}, [2]string{"域名", "192.0.2.1"}, [2]string{"域名", placeholderServerName}, [2]string{"域名", "TV.example.org."},
		[2]string{"只允许本机", "n"}, [2]string{"本机端口", "x"}, [2]string{"本机端口", busy}, [2]string{"本机端口", fmt.Sprint(rig.port)},
		[2]string{"公网端口", "99999"}, [2]string{"公网端口", "0"},
		[2]string{"代理", "not a proxy"}, [2]string{"代理", "http://127.0.0.1:1"}, [2]string{"画质", "4k"}, [2]string{"画质", "auto"},
		[2]string{"输入 p", "p"}, [2]string{"代理", rig.proxy},
		[2]string{"AccessKey ID", "typo"}, [2]string{"AccessKey Secret", "typo"}, [2]string{"按回车重试", ""}, setupSecrets,
		[2]string{"用户名", "bad name"}, [2]string{"用户名", "tv"}, [2]string{"密码", "short"}, [2]string{"密码", setupPassword}, [2]string{"再输入", "other password"},
		[2]string{"密码", setupPassword}, [2]string{"再输入", setupPassword}, [2]string{"安装并启动", ""})...)
	if err != nil {
		t.Fatalf("%v\n%s", err, rig.output)
	}
	if !strings.Contains(rig.output.String(), "正被 caddy 使用") || !reflect.DeepEqual(rig.fake.calls, []string{"firewall local=true"}) {
		t.Fatalf("%v\n%s", rig.fake.calls, rig.output)
	}
}

func TestSetupStopsWithoutDamage(t *testing.T) {
	t.Parallel()
	t.Run("not elevated", func(t *testing.T) {
		rig := newSetupRig(t)
		rig.fake.privileged = errors.New("administrator")
		if err := rig.execute(t); err == nil || len(rig.server.calls) != 0 {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("service of another program", func(t *testing.T) {
		rig := newSetupRig(t)
		rig.fake.service = &installedService{exe: filepath.Join(rig.dir, "wrapper"), running: true}
		if err := rig.execute(t); err == nil || !strings.Contains(err.Error(), "另一个程序") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("settings survive a failed certificate", func(t *testing.T) {
		rig := newSetupRig(t)
		rig.dns.err = errors.New("Forbidden.RAM")
		err := rig.execute(t, join([2]string{"安装在这里", ""}, setupSettings, setupSecrets[:2], [2]string{"按回车重试", "q"})...)
		if err == nil || len(rig.server.calls) != 0 {
			t.Fatalf("err=%v", err)
		}
		cfg, _, _, err := parseConfig([]string{"-config", rig.configPath})
		if err != nil || cfg.tls.serverName != "tv.example.org" || cfg.quality != "720p" {
			t.Fatalf("%+v %v", cfg, err)
		}
	})
	t.Run("new service does not start", func(t *testing.T) {
		rig := newSetupRig(t)
		rig.server.broken = true
		err := rig.execute(t, join([2]string{"安装在这里", ""}, setupSettings, setupSecrets, setupAccount, [2]string{"安装并启动", ""})...)
		if err == nil || !reflect.DeepEqual(rig.server.calls, []string{"install", "uninstall"}) {
			t.Fatalf("err=%v calls=%v", err, rig.server.calls)
		}
	})
}

// A service keeps its name and certificate until the new ones work.
func TestSetupRestoresCertificateAfterDomainChange(t *testing.T) {
	t.Parallel()
	rig := newSetupRig(t)
	rig.writeTemplate(t, "old.example.org")
	certs := filepath.Join(rig.dir, ".certs")
	if err := os.Mkdir(certs, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fullchain.pem", "privkey.pem"} {
		if err := os.WriteFile(filepath.Join(certs, name), []byte("old "+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rig.fake.service = &installedService{exe: rig.exe, config: filepath.Join(rig.dir, "config.json"), running: true}
	err := rig.execute(t, join(setupSettings, setupSecrets, setupAccount, [2]string{"重启服务", "n"})...)
	if err == nil {
		t.Fatal("accepted")
	}
	for _, name := range []string{"fullchain.pem", "privkey.pem"} {
		if body, err := os.ReadFile(filepath.Join(certs, name)); err != nil || string(body) != "old "+name {
			t.Fatalf("%s was not restored: %v", name, err)
		}
	}
	if body, _ := os.ReadFile(filepath.Join(rig.dir, "config.json")); !strings.Contains(string(body), "old.example.org") {
		t.Fatal("the configuration changed")
	}
}

func TestSetupEnablesDisabledAccount(t *testing.T) {
	t.Parallel()
	rig := newSetupRig(t)
	path := filepath.Join(rig.dir, ".users.json")
	writeAccountFixture(t, path, authUser{Username: "viewer", PasswordHash: accountTestHash(t), Disabled: true})
	err := rig.execute(t, join([2]string{"安装在这里", ""}, setupSettings, setupSecrets, [2]string{"用户名", ""}, [2]string{"被停用", "y"},
		setupAccount[1:], [2]string{"安装并启动", ""})...)
	if err != nil {
		t.Fatalf("%v\n%s", err, rig.output)
	}
}

func TestSetupAllowsOtherDevicesOnRunningService(t *testing.T) {
	rig := newSetupRig(t)
	rig.service = &installedService{running: true}
	rig.values = defaultFileConfig()
	rig.values.ListenHost, rig.values.ListenPort = "127.0.0.1", rig.port
	rig.saved, rig.configPath = rig.values, filepath.Join(rig.dir, "config.json")
	occupied, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", rig.port))
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	s := &script{t: t, answers: [][2]string{{"域名", "tv.example.org"}, {"只允许本机", ""}, {"本机端口", ""}, {"公网端口", ""}, {"代理", ""}, {"画质", ""}}}
	rig.prompt = s.prompter()
	if err := rig.askSettings(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rig.values.ListenHost != "0.0.0.0" {
		t.Fatal(rig.values.ListenHost)
	}
	// Any other program on the loopback address is a conflict, also on Windows.
	if tryListen(fmt.Sprintf("0.0.0.0:%d", rig.port)) == nil {
		t.Fatal("the conflict was not found")
	}
}

func TestSetupAbortWaitsForRestore(t *testing.T) {
	w := &setupWizard{}
	started, restored := make(chan struct{}), false
	w.onAbort(func() { close(started); time.Sleep(100 * time.Millisecond); restored = true })
	go w.abort()
	<-started
	w.abort() // the process ends after this
	if !restored {
		t.Fatal("did not wait")
	}
}

func TestEncodeConfigRoundTrip(t *testing.T) {
	values := defaultFileConfig()
	values.Source = "https://example.com/live.m3u8?a=1&b=2"
	values.TLS.AutoRenew, values.TLS.DNSResolvers = false, "192.0.2.53:53"
	body, err := encodeConfig(values)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	read := defaultFileConfig()
	if err := readConfigFile(path, &read); err != nil || read != values || !strings.Contains(string(body), "a=1&b=2") {
		t.Fatalf("%v\n%s", err, body)
	}
}

type fakeAccounts struct {
	owner, created string
	given          []string
}

func (f *fakeAccounts) Owner(string) (string, error)   { return f.owner, nil }
func (f *fakeAccounts) Exists(name string) bool        { return name == f.owner }
func (f *fakeAccounts) Create(name, home string) error { f.created = name; return nil }
func (f *fakeAccounts) Give(name string, _ bool, paths ...string) error {
	f.given = append(f.given, paths...)
	return nil
}

func TestSetupChoosesServiceAccount(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux paths")
	}
	accounts := &fakeAccounts{owner: "root"}
	w := &setupWizard{out: io.Discard, system: &fakeSetupSystem{accounts: accounts},
		prompt: (&script{t: t, answers: [][2]string{{"Linux 用户", "root"}, {"[tvb]", ""}, {"所有", ""}}}).prompter()}
	if err := w.chooseAccount("/opt/tvb-transfer"); err != nil {
		t.Fatal(err)
	}
	if w.account != "tvb" || accounts.created != "tvb" || !reflect.DeepEqual(accounts.given, []string{"/opt/tvb-transfer"}) {
		t.Fatalf("%q %+v", w.account, accounts)
	}
	// Files outside the installation, such as another program's certificate,
	// keep their owner, also behind a symbolic link.
	accounts.given = nil
	base, other := t.TempDir(), t.TempDir()
	if err := os.Symlink(other, filepath.Join(base, "linked")); err != nil {
		t.Fatal(err)
	}
	w.configPath = filepath.Join(base, "config.json")
	w.cfg = config{baseDir: base, tls: tlsOptions{certFile: filepath.Join(other, "a.pem"), keyFile: filepath.Join(base, "linked", "key.pem")}, auth: authOptions{usersFile: filepath.Join(base, ".users.json")}}
	if err := w.handOver(); err != nil {
		t.Fatal(err)
	}
	if len(accounts.given) == 0 {
		t.Fatal("nothing was handed over")
	}
	for _, path := range accounts.given {
		if !strings.HasPrefix(path, base) || strings.HasSuffix(path, ".pem") {
			t.Fatalf("gave away %s", path)
		}
	}
	w.prompt = (&script{t: t, answers: [][2]string{{"Linux 用户", ""}}}).prompter()
	if err := w.chooseAccount("/opt"); err == nil {
		t.Fatal("a system directory was accepted")
	}
}

// TestServiceSetup runs the wizard against the real service manager,
// accounts and firewall of a disposable CI runner.
func TestServiceSetup(t *testing.T) {
	if os.Getenv("TVB_SERVICE_TEST") != "1" || os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("only for disposable CI runners")
	}
	rig := newSetupRig(t)
	rig.name = "tvb-transfer-setup"
	rig.system = platformSetupSystem()
	rig.control = platformServiceController
	rig.healthy = checkLocalRelay
	suffix := ""
	accountAnswers := [][2]string{}
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	} else {
		directory, err := os.MkdirTemp("/opt", "tvb-transfer-setup-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(directory) })
		rig.dir = directory
		rig.writeTemplate(t, placeholderServerName)
		accountAnswers = [][2]string{{"Linux 用户", "tvb-setup"}, {"所有", ""}}
	}
	rig.exe = filepath.Join(rig.dir, "tvb-transfer"+suffix)
	build := exec.Command("go", "build", "-o", rig.exe, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	t.Cleanup(func() {
		if err := platformServiceController(os.Stdout).Uninstall(serviceOptions{name: rig.name}); err != nil {
			t.Error(err)
		}
	})
	err := rig.execute(t, join([2]string{"安装在这里", ""}, accountAnswers, setupSettings, setupSecrets, setupAccount, [2]string{"安装并启动", ""})...)
	t.Log(rig.output)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" && !strings.Contains(rig.output.String(), "Windows 防火墙已放行") {
		t.Error("the firewall was not opened")
	}
	service, err := findInstalledService(rig.name)
	if err != nil || service == nil || !service.running {
		t.Fatalf("%+v %v", service, err)
	}
	if runtime.GOOS == "linux" {
		if service.user != "tvb-setup" {
			t.Fatalf("service user %q", service.user)
		}
		owner, err := rig.system.Accounts().Owner(filepath.Join(rig.dir, ".users.json"))
		if err != nil || owner != "tvb-setup" {
			t.Fatalf("owner %q %v", owner, err)
		}
	}
	// Change a setting of the running service.
	time.Sleep(time.Second)
	err = rig.execute(t, [2]string{"域名", ""}, [2]string{"只允许本机", ""}, [2]string{"本机端口", ""}, [2]string{"公网端口", "0"}, [2]string{"代理", ""}, [2]string{"画质", "1080p"},
		[2]string{"再添加", ""}, [2]string{"重启服务", ""}, [2]string{"测试登录", "viewer"}, [2]string{"密码", setupPassword})
	t.Log(rig.output)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rig.output.String(), "本机验证通过") {
		t.Fatal("playback was not verified")
	}
	if runtime.GOOS == "windows" {
		// The wizard limited its rule to the local network; the script named
		// in its message must be able to open it again.
		if !strings.Contains(rig.output.String(), "仅限局域网") {
			t.Fatal("the firewall rule was not limited")
		}
		script, err := os.ReadFile("enable-public-access.ps1")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(rig.dir, "enable-public-access.ps1")
		if err := os.WriteFile(path, script, 0o600); err != nil {
			t.Fatal(err)
		}
		if output, err := exec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", path).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		if note, err := rig.system.OpenFirewall(rig.exe, rig.port, false); err != nil || strings.Contains(note, "限制") {
			t.Fatalf("%s %v", note, err)
		}
	}
}
