package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"
)

// windowsRecoveryActionsDelay is longer than the first restart delay of the
// Windows service.
const windowsRecoveryActionsDelay = 7 * time.Second

// setupSystem is what the wizard needs from the operating system beyond the
// service manager.
type setupSystem interface {
	// Privileged fails unless the wizard may install services.
	Privileged() error
	FindService(name string) (*installedService, error)
	// PortUser names the program listening on port, or returns "".
	PortUser(port int) string
	// OtherServices lists services that look like an older deployment.
	OtherServices() []string
	// Accounts is nil where the service does not run as a separate account.
	Accounts() accountSystem
	// Check runs "check" with the rights of the service.
	Check(ctx context.Context, account, exe, config string) (string, error)
	// OpenFirewall allows the port and returns a note for the operator.
	OpenFirewall(exe string, port int, localOnly bool) (string, error)
	// OldRenewal returns nil unless issue-renew-cert was scheduled.
	OldRenewal() (remove func() error)
	LogHint(name string) string
}

type accountSystem interface {
	Owner(path string) (string, error)
	Exists(name string) bool
	Create(name, home string) error
	// Give changes the owner of the paths that exist, including the content
	// of directories. Symbolic links are not followed.
	Give(name string, recursive bool, paths ...string) error
}

// setupWizard leads through a complete installation. Every step can be
// repeated; what was done before is offered as the default or skipped.
type setupWizard struct {
	out    io.Writer
	prompt certPrompter
	exe    string
	name   string
	system setupSystem

	control    func(io.Writer) serviceController
	probe      func(context.Context, config) (probeResult, error)
	newManager func(config) (*certManager, error)
	healthy    func(context.Context, config) error
	listen     func(address string) error
	roots      *x509.CertPool // nil selects the system's
	critical   func(func() error) error

	configPath string
	saved      fileConfig // what config.json holds
	hasConfig  bool
	values     fileConfig
	cfg        config
	service    *installedService
	account    string // service account on Linux
	publicPort int    // 0: local network only
	username   string
	tvOnly     bool // no password account can log in
	password   []byte

	mu   sync.Mutex
	undo []func()
}

func runSetupCLI(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("tvb-transfer setup", flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		fmt.Fprintln(out, `用法：tvb-transfer setup

逐步完成安装：基本设置、上游测试、HTTPS 证书、播放账号、系统服务、防火墙和验证。
可以反复运行，已完成的步骤会跳过。Windows 需要管理员 PowerShell，Linux 需要 sudo。`)
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("setup: unexpected arguments %q", flags.Args())
	}
	terminal := int(os.Stdin.Fd())
	if !term.IsTerminal(terminal) {
		return errors.New("setup 需要在终端中交互运行")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	w := &setupWizard{out: out, prompt: terminalPrompter(os.Stdin, out), exe: exe, name: defaultServiceName,
		system: platformSetupSystem(), control: platformServiceController, probe: probeUpstream,
		newManager: func(cfg config) (*certManager, error) { return newCertManager(cfg, false) },
		healthy:    checkLocalRelay, listen: tryListen}

	// Ctrl+C must neither leave the terminal without echo nor files that the
	// service cannot read.
	state, _ := term.GetState(terminal)
	interrupted := make(chan os.Signal, 1)
	watch := func() { signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP) }
	watch()
	go func() {
		<-interrupted
		signal.Ignore(syscall.SIGPIPE) // the terminal may be gone
		if state != nil {
			_ = term.Restore(terminal, state)
		}
		w.abort()
		fmt.Fprintln(out, "\n已中断。重新运行 setup 可以继续。")
		os.Exit(130)
	}()
	w.critical = func(change func() error) error {
		release := holdSignals()
		signal.Stop(interrupted)
		defer watch()
		defer release()
		return change()
	}
	return w.run(context.Background())
}

func tryListen(address string) error {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	if err := listener.Close(); err != nil {
		return err
	}
	// Windows lets a wildcard address share the port with a program on the
	// loopback address, such as an old relay behind Caddy.
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host != "" && (ip == nil || !ip.IsUnspecified()) {
		return nil
	}
	if listener, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", port)); err != nil {
		return err
	}
	return listener.Close()
}

