package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

const (
	// The rule of enable-public-access.ps1, so the two replace each other.
	firewallRule   = "TVBTransfer-Public"
	oldRenewalTask = "tvb-transfer-renew"
)

type windowsSetup struct{}

func platformSetupSystem() setupSystem { return windowsSetup{} }

// powershell passes values through the environment, so that paths never
// become part of the script.
func powershell(script string, environment ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		"$ErrorActionPreference='Stop'; $ProgressPreference='SilentlyContinue'; [Console]::OutputEncoding=[Text.Encoding]::UTF8; "+script)
	// Started from PowerShell 7, its module path would break Windows PowerShell.
	command.Env = append(slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(strings.ToUpper(entry), "PSMODULEPATH=")
	}), environment...)
	var output, message bytes.Buffer
	command.Stdout, command.Stderr = &output, &message
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(message.String()))
	}
	return strings.TrimSpace(output.String()), nil
}

func (windowsSetup) Privileged() error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("需要管理员权限：右键点“开始”菜单，选择“终端(管理员)”，进入安装目录后重新运行 .\\tvb-transfer.exe setup")
	}
	return nil
}

func (windowsSetup) FindService(name string) (*installedService, error) {
	return findInstalledService(name)
}

func (windowsSetup) PortUser(port int) string {
	output, _ := powershell("Get-NetTCPConnection -State Listen -LocalPort " + strconv.Itoa(port) +
		" | Select-Object -First 1 | ForEach-Object { (Get-Process -Id $_.OwningProcess).ProcessName + '（进程 ' + $_.OwningProcess + '）' }")
	return output
}

func (windowsSetup) OtherServices() []string {
	output, _ := powershell("Get-Service -ErrorAction SilentlyContinue | Where-Object { ($_.Name + ' ' + $_.DisplayName) -match 'caddy|tvb' -and $_.Name -ne $env:TVB_NAME } | ForEach-Object { $_.Name }",
		"TVB_NAME="+defaultServiceName)
	return strings.Fields(output)
}

func (windowsSetup) Accounts() accountSystem { return nil }

func (windowsSetup) Check(ctx context.Context, _, exe, config string) (string, error) {
	return runProgram(ctx, exe, "check", "-config", config)
}

func longPath(path string) string {
	short, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return path
	}
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	length, err := windows.GetLongPathName(short, &buffer[0], uint32(len(buffer)))
	if err != nil || int(length) >= len(buffer) {
		return path
	}
	return windows.UTF16ToString(buffer[:length])
}

// OpenFirewall creates the rule or adapts the port and program. A narrower
// remote address chosen earlier with the script is kept.
func (windowsSetup) OpenFirewall(exe string, port int, localOnly bool) (string, error) {
	exe = longPath(exe) // the firewall rejects short names such as RUNNER~1
	scope := "Any"
	if localOnly {
		scope = "LocalSubnet"
	}
	remote, err := powershell(`
$rule = @{ Name = $env:TVB_RULE; Direction = 'Inbound'; Action = 'Allow'; Enabled = 'True'; Protocol = 'TCP'; LocalPort = $env:TVB_PORT; Program = $env:TVB_EXE; Profile = 'Any' }
if (Get-NetFirewallRule -Name $env:TVB_RULE -ErrorAction SilentlyContinue) {
  $current = (Get-NetFirewallRule -Name $env:TVB_RULE | Get-NetFirewallAddressFilter).RemoteAddress -join ','
  if ($env:TVB_SCOPE -ne 'Any' -and $current -eq 'Any') { $rule.RemoteAddress = $env:TVB_SCOPE }
  Set-NetFirewallRule @rule -NewDisplayName "TVB transfer TCP $env:TVB_PORT"
} else {
  New-NetFirewallRule @rule -DisplayName "TVB transfer TCP $env:TVB_PORT" -RemoteAddress $env:TVB_SCOPE | Out-Null
}
(Get-NetFirewallRule -Name $env:TVB_RULE | Get-NetFirewallAddressFilter).RemoteAddress -join ','`,
		"TVB_RULE="+firewallRule, "TVB_PORT="+strconv.Itoa(port), "TVB_EXE="+exe, "TVB_SCOPE="+scope)
	if err != nil {
		return "", err
	}
	switch {
	case remote == "Any":
		return fmt.Sprintf("Windows 防火墙已放行 TCP %d。", port), nil
	case localOnly && remote == scope:
		return fmt.Sprintf("Windows 防火墙已放行 TCP %d，仅限局域网。", port), nil
	}
	if localOnly {
		return fmt.Sprintf("Windows 防火墙已放行 TCP %d，并保留了原有的来源限制（%s）。", port, remote), nil
	}
	return fmt.Sprintf("Windows 防火墙已放行 TCP %d，并保留了原有的来源限制（%s）。\n要允许外网访问，请运行：Set-NetFirewallRule -Name " + firewallRule + " -RemoteAddress Any", port, remote), nil
}

func (windowsSetup) OldRenewal() func() error {
	found, err := powershell(`Get-ScheduledTask -TaskName $env:TVB_TASK -TaskPath '\' -ErrorAction SilentlyContinue | Where-Object { ($_.Actions | ForEach-Object { $_.Arguments }) -match 'issue-renew-cert' } | ForEach-Object { 'found' }`,
		"TVB_TASK="+oldRenewalTask)
	if err != nil || found == "" {
		return nil
	}
	return func() error {
		_, err := powershell(`Unregister-ScheduledTask -TaskName $env:TVB_TASK -TaskPath '\' -Confirm:$false`, "TVB_TASK="+oldRenewalTask)
		return err
	}
}

func (windowsSetup) LogHint(name string) string {
	exe, err := os.Executable()
	if err != nil {
		return `logs\` + name + ".log"
	}
	return filepath.Join(filepath.Dir(exe), "logs", name+".log")
}
