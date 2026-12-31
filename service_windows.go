package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	windowsRecoveryResetSeconds = 24 * 60 * 60
	windowsControlTimeout       = 30 * time.Second
	eventIDInfo                 = 1
	eventIDError                = 2
)

func windowsRecoveryActions() []mgr.RecoveryAction {
	return []mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 10 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
	}
}

func platformServiceController(out io.Writer) serviceController {
	return windowsController{out: out}
}

// runPlatformService runs the relay under the SCM when the process was
// started as a Windows service, and reports false for console launches.
func runPlatformService(args []string) (bool, error) {
	isService, err := svc.IsWindowsService()
	if err != nil {
		return false, fmt.Errorf("detect Windows service mode: %w", err)
	}
	if !isService {
		return false, nil
	}
	// SCM starts services in %SystemRoot%\System32; relative paths in the
	// config must resolve next to the program instead.
	if exe, err := os.Executable(); err == nil {
		_ = os.Chdir(filepath.Dir(exe))
	}
	return true, svc.Run(defaultServiceName, &windowsService{args: args})
}

type windowsService struct {
	args []string
}

// Execute implements svc.Handler. svcArgs[0] is the installed service name.
func (h *windowsService) Execute(svcArgs []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending, WaitHint: 10_000}
	name := defaultServiceName
	if len(svcArgs) > 0 && serviceNamePattern.MatchString(svcArgs[0]) {
		name = svcArgs[0]
	}
	if exe, err := os.Executable(); err == nil {
		logPath := filepath.Join(filepath.Dir(exe), "logs", name+".log")
		if logFile, err := openRotatingFile(logPath, serviceLogMaxBytes, serviceLogBackups); err == nil {
			log.SetOutput(logFile)
			defer logFile.Close()
		}
	}
	events, err := eventlog.Open(name)
	if err != nil {
		events = nil
	} else {
		defer events.Close()
	}
	report := func(id uint32, message string) {
		log.Print(message)
		if events == nil {
			return
		}
		if id == eventIDError {
			_ = events.Error(id, message)
		} else {
			_ = events.Info(id, message)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	ready := make(chan struct{})
	go func() { done <- runWithContext(ctx, h.args, func() { close(ready) }) }()
	// Stay in StartPending until the certificate is loaded and the port is
	// bound, so "service start" reports startup failures instead of success.
	select {
	case <-ready:
	case err := <-done:
		if err == nil {
			err = errors.New("relay exited before listening")
		}
		report(eventIDError, fmt.Sprintf("service %s failed to start: %v", name, err))
		return true, 1
	}
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	report(eventIDInfo, "service "+name+" started")

	for {
		select {
		case err := <-done:
			if err == nil {
				err = errors.New("relay exited unexpectedly")
			}
			// A non-zero exit lets the SCM recovery actions restart us.
			report(eventIDError, fmt.Sprintf("service %s failed: %v", name, err))
			return true, 1
		case request := <-requests:
			switch request.Cmd {
			case svc.Interrogate:
				status <- request.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: 20_000}
				cancel()
				if err := <-done; err != nil {
					report(eventIDError, fmt.Sprintf("service %s stopped with error: %v", name, err))
					return true, 1
				}
				report(eventIDInfo, "service "+name+" stopped")
				return false, 0
			}
		}
	}
}

type windowsController struct {
	out io.Writer
}

func connectSCM() (*mgr.Mgr, error) {
	m, err := mgr.Connect()
	if err != nil {
		return nil, fmt.Errorf("connect to service control manager (run from an elevated Administrator prompt): %w", err)
	}
	return m, nil
}

func (c windowsController) open(name string) (*mgr.Mgr, *mgr.Service, error) {
	m, err := connectSCM()
	if err != nil {
		return nil, nil, err
	}
	s, err := m.OpenService(name)
	if err != nil {
		m.Disconnect()
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return nil, nil, fmt.Errorf("service %s is not installed", name)
		}
		return nil, nil, fmt.Errorf("open service %s: %w", name, err)
	}
	return m, s, nil
}

func (c windowsController) Install(options serviceOptions) error {
	if options.userSet {
		return errors.New("service install: -user is Linux only; the Windows service runs as LocalSystem")
	}
	m, err := connectSCM()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if existing, err := m.OpenService(options.name); err == nil {
		existing.Close()
		return fmt.Errorf("service %s already exists; remove it first (tvb-transfer service uninstall, or the old service wrapper)", options.name)
	}
	s, err := m.CreateService(options.name, options.exePath, mgr.Config{
		DisplayName:      "TVB Transfer (" + options.name + ")",
		Description:      serviceDescription,
		StartType:        mgr.StartAutomatic,
		DelayedAutoStart: true,
		ErrorControl:     mgr.ErrorNormal,
	}, "-config", options.configPath)
	if err != nil {
		return fmt.Errorf("create service %s: %w", options.name, err)
	}
	defer s.Close()
	if err := s.SetRecoveryActions(windowsRecoveryActions(), windowsRecoveryResetSeconds); err != nil {
		_ = s.Delete()
		return fmt.Errorf("set recovery actions: %w", err)
	}
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		_ = s.Delete()
		return fmt.Errorf("set recovery on non-crash failures: %w", err)
	}
	if err := eventlog.InstallAsEventCreate(options.name, eventlog.Error|eventlog.Warning|eventlog.Info); err != nil {
		fmt.Fprintf(c.out, "warning: event log source %s not registered: %v\n", options.name, err)
	}
	fmt.Fprintf(c.out, "service %s installed: %s -config %s (automatic, delayed start, LocalSystem)\n", options.name, options.exePath, options.configPath)
	if options.noStart {
		return nil
	}
	if err := c.start(s, options.name); err != nil {
		return fmt.Errorf("service %s installed but failed to start: %w; fix the cause, then run: tvb-transfer service start -name %s", options.name, err, options.name)
	}
	return nil
}