func (w *setupWizard) say(format string, args ...any) { fmt.Fprintf(w.out, format+"\n", args...) }

// ask returns fallback for an empty answer.
func (w *setupWizard) ask(question, fallback string) (string, error) {
	if fallback != "" {
		question += " [" + fallback + "]"
	}
	answer, err := w.prompt.line(question + "：")
	if err != nil {
		return "", err
	}
	if answer = strings.TrimSpace(answer); answer == "" {
		return fallback, nil
	}
	return answer, nil
}

func (w *setupWizard) confirm(question string, fallback bool) (bool, error) {
	options := "y/N"
	if fallback {
		options = "Y/n"
	}
	for {
		answer, err := w.prompt.line(question + " [" + options + "]：")
		if err != nil {
			return false, err
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "":
			return fallback, nil
		case "y", "yes", "是":
			return true, nil
		case "n", "no", "否":
			return false, nil
		}
		w.say("请输入 y 或 n。")
	}
}

func (w *setupWizard) onAbort(restore func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.undo = append(w.undo, restore)
}

func (w *setupWizard) keepChanges() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.undo = nil
}

// abort restores what a running service needs, newest change first. After
// Ctrl+C it can be called twice at once; the second caller must wait, because
// it ends the process.
func (w *setupWizard) abort() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := len(w.undo) - 1; i >= 0; i-- {
		w.undo[i]()
	}
	w.undo = nil
	_ = w.handOver()
}

func (w *setupWizard) run(ctx context.Context) (err error) {
	defer func() {
		clear(w.password)
		if err != nil {
			w.abort()
		}
	}()
	steps := []struct {
		title string
		run   func(context.Context) error
	}{
		{"检查环境", w.checkEnvironment},
		{"基本设置", w.askSettings},
		{"测试上游", w.testUpstream},
		{"HTTPS 证书", w.setUpCertificate},
		{"播放账号", w.setUpAccount},
		{"系统服务和防火墙", w.setUpService},
		{"验证", w.verify},
	}
	for i, step := range steps {
		w.say("\n== %d/%d %s ==", i+1, len(steps), step.title)
		if err := step.run(ctx); err != nil {
			return err
		}
		if err := w.handOver(); err != nil {
			return fmt.Errorf("设置文件所有者：%w", err)
		}
	}
	return nil
}

func (w *setupWizard) checkEnvironment(context.Context) error {
	if err := w.system.Privileged(); err != nil {
		return err
	}
	var err error
	if w.service, err = w.system.FindService(w.name); err != nil {
		return err
	}
	directory := filepath.Dir(w.exe)
	w.configPath = filepath.Join(directory, "config.json")
	if w.service != nil {
		if !sameFile(w.service.exe, w.exe) {
			return fmt.Errorf("已有同名服务 %s，它运行的是另一个程序：%s\n"+
				"如果那是本程序的安装目录，请停止服务，用新程序替换那里的文件，再在那里运行 setup。\n"+
				"如果那是旧的服务封装工具，请先用它自己的命令删除该服务，再重新运行 setup", w.name, w.service.exe)
		}
		if w.service.config != "" {
			w.configPath = w.service.config
		}
		w.say("已安装服务 %s，将沿用现有设置。", w.name)
	} else {
		w.say("安装目录：%s", directory)
		w.say("服务会一直从这里运行，安装后不要移动或删除这个目录。")
		ok, err := w.confirm("就安装在这里吗？", true)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("请把整个目录移到要长期存放的位置，再重新运行 setup")
		}
	}
	w.values = defaultFileConfig()
	err = readConfigFile(w.configPath, &w.values)
	switch {
	case err == nil:
		w.hasConfig = true
	case errors.Is(err, fs.ErrNotExist):
		w.values.Quality = "1080p"
	default:
		return fmt.Errorf("现有配置无法读取，请修正或改名后重试：%w", err)
	}
	w.saved = w.values
	if others := w.system.OtherServices(); len(others) > 0 {
		w.say("发现可能属于旧部署的服务：%s", strings.Join(others, "、"))
		w.say("setup 不会改动它们。本项目的旧服务不再需要，请另开管理员窗口停止并禁用它；只停止的话，电脑重启后它会再次占用端口：")
		if runtime.GOOS == "windows" {
			w.say("  Stop-Service 服务名; Set-Service 服务名 -StartupType Disabled")
		} else {
			w.say("  sudo systemctl disable --now 服务名")
		}
		w.say("Caddy 只服务于本项目时也这样处理；还服务于其他网站时，只从 Caddyfile 删除播放域名的站点。")
	}
	return w.chooseAccount(directory)
}

