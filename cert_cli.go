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
}

func terminalPrompter(in *os.File, out io.Writer) certPrompter {
	interactive := func() error {
		if in == nil || !term.IsTerminal(int(in.Fd())) {
			return errors.New("cert setup requires an interactive terminal")
		}
		return nil
	}
	return certPrompter{
		line: func(prompt string) (string, error) {
			if err := interactive(); err != nil {
				return "", err
			}
			fmt.Fprint(out, prompt)
			answer, err := bufio.NewReader(in).ReadString('\n')
			return strings.TrimSpace(answer), err
		},
		secret: func(prompt string) (string, error) {
			if err := interactive(); err != nil {
				return "", err
			}
			fmt.Fprint(out, prompt)
			answer, err := term.ReadPassword(int(in.Fd()))
			fmt.Fprintln(out)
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
		fmt.Fprintf(out, "Using the AliDNS credentials stored in %s.\n", m.secretsDir)
	case err != nil && !errors.Is(err, errCertNotSetUp) && !options.replaceKeys:
		return err
	default:
		fmt.Fprintln(out, "Enter the AccessKey of a dedicated Alibaba Cloud RAM user (see CERTIFICATES.md). The input is hidden.")
		var credentials certCredentials
		if credentials.id, err = prompt.secret("AccessKey ID: "); err != nil {
			return err
		}
		if credentials.secret, err = prompt.secret("AccessKey Secret: "); err != nil {
			return err
		}
		if credentials.id == "" || credentials.secret == "" {
			return errors.New("both values are required; nothing was saved")
		}
		fmt.Fprintln(out, "Testing them with a temporary DNS record...")
		if err := m.testCredentials(ctx, credentials); err != nil {
			return fmt.Errorf("the credentials do not work, nothing was saved: %w", err)
		}
		if err := m.saveCredentials(credentials); err != nil {
			return fmt.Errorf("save credentials: %w", err)
		}
		fmt.Fprintf(out, "Saved in %s.\n", m.secretsDir)
	}
	err = m.register(ctx, func(terms string) error {
		fmt.Fprintf(out, "Let's Encrypt subscriber agreement: %s\n", terms)
		answer, err := prompt.line("Type yes if you have read it and agree: ")
		if err != nil {
			return err
		}
		if !strings.EqualFold(answer, "yes") {
			return errors.New("the agreement was not accepted; no certificate was requested")
		}
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Checking the certificate for %s. A new one can take several minutes.\n", m.domain)
	if _, err := m.check(ctx, false); err != nil {
		return err
	}
	if err := m.describe(out); err != nil {
		return err
	}
	if options.staging {
		fmt.Fprintln(out, "This is a test certificate. Run setup again without -staging for the real one.")
		return nil
	}
	if m.renewalOff {
		return nil
	}
	fmt.Fprintln(out, "If you scheduled the older issue-renew-cert script, remove that task: it is no longer needed.")
	return nil
}