func (c windowsController) Uninstall(options serviceOptions) error {
	m, s, err := c.open(options.name)
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	if err := c.stop(s, options.name); err != nil {
		return err
	}
	if err := s.Delete(); err != nil {
		return fmt.Errorf("delete service %s: %w", options.name, err)
	}
	_ = eventlog.Remove(options.name)
	fmt.Fprintf(c.out, "service %s removed\n", options.name)
	return nil
}

func (c windowsController) Start(options serviceOptions) error {
	m, s, err := c.open(options.name)
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	return c.start(s, options.name)
}

func (c windowsController) Stop(options serviceOptions) error {
	m, s, err := c.open(options.name)
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	return c.stop(s, options.name)
}

func (c windowsController) Restart(options serviceOptions) error {
	m, s, err := c.open(options.name)
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	if err := c.stop(s, options.name); err != nil {
		return err
	}
	return c.start(s, options.name)
}

func (c windowsController) Status(options serviceOptions) error {
	m, s, err := c.open(options.name)
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	status, err := s.Query()
	if err != nil {
		return fmt.Errorf("query service %s: %w", options.name, err)
	}
	line := fmt.Sprintf("service %s: %s", options.name, windowsStateName(status.State))
	if status.ProcessId != 0 {
		line += fmt.Sprintf(" (pid %d)", status.ProcessId)
	}
	if status.State == svc.Stopped && (status.Win32ExitCode != 0 || status.ServiceSpecificExitCode != 0) {
		line += fmt.Sprintf(" (last exit code %d/%d)", status.Win32ExitCode, status.ServiceSpecificExitCode)
	}
	fmt.Fprintln(c.out, line)
	if exe, err := os.Executable(); err == nil {
		fmt.Fprintf(c.out, "log: %s\n", filepath.Join(filepath.Dir(exe), "logs", options.name+".log"))
	}
	return nil
}

func (c windowsController) start(s *mgr.Service, name string) error {
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return fmt.Errorf("start service %s: %w", name, err)
	}
	status, err := waitForServiceState(s, svc.Running)
	if err != nil {
		return fmt.Errorf("start service %s: %w", name, err)
	}
	fmt.Fprintf(c.out, "service %s running (pid %d)\n", name, status.ProcessId)
	return nil
}

func (c windowsController) stop(s *mgr.Service, name string) error {
	status, err := s.Query()
	if err != nil {
		return fmt.Errorf("query service %s: %w", name, err)
	}
	if status.State == svc.Stopped {
		return nil
	}
	if status.State != svc.StopPending {
		if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return fmt.Errorf("stop service %s: %w", name, err)
		}
	}
	if _, err := waitForServiceState(s, svc.Stopped); err != nil {
		return fmt.Errorf("stop service %s: %w", name, err)
	}
	fmt.Fprintf(c.out, "service %s stopped\n", name)
	return nil
}

func waitForServiceState(s *mgr.Service, want svc.State) (svc.Status, error) {
	deadline := time.Now().Add(windowsControlTimeout)
	for {
		status, err := s.Query()
		if err != nil {
			return status, err
		}
		if status.State == want {
			return status, nil
		}
		if want == svc.Running && status.State == svc.Stopped {
			return status, fmt.Errorf("service stopped during startup (exit code %d/%d); see logs", status.Win32ExitCode, status.ServiceSpecificExitCode)
		}
		if time.Now().After(deadline) {
			return status, fmt.Errorf("timed out waiting for %s (current %s)", windowsStateName(want), windowsStateName(status.State))
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func windowsStateName(state svc.State) string {
	switch state {
	case svc.Stopped:
		return "stopped"
	case svc.StartPending:
		return "start pending"
	case svc.StopPending:
		return "stop pending"
	case svc.Running:
		return "running"
	case svc.ContinuePending:
		return "continue pending"
	case svc.PausePending:
		return "pause pending"
	case svc.Paused:
		return "paused"
	default:
		return fmt.Sprintf("state %d", state)
	}
}

// findInstalledService returns nil if the service does not exist.
func findInstalledService(name string) (*installedService, error) {
	m, err := connectSCM()
	if err != nil {
		return nil, err
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open service %s: %w", name, err)
	}
	defer s.Close()
	config, err := s.Config()
	if err != nil {
		return nil, fmt.Errorf("read service %s: %w", name, err)
	}
	command, err := windows.DecomposeCommandLine(config.BinaryPathName)
	if err != nil || len(command) == 0 {
		return nil, fmt.Errorf("cannot tell which program service %s runs", name)
	}
	status, err := s.Query()
	if err != nil {
		return nil, fmt.Errorf("query service %s: %w", name, err)
	}
	return &installedService{exe: command[0], config: configArgument(command),
		running: status.State != svc.Stopped && status.State != svc.StopPending}, nil
}