// chooseAccount selects the Linux user that runs the service and owns its
// files.
func (w *setupWizard) chooseAccount(directory string) error {
	accounts := w.system.Accounts()
	if accounts == nil {
		return nil
	}
	if w.service != nil {
		w.account = w.service.user
		return nil
	}
	owner, err := accounts.Owner(directory)
	if err != nil {
		return err
	}
	suggestion := "tvb"
	if underAny(directory, "/home") && owner != "root" {
		suggestion = owner // other accounts cannot enter a home directory
	}
	name := ""
	for name == "" {
		if name, err = w.ask("运行服务的 Linux 用户（不存在时自动创建）", suggestion); err != nil {
			return err
		}
		if name == "root" || !systemdUserPattern.MatchString(name) {
			w.say("请使用普通用户名，不能是 root。")
			name = ""
		}
	}
	if owner != name {
		switch filepath.Dir(directory) {
		case "/", "/usr", "/usr/local", "/var", "/home":
			return fmt.Errorf("%s 是系统或用户目录，不能交给服务用户。请把程序移到单独的目录，例如 /opt/tvb-transfer，再重新运行 setup", directory)
		}
		ok, err := w.confirm(fmt.Sprintf("目录 %s 将归用户 %s 所有，继续吗？", directory, name), true)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("已取消")
		}
	}
	if !accounts.Exists(name) {
		if err := accounts.Create(name, directory); err != nil {
			return fmt.Errorf("创建用户 %s：%w", name, err)
		}
		w.say("已创建用户 %s。", name)
	}
	if owner != name {
		if err := accounts.Give(name, false, directory); err != nil {
			return err
		}
	}
	w.account = name
	return nil
}

// handOver gives files created by root to the service account.
func (w *setupWizard) handOver() error {
	if w.account == "" || w.account == "root" || w.cfg.baseDir == "" {
		return nil
	}
	base := w.cfg.baseDir
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return err
	}
	// Files elsewhere, also behind a symbolic link, may belong to another
	// program. Replacing them keeps their owner.
	inside := func(path string) bool {
		parent, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return false
		}
		relative, err := filepath.Rel(realBase, filepath.Join(parent, filepath.Base(path)))
		return err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
	}
	var paths []string
	for _, path := range []string{w.configPath, w.backupPath(), w.cfg.auth.usersFile, w.cfg.auth.usersFile + ".lock",
		w.cfg.auth.devicesFile, w.cfg.auth.devicesFile + ".lock",
		filepath.Join(base, ".secrets"), filepath.Join(base, ".acme"),
		w.cfg.tls.certFile, w.cfg.tls.keyFile, filepath.Dir(w.cfg.tls.certFile), filepath.Dir(w.cfg.tls.keyFile)} {
		if inside(path) {
			paths = append(paths, path)
		}
	}
	return w.system.Accounts().Give(w.account, true, paths...)
}

func (w *setupWizard) backupPath() string {
	return filepath.Join(filepath.Dir(w.configPath), ".config.json.bak")
}

// resolve validates the answers and derives the runtime configuration.
func (w *setupWizard) resolve() error {
	cfg, err := validateConfig(w.values, 6)
	if err != nil {
		return err
	}
	cfg.configPath, cfg.baseDir = w.configPath, filepath.Dir(w.configPath)
	cfg.resolvePaths()
	w.cfg = cfg
	return nil
}

