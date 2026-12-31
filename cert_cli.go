package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"
)

const certUsage = `Usage: tvb-transfer cert <action> [options]

Actions:
  setup    store AliDNS credentials, accept the Let's Encrypt terms and issue
           the first certificate; afterwards the relay renews it by itself
  renew    check now and renew if due (-force: renew in any case)
  status   show the expiry date and whether automatic renewal is set up

Options:`

// certPrompter reads from the terminal. Credentials are never accepted as
// flags or environment variables.
type certPrompter struct {
	line   func(prompt string) (string, error)
	secret func(prompt string) (string, error)
	// password returns the input unchanged; the caller clears it.
	password func(prompt string) ([]byte, error)
}

var errBadCredentials = errors.New("凭据无效，没有保存")

func terminalPrompter(in *os.File, out io.Writer) certPrompter {
	interactive := func() error {
		if in == nil || !term.IsTerminal(int(in.Fd())) {
			return errors.New("需要在终端中交互运行")
		}
		return nil
	}
	password := func(prompt string) ([]byte, error) {
		if err := interactive(); err != nil {
			return nil, err
		}
		fmt.Fprint(out, prompt)
		answer, err := term.ReadPassword(int(in.Fd()))
		fmt.Fprintln(out)
		return answer, err
	}
	return certPrompter{
		password: password,
		line: func(prompt string) (string, error) {
			if err := interactive(); err != nil {
				return "", err
			}
			fmt.Fprint(out, prompt)
			answer, err := bufio.NewReader(in).ReadString('\n')
			return strings.TrimSpace(answer), err
		},
		secret: func(prompt string) (string, error) {
			answer, err := password(prompt)
			return strings.TrimSpace(string(answer)), err
		},
	}
}

type certOptions struct {
	config                      string
	staging, force, replaceKeys bool
}

func runCertCLI(args []string, out io.Writer) error {
	var options certOptions
	flags := flag.NewFlagSet("tvb-transfer cert", flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		fmt.Fprintln(out, certUsage)
		flags.PrintDefaults()
	}
	flags.StringVar(&options.config, "config", "", "config file; defaults to config.json next to the program")
	flags.BoolVar(&options.staging, "staging", false, "use the Let's Encrypt test authority and .acme-staging/.certs-staging; players do not trust the result")
	flags.BoolVar(&options.force, "force", false, "renew: request a new certificate even if the current one is not due")
	flags.BoolVar(&options.replaceKeys, "replace-credentials", false, "setup: enter new AliDNS credentials even if some are stored")
	if len(args) == 0 {
		flags.Usage()
		return errors.New("cert: missing action")
	}
	action := args[0]
	if action != "setup" && action != "renew" && action != "status" {
		flags.Usage()
		if strings.HasPrefix(action, "-h") || action == "--help" || action == "help" {
			return nil
		}
		return fmt.Errorf("cert: unknown action %q; use setup, renew or status", action)
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("cert %s: unexpected arguments %q; options go after the action", action, flags.Args())
	}
	var configArgs []string
	if options.config != "" {
		configArgs = []string{"-config", options.config}
	}
	cfg, _, _, err := parseConfig(configArgs)
	if err != nil {
		return err
	}
	manager, err := newCertManager(cfg, options.staging)
	if err != nil {
		return err
	}
	if action == "status" {
		return manager.describe(out)
	}
	if err := checkFileOwner(cfg.baseDir); err != nil {
		return err
	}
	if action == "setup" {
		return manager.setup(context.Background(), options, terminalPrompter(os.Stdin, out), out)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	deployed, err := manager.check(ctx, options.force)
	if err != nil {
		return err
	}
	if !deployed {
		fmt.Fprintln(out, "The certificate is not due for renewal.")
	}
	return manager.describe(out)
}

// setup stores what renewals need and issues a certificate if none is due to
// be reused. Every step that was already done is skipped.
func (m *certManager) setup(ctx context.Context, options certOptions, prompt certPrompter, out io.Writer) error {
	_, err := m.loadCredentials()
	switch {
	case err == nil && !options.replaceKeys:
		fmt.Fprintf(out, "沿用已保存的阿里云凭据（%s）。\n", m.secretsDir)
	case err != nil && !errors.Is(err, errCertNotSetUp) && !options.replaceKeys:
		return err
	default:
		fmt.Fprintln(out, "请输入阿里云专用 RAM 用户的 AccessKey（准备方法见 CERTIFICATES.md），输入时不显示。")
		var credentials certCredentials
		if credentials.id, err = prompt.secret("AccessKey ID："); err != nil {
			return err
		}
		if credentials.secret, err = prompt.secret("AccessKey Secret："); err != nil {
			return err
		}
		if credentials.id == "" || credentials.secret == "" {
			return fmt.Errorf("%w：两项都要填写", errBadCredentials)
		}
		fmt.Fprintln(out, "正在用一条临时 DNS 记录测试凭据……")
		if err := m.testCredentials(ctx, credentials); err != nil {
			return fmt.Errorf("%w：%w", errBadCredentials, err)
		}
		if err := m.saveCredentials(credentials); err != nil {
			return fmt.Errorf("保存凭据：%w", err)
		}
		fmt.Fprintf(out, "凭据有效，已保存在 %s。\n", m.secretsDir)
	}
	err = m.register(ctx, func(terms string) error {
		fmt.Fprintf(out, "Let's Encrypt 用户协议：%s\n", terms)
		answer, err := prompt.line("已阅读并同意请输入 yes：")
		if err != nil {
			return err
		}
		if !strings.EqualFold(answer, "yes") {
			return errors.New("没有同意协议，未申请证书")
		}
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "正在检查 %s 的证书，申请新证书可能需要几分钟……\n", m.domain)
	if _, err := m.check(ctx, false); err != nil {
		return err
	}
	leaf := m.current()
	if leaf == nil {
		return errors.New("签发后仍没有有效证书")
	}
	fmt.Fprintf(out, "证书有效期至 %s。\n", leaf.NotAfter.Local().Format("2006-01-02"))
	if options.staging {
		fmt.Fprintln(out, "这是测试证书。去掉 -staging 再运行一次，申请正式证书。")
		return nil
	}
	if m.renewalOff {
		fmt.Fprintln(out, "注意：config.json 中 tls.auto_renew 为 false，服务不会自动续期。")
		return nil
	}
	fmt.Fprintln(out, "服务会自动续期。以前用脚本设置过续期任务的，现在可以删除。")
	return nil
}
