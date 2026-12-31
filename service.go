package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

const (
	defaultServiceName = "tvb-transfer"
	serviceDescription = "TVB news HLS relay with built-in HTTPS and account authentication"
	serviceUsage       = `Usage: tvb-transfer service <action> [options]

Actions:
  install     register and start the service (runs "<exe> -config <config>")
  uninstall   stop and remove the service
  start | stop | restart | status
  print-unit  print the generated systemd unit to stdout (no system changes)

Options:`
)

var serviceNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// serviceOptions is the resolved form of the service subcommand's flags.
type serviceOptions struct {
	name       string
	exePath    string // absolute, symlinks resolved
	configPath string // absolute, must exist for install/print-unit
	user       string
	userSet    bool
	noStart    bool
}

// serviceController is the platform service manager (Windows SCM, systemd).
type serviceController interface {
	Install(serviceOptions) error
	Uninstall(serviceOptions) error
	Start(serviceOptions) error
	Stop(serviceOptions) error
	Restart(serviceOptions) error
	Status(serviceOptions) error
}

// serviceCLI holds the process environment so the command is testable.
type serviceCLI struct {
	out        io.Writer
	executable func() (string, error)
	getwd      func() (string, error)
	controller func(io.Writer) serviceController
	systemd    func(io.Writer) *systemdController
}

func runServiceCLI(args []string, out io.Writer) error {
	return serviceCLI{
		out:        out,
		executable: os.Executable,
		getwd:      os.Getwd,
		controller: platformServiceController,
		systemd:    newSystemdController,
	}.run(args)
}

func (c serviceCLI) run(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "-help" || args[0] == "--help" || args[0] == "help" {
		flags := newServiceFlagSet(&serviceOptions{}, new(string))
		flags.SetOutput(c.out)
		flags.Usage()
		if len(args) == 0 {
			return errors.New("service: missing action")
		}
		return nil
	}
	action := args[0]
	switch action {
	case "install", "uninstall", "start", "stop", "restart", "status", "print-unit":
	default:
		return fmt.Errorf("service: unknown action %q; use install, uninstall, start, stop, restart, status or print-unit", action)
	}
	options, err := c.parse(action, args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if action == "print-unit" {
		unit, err := c.systemd(c.out).Unit(options)
		if err != nil {
			return err
		}
		_, err = io.WriteString(c.out, unit)
		return err
	}
	controller := c.controller(c.out)
	switch action {
	case "install":
		return controller.Install(options)
	case "uninstall":
		return controller.Uninstall(options)
	case "start":
		return controller.Start(options)
	case "stop":
		return controller.Stop(options)
	case "restart":
		return controller.Restart(options)
	default:
		return controller.Status(options)
	}
}

func newServiceFlagSet(options *serviceOptions, configPath *string) *flag.FlagSet {
	flags := flag.NewFlagSet("tvb-transfer service", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), serviceUsage)
		flags.PrintDefaults()
	}
	flags.StringVar(configPath, "config", "", "config file for the service; defaults to config.json next to the executable (install/print-unit)")
	flags.StringVar(&options.name, "name", defaultServiceName, "service name")
	flags.StringVar(&options.user, "user", "", "Linux only: account the service runs as; defaults to $SUDO_USER, root requires -user root")
	flags.BoolVar(&options.noStart, "no-start", false, "install: register and enable the service without starting it")
	return flags
}

func (c serviceCLI) parse(action string, args []string) (serviceOptions, error) {
	var options serviceOptions
	var configPath string
	flags := newServiceFlagSet(&options, &configPath)
	flags.SetOutput(c.out)
	if err := flags.Parse(args); err != nil {
		return options, err
	}
	if flags.NArg() != 0 {
		return options, fmt.Errorf("service %s: unexpected arguments %q; options go after the action", action, flags.Args())
	}
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "user" {
			options.userSet = true
		}
	})
	if !serviceNamePattern.MatchString(options.name) {
		return options, fmt.Errorf("service: invalid -name %q; use letters, digits, '.', '_' or '-'", options.name)
	}
	if action != "install" && action != "print-unit" {
		return options, nil
	}
	exe, err := c.executable()
	if err != nil {
		return options, fmt.Errorf("service: locate executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if exe, err = filepath.Abs(exe); err != nil {
		return options, fmt.Errorf("service: resolve executable path: %w", err)
	}
	options.exePath = exe
	if configPath == "" {
		configPath = filepath.Join(filepath.Dir(exe), "config.json")
	} else if !filepath.IsAbs(configPath) {
		cwd, err := c.getwd()
		if err != nil {
			return options, fmt.Errorf("service: locate working directory: %w", err)
		}
		configPath = filepath.Join(cwd, configPath)
	}
	options.configPath = filepath.Clean(configPath)
	info, err := os.Stat(options.configPath)
	if err != nil {
		return options, fmt.Errorf("service: config %s: %w (copy config.example.json to config.json, or pass -config)", options.configPath, err)
	}
	if !info.Mode().IsRegular() {
		return options, fmt.Errorf("service: config %s is not a regular file", options.configPath)
	}
	// Fail at install time rather than in a restart loop.
	if _, _, _, err := parseConfig([]string{"-config", options.configPath}); err != nil {
		return options, fmt.Errorf("service: config %s is invalid: %w", options.configPath, err)
	}
	return options, nil
}

// configArgument returns the value of -config in a service command line.
func configArgument(command []string) string {
	for i, argument := range command {
		if (argument == "-config" || argument == "--config") && i+1 < len(command) {
			return command[i+1]
		}
	}
	return ""
}