func (w *setupWizard) askSettings(context.Context) error {
	w.say("方括号中是默认值，直接按回车即可采用。")
	v := &w.values
	if !v.TLS.Enabled || !v.Auth.Enabled {
		w.say("现有配置关闭了 HTTPS 或账号认证，setup 会把两者都打开。")
		v.TLS.Enabled, v.Auth.Enabled = true, true
	}
	domain := v.TLS.ServerName
	if domain == placeholderServerName {
		domain = ""
	}
	for {
		answer, err := w.ask("播放域名（只填域名，例如 tv.你的域名.com）", domain)
		if err != nil {
			return err
		}
		answer = strings.ToLower(strings.TrimSuffix(answer, "."))
		if validTLSHostname(answer) && strings.Contains(answer, ".") && net.ParseIP(answer) == nil && answer != placeholderServerName {
			v.TLS.ServerName = answer
			break
		}
		w.say("请填写自己的域名，不带 https://、端口或路径，也不能是 IP 地址。")
	}
	if ip := net.ParseIP(v.ListenHost); v.ListenHost == "localhost" || ip != nil && ip.IsLoopback() {
		ok, err := w.confirm("现有配置只允许本机访问，改为允许其他设备访问吗？", true)
		if err != nil {
			return err
		}
		if ok {
			v.ListenHost = "0.0.0.0"
		}
	}
	for port := v.ListenPort; ; {
		answer, err := w.ask("本机端口", strconv.Itoa(port))
		if err != nil {
			return err
		}
		number, err := strconv.Atoi(answer)
		if err != nil || number < 1 || number > 65535 {
			w.say("端口是 1 到 65535 之间的数字。")
			continue
		}
		v.ListenPort, port = number, number
		if w.service != nil && w.service.running && number == w.saved.ListenPort {
			break // held by our own service
		}
		err = w.listen(net.JoinHostPort(strings.Trim(v.ListenHost, "[]"), answer))
		if err == nil {
			break
		}
		if user := w.system.PortUser(number); user != "" {
			w.say("端口 %d 正被 %s 使用。停止它并禁止它自动启动，然后按回车重试，或输入另一个端口。", number, user)
		} else {
			w.say("端口 %d 不能使用：%v\n请处理后按回车重试，或输入另一个端口。", number, err)
		}
	}
	for {
		answer, err := w.ask("路由器或云平台对外的公网端口（只在局域网观看请填 0）", "8443")
		if err != nil {
			return err
		}
		number, err := strconv.Atoi(answer)
		if err == nil && number >= 0 && number <= 65535 {
			w.publicPort = number
			break
		}
		w.say("请输入 0 到 65535 之间的数字。")
	}
	if err := w.askProxy(); err != nil {
		return err
	}
	for {
		answer, err := w.ask("画质（1080p、720p 或 auto）", v.Quality)
		if err != nil {
			return err
		}
		if answer = strings.ToLower(answer); answer == "1080p" || answer == "720p" || answer == "auto" {
			v.Quality = answer
			break
		}
		w.say("请输入 1080p、720p 或 auto。")
	}
	return w.resolve()
}

func (w *setupWizard) askProxy() error {
	for {
		// A proxy URL can contain a password.
		shown := w.values.Proxy
		if parsed, err := url.Parse(shown); err == nil {
			shown = parsed.Redacted()
		}
		answer, err := w.ask("访问 TVB 使用的 HTTP 代理", shown)
		if err != nil {
			return err
		}
		previous := w.values.Proxy
		if answer != shown {
			w.values.Proxy = answer
		}
		if err = w.resolve(); err == nil {
			return nil
		}
		w.values.Proxy = previous
		if w.resolve() != nil {
			return fmt.Errorf("现有配置有错误，请先修正：%w", err)
		}
		w.say("格式不对，应类似 http://127.0.0.1:7897。")
	}
}

func (w *setupWizard) testUpstream(ctx context.Context) error {
	for {
		w.say("正在经代理下载几个直播分片，最多两分钟……")
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		result, err := w.probe(probeCtx, w.cfg)
		cancel()
		if err == nil {
			w.say("上游正常：%s，下载 %.0f 秒的内容用了 %.1f 秒。", result.variant, result.media, result.download)
			if result.download >= result.media {
				w.say("注意：下载比播放还慢，观看时会卡顿。请改善代理线路，或改用 720p。")
			}
			break
		}
		w.say("不能从 TVB 取得直播：%v", err)
		w.say("请检查代理是否已启动、能否访问香港网站。")
		answer, err := w.ask("按回车重试，输入 p 修改代理，输入 s 跳过这一步", "")
		if err != nil {
			return err
		}
		if strings.EqualFold(answer, "s") {
			w.say("已跳过。上游恢复之前不能播放。")
			break
		}
		if strings.EqualFold(answer, "p") {
			if err := w.askProxy(); err != nil {
				return err
			}
		}
	}
	if w.service != nil {
		return nil // written together with the restart
	}
	return w.writeConfig()
}

// encodeConfig keeps the field order of the template. The renewal options are
// written only if they were changed: versions before 1.2.0 reject them.
func encodeConfig(values fileConfig) ([]byte, error) {
	type tlsSection struct {
		Enabled      bool   `json:"enabled"`
		ServerName   string `json:"server_name"`
		CertFile     string `json:"cert_file"`
		KeyFile      string `json:"key_file"`
		AutoRenew    *bool  `json:"auto_renew,omitempty"`
		DNSResolvers string `json:"dns_resolvers,omitempty"`
	}
	section := tlsSection{Enabled: values.TLS.Enabled, ServerName: values.TLS.ServerName, CertFile: values.TLS.CertFile, KeyFile: values.TLS.KeyFile}
	if !values.TLS.AutoRenew {
		section.AutoRenew = new(bool)
	}
	if values.TLS.DNSResolvers != defaultDNSResolvers {
		section.DNSResolvers = values.TLS.DNSResolvers
	}
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	err := encoder.Encode(struct {
		fileConfig
		TLS tlsSection `json:"tls"`
	}{values, section})
	return body.Bytes(), err
}

func (w *setupWizard) configChanged() bool { return !w.hasConfig || w.values != w.saved }

func (w *setupWizard) writeConfig() error {
	if !w.configChanged() {
		return nil
	}
	body, err := encodeConfig(w.values)
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o600)
	if w.hasConfig {
		old, err := os.ReadFile(w.configPath)
		if err != nil {
			return err
		}
		if info, err := os.Stat(w.configPath); err == nil {
			mode = info.Mode().Perm()
		}
		if err := writeFileAtomic(w.backupPath(), old); err != nil {
			return fmt.Errorf("备份配置：%w", err)
		}
		if w.service != nil {
			w.onAbort(func() {
				if writeFileAtomic(w.configPath, old) == nil {
					_ = os.Chmod(w.configPath, mode)
				}
			})
		}
	}
	if err := writeFileAtomic(w.configPath, body); err != nil {
		return fmt.Errorf("保存配置：%w", err)
	}
	if err := os.Chmod(w.configPath, mode); err != nil {
		return err
	}
	w.saved, w.hasConfig = w.values, true
	w.say("设置已保存到 %s。", w.configPath)
	return nil
}

func (w *setupWizard) setUpCertificate(ctx context.Context) error {
	manager, err := w.newManager(w.cfg)
	if err != nil {
		return err
	}
	if manager.current() != nil && !manager.setUp() {
		w.say("已有有效证书，但还没有设置自动续期。")
		ok, err := w.confirm("现在设置自动续期吗（需要阿里云 AccessKey）？", true)
		if err != nil {
			return err
		}
		if !ok {
			w.say("沿用现有证书，到期前需要自己更换。")
			return nil
		}
	}
	if w.service != nil && w.cfg.tls.serverName != strings.ToLower(strings.TrimSuffix(w.saved.TLS.ServerName, ".")) {
		// The running service still uses the old name until step 6 succeeds.
		if key, err := os.ReadFile(w.cfg.tls.keyFile); err == nil {
			w.onAbort(func() { _ = writeFileAtomic(w.cfg.tls.keyFile, key) })
		}
		if chain, err := os.ReadFile(w.cfg.tls.certFile); err == nil {
			w.onAbort(func() { _ = writeCertificate(w.cfg.tls.certFile, chain) })
		}
	}
	for options := (certOptions{}); ; {
		err := manager.setup(ctx, options, w.prompt, w.out)
		if err == nil {
			return nil
		}
		w.say("证书没有办好：%v", err)
		if manager.current() != nil {
			w.say("现有证书仍然有效，先继续。以后可以运行 cert setup 再试。")
			return nil
		}
		again, askErr := w.ask("按回车重试，输入 k 重新输入 AccessKey，输入 q 退出", "")
		if askErr != nil {
			return askErr
		}
		if strings.EqualFold(again, "q") && w.service != nil {
			return errors.New("没有有效证书，不能继续。常见原因见 CERTIFICATES.md。服务仍使用原来的设置；这次填写的设置没有保存，重新运行 setup 时需要再填一次")
		}
		if strings.EqualFold(again, "q") {
			return errors.New("没有有效证书，不能继续。常见原因见 CERTIFICATES.md；处理后重新运行 setup，已填的设置会保留")
		}
		options.replaceKeys = strings.EqualFold(again, "k") || errors.Is(err, errBadCredentials)
	}
}

func (w *setupWizard) setUpAccount(context.Context) error {
	users, err := loadUserDatabase(w.cfg.auth.usersFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var enabled []string
	for name, user := range users {
		if !user.Disabled {
			enabled = append(enabled, name)
		}
	}
	if len(enabled) == 0 {
		devices, err := loadDeviceDatabase(w.cfg.auth.devicesFile)
		if err == nil {
			w.say("已绑定 %d 台电视，没有可用的密码账号。只用电视客户端观看时不需要密码账号。", len(devices.Accounts))
			more, err := w.confirm("添加一个密码账号（供 VLC 等播放器使用）吗？", false)
			if err != nil || !more {
				w.tvOnly = err == nil
				return err
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	} else {
		w.say("已有 %d 个可用的播放账号。", len(enabled))
		more, err := w.confirm("再添加一个账号吗？", false)
		if err != nil || !more {
			return err
		}
	}
	for {
		name, err := w.ask("播放账号的用户名", "viewer")
		if err != nil {
			return err
		}
		if validateUsername(name) != nil {
			w.say("用户名只能用英文字母、数字和 . _ -，最多 64 个字符。")
			continue
		}
		actions := []string{"add"}
		if user, exists := users[name]; exists {
			question := "这个账号已存在，修改它的密码吗？"
			actions = []string{"passwd"}
			if user.Disabled {
				question = "这个账号已存在但被停用，设置新密码并启用它吗？"
				actions = append(actions, "enable")
			}
			change, err := w.confirm(question, false)
			if err != nil {
				return err
			}
			if !change {
				continue
			}
		}
		password, err := w.askNewPassword()
		if err != nil {
			return err
		}
		for _, action := range actions {
			err := runUserCommandWithReader([]string{action, name}, w.cfg.auth.usersFile, io.Discard,
				func(string) ([]byte, error) { return bytes.Clone(password), nil })
			if err != nil {
				return err
			}
		}
		w.username, w.password = name, password
		w.say("账号 %s 已保存。", name)
		return nil
	}
}

func (w *setupWizard) askNewPassword() ([]byte, error) {
	for {
		first, err := w.prompt.password("密码（至少 12 个字符，输入时不显示）：")
		if err != nil {
			return nil, err
		}
		if err := validateNewPassword(first); err != nil {
			w.say("密码不符合要求：需要 12 个字符以上，且不能过长或包含控制字符。")
			continue
		}
		second, err := w.prompt.password("再输入一次：")
		if err != nil {
			return nil, err
		}
		same := subtle.ConstantTimeCompare(first, second) == 1
		clear(second)
		if same {
			return first, nil
		}
		clear(first)
		w.say("两次输入不一致，请重新输入。")
	}
}

func (w *setupWizard) setUpService(ctx context.Context) error {
	running := w.service != nil && w.service.running
	if running && !w.configChanged() && w.healthy(ctx, w.cfg) == nil {
		if output, err := w.system.Check(ctx, w.account, w.exe, w.configPath); err != nil {
			return fmt.Errorf("服务正在运行，但下次启动会失败：%w\n%s", err, strings.TrimSpace(output))
		}
		w.say("服务已在运行，设置没有变化，不需要重启。")
		w.keepChanges()
	} else {
		question := "安装并启动系统服务（开机自动运行）吗？"
		if running {
			question = "用新设置重启服务吗？正在观看的画面会中断几秒。"
		} else if w.service != nil {
			question = "启动服务吗？"
		}
		ok, err := w.confirm(question, true)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("已取消，服务没有改动。重新运行 setup 可以继续")
		}
		w.say("正在启动并检查，最多两分钟，请不要关闭窗口……")
		if err := w.critical(func() error { return w.changeService(ctx) }); err != nil {
			return err
		}
		w.say("服务正在运行。")
	}
	note, err := w.system.OpenFirewall(w.exe, w.values.ListenPort, w.publicPort == 0)
	if err != nil {
		w.say("防火墙没有设置成功：%v\n其他设备可能连不上，请手动放行 TCP %d。", err, w.values.ListenPort)
	} else if note != "" {
		w.say("%s", note)
	}
	return nil
}

// changeService starts the service with the new settings. If it does not run
// correctly, the previous settings and state come back.
func (w *setupWizard) changeService(ctx context.Context) error {
	var detail bytes.Buffer
	control := w.control(&detail)
	options := serviceOptions{name: w.name, exePath: w.exe, configPath: w.configPath, user: w.account, userSet: w.account != ""}
	touched := false
	err := func() error {
		if err := w.writeConfig(); err != nil {
			return err
		}
		if err := w.handOver(); err != nil {
			return err
		}
		if output, err := w.system.Check(ctx, w.account, w.exe, w.configPath); err != nil {
			return fmt.Errorf("启动前的检查没有通过：%w\n%s", err, strings.TrimSpace(output))
		}
		touched = true
		var err error
		switch {
		case w.service == nil:
			err = control.Install(options)
		case w.service.running:
			err = control.Restart(options)
		default:
			err = control.Start(options)
		}
		if err != nil {
			return fmt.Errorf("%w\n%s", err, strings.TrimSpace(detail.String()))
		}
		return w.healthy(ctx, w.cfg)
	}()
	if err == nil {
		w.keepChanges()
		return nil
	}
	w.abort()
	hint := w.system.LogHint(w.name)
	switch {
	case !touched:
		return fmt.Errorf("%w\n服务没有改动", err)
	case w.service == nil:
		if removeErr := control.Uninstall(options); removeErr != nil {
			return fmt.Errorf("服务没有正常启动：%w\n也没能删除它：%w。日志：%s", err, removeErr, hint)
		}
		return fmt.Errorf("服务没有正常启动，已删除：%w\n日志：%s", err, hint)
	case !w.service.running:
		_ = control.Stop(options)
		if runtime.GOOS == "windows" {
			// The recovery policy may already have scheduled a restart.
			time.Sleep(windowsRecoveryActionsDelay)
			_ = control.Stop(options)
		}
		return fmt.Errorf("服务没有正常启动，已恢复原设置：%w\n日志：%s", err, hint)
	}
	restoreErr := control.Restart(options)
	if restoreErr == nil {
		if old, _, _, parseErr := parseConfig([]string{"-config", w.configPath}); parseErr != nil {
			restoreErr = parseErr
		} else {
			restoreErr = w.healthy(ctx, old)
		}
	}
	if restoreErr != nil {
		return fmt.Errorf("新设置不能运行：%w\n已恢复原设置，但服务仍不正常：%w。日志：%s", err, restoreErr, hint)
	}
	return fmt.Errorf("新设置不能运行，已恢复原设置，服务正在运行：%w\n日志：%s", err, hint)
}

func (w *setupWizard) verify(ctx context.Context) error {
	if w.username == "" && !w.tvOnly {
		name, err := w.ask("输入一个已有账号来测试登录（按回车跳过）", "")
		if err != nil {
			return err
		}
		if name != "" {
			if w.password, err = w.prompt.password("密码："); err != nil {
				return err
			}
			w.username = name
		}
	}
	problem := w.verifyPlayback(ctx)
	if problem == nil && w.username != "" {
		w.say("本机验证通过：证书、登录和直播清单都正常。")
	} else if problem == nil {
		w.say("服务应答正常，证书有效。没有测试登录和播放。")
	}
	if problem == nil {
		if err := w.offerOldRenewal(); err != nil {
			return err
		}
	}
	w.summary(ctx)
	if problem != nil {
		return fmt.Errorf("服务已安装，但验证没有通过：%w", problem)
	}
	return nil
}

// verifyPlayback connects like a player does, except that it always reaches
// this computer. The certificate is verified.
func (w *setupWizard) verifyPlayback(ctx context.Context) error {
	address, err := localAddress(w.cfg.listen)
	if err != nil {
		return err
	}
	base := "https://" + net.JoinHostPort(w.cfg.tls.serverName, strconv.Itoa(w.values.ListenPort))
	client := &http.Client{Timeout: 45 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: w.roots},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, address)
		},
	}}
	defer client.CloseIdleConnections()
	get := func(path string) (int, []byte, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return 0, nil, err
		}
		if w.username != "" {
			request.SetBasicAuth(w.username, string(w.password))
		}
		response, err := client.Do(request)
		if err != nil {
			return 0, nil, err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		return response.StatusCode, body, err
	}
	status, _, err := get("/healthz")
	switch {
	case err != nil:
		return err
	case w.username == "" && status == http.StatusUnauthorized:
		return nil
	case status == http.StatusUnauthorized:
		return errors.New("用户名或密码不对")
	case status != http.StatusOK:
		return fmt.Errorf("服务返回 HTTP %d", status)
	}
	for attempt := 1; ; attempt++ {
		status, body, err := get("/hls/live.m3u8")
		if err == nil && status == http.StatusOK && bytes.HasPrefix(body, []byte("#EXTM3U")) {
			return nil
		}
		if attempt == 3 {
			if err != nil {
				return err
			}
			return fmt.Errorf("登录成功，但取不到直播清单（HTTP %d），请检查代理", status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// offerOldRenewal removes the schedule of issue-renew-cert once the service
// can renew the certificate.
func (w *setupWizard) offerOldRenewal() error {
	manager, err := w.newManager(w.cfg)
	if err != nil || manager.renewalOff || !manager.setUp() {
		return nil
	}
	remove := w.system.OldRenewal()
	if remove == nil {
		return nil
	}
	ok, err := w.confirm("服务会自己续期证书，旧的续期任务 tvb-transfer-renew 不再需要。删除它吗？", true)
	if err != nil || !ok {
		return err
	}
	if err := remove(); err != nil {
		w.say("没能删除旧任务：%v\n保留它不影响播放，可以按 CERTIFICATES.md 手动删除。", err)
		return nil
	}
	w.say("旧的续期任务已删除。")
	return nil
}

func (w *setupWizard) summary(ctx context.Context) {
	port := w.publicPort
	if port == 0 {
		port = w.values.ListenPort
	}
	host := w.cfg.tls.serverName
	if port != 443 {
		host = net.JoinHostPort(host, strconv.Itoa(port))
	}
	local, healthy := localIP(), "登录后应显示 ok"
	if w.tvOnly {
		healthy = "显示 TV login required（HTTP 401）就说明服务能连上"
	}
	w.say("\n播放地址：https://%s/hls/live.m3u8", host)
	w.say("\n接下来：")
	if w.publicPort == 0 {
		w.say("1. 在路由器的本地 DNS 中，把 %s 指向 %s。", w.cfg.tls.serverName, local)
		w.say("2. 用同一网络中的手机打开 https://%s/healthz，%s。", host, healthy)
	} else {
		w.say("1. 在路由器或云平台上，把公网 TCP %d 转发到 %s 的 TCP %d。", w.publicPort, local, w.values.ListenPort)
		w.say("2. 把域名 %s 解析到你的公网 IP。", w.cfg.tls.serverName)
		w.say("3. 手机关闭 Wi-Fi，用移动网络打开 https://%s/healthz，%s。", host, healthy)
	}
	if w.tvOnly {
		w.say("没有密码账号，播放地址只供已绑定的电视使用。没有绑定的电视会显示二维码，用手机扫描即可绑定。")
	}
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if addresses, err := net.DefaultResolver.LookupHost(lookup, w.cfg.tls.serverName); err != nil {
		w.say("提示：域名现在还查不到解析记录。")
	} else {
		w.say("域名现在解析到：%s", strings.Join(addresses, "、"))
	}
	w.say("日志：%s", w.system.LogHint(w.name))
}

// localIP returns the address other devices in the network use. Connecting a
// UDP socket sends nothing.
func localIP() string {
	connection, err := net.Dial("udp", "223.5.5.5:53")
	if err != nil {
		return "本机的局域网 IP"
	}
	defer connection.Close()
	return connection.LocalAddr().(*net.UDPAddr).IP.String()
}
