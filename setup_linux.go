package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	oldRenewalUnit   = "tvb-transfer-renew"
	systemdDirectory = "/etc/systemd/system"
)

var portUserPattern = regexp.MustCompile(`users:\(\("([^"]+)",pid=(\d+)`)

type linuxSetup struct{}

func platformSetupSystem() setupSystem { return linuxSetup{} }

func (linuxSetup) Privileged() error {
	if os.Geteuid() != 0 {
		return errors.New("需要管理员权限，请运行：sudo ./tvb-transfer setup")
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return errors.New("setup 需要 systemd。其他系统请按 README 手动安装")
	}
	return nil
}

func (linuxSetup) FindService(name string) (*installedService, error) {
	return findInstalledService(name)
}

func (linuxSetup) PortUser(port int) string {
	output, _ := exec.Command("ss", "-Hltnp", "sport", "=", ":"+strconv.Itoa(port)).Output()
	if match := portUserPattern.FindSubmatch(output); match != nil {
		return fmt.Sprintf("%s（进程 %s）", match[1], match[2])
	}
	return ""
}

func (linuxSetup) OtherServices() []string {
	output, _ := exec.Command("systemctl", "list-units", "--type=service", "--plain", "--no-legend", "--no-pager", "caddy*", "*tvb*").Output()
	var names []string
	for _, line := range strings.Split(string(output), "\n") {
		if fields := strings.Fields(line); len(fields) > 0 {
			name := strings.TrimSuffix(fields[0], ".service")
			if name != defaultServiceName && name != oldRenewalUnit {
				names = append(names, name)
			}
		}
	}
	return names
}

func (s linuxSetup) Accounts() accountSystem { return s }

func (linuxSetup) Owner(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	id := strconv.FormatUint(uint64(info.Sys().(*syscall.Stat_t).Uid), 10)
	if owner, err := user.LookupId(id); err == nil {
		return owner.Username, nil
	}
	return "root", nil // unknown owner: suggest a new user
}

func (linuxSetup) Exists(name string) bool {
	_, err := user.Lookup(name)
	return err == nil
}

func (linuxSetup) Create(name, home string) error {
	output, err := exec.Command("useradd", "--system", "--user-group", "--no-create-home", "--home-dir", home, "--shell", "/usr/sbin/nologin", name).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func accountIDs(name string) (uid, gid int, err error) {
	account, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	uid, uidErr := strconv.Atoi(account.Uid)
	gid, gidErr := strconv.Atoi(account.Gid)
	return uid, gid, errors.Join(uidErr, gidErr)
}

func (linuxSetup) Give(name string, recursive bool, paths ...string) error {
	uid, gid, err := accountIDs(name)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if !recursive {
			if err := os.Lchown(path, uid, gid); err != nil {
				return err
			}
			continue
		}
		err := filepath.WalkDir(path, func(entry string, _ fs.DirEntry, err error) error {
			if err == nil {
				err = os.Lchown(entry, uid, gid)
			}
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Check runs as the service account, so it also finds files and directories
// that this account cannot read.
func (linuxSetup) Check(ctx context.Context, account, exe, config string) (string, error) {
	uid, gid, err := accountIDs(account)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, exe, "check", "-config", config)
	command.Dir = "/"
	if uid != 0 {
		// systemd also gives the service its supplementary groups.
		credential := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
		if user, err := user.Lookup(account); err == nil {
			ids, _ := user.GroupIds()
			for _, id := range ids {
				if number, err := strconv.ParseUint(id, 10, 32); err == nil {
					credential.Groups = append(credential.Groups, uint32(number))
				}
			}
		}
		command.SysProcAttr = &syscall.SysProcAttr{Credential: credential}
	}
	output, err := command.CombinedOutput()
	if errors.Is(err, fs.ErrPermission) {
		err = fmt.Errorf("用户 %s 不能访问安装目录，请移到 /opt/tvb-transfer 之类的位置：%w", account, err)
	}
	return string(output), err
}

// OpenFirewall only prints the command: the tools and policies differ too
// much between distributions.
func (linuxSetup) OpenFirewall(_ string, port int, _ bool) (string, error) {
	if exec.Command("systemctl", "is-active", "--quiet", "firewalld").Run() == nil {
		return fmt.Sprintf("如果其他设备连不上，请放行端口：sudo firewall-cmd --permanent --add-port=%d/tcp && sudo firewall-cmd --reload", port), nil
	}
	ufw := exec.Command("ufw", "status")
	ufw.Env = append(os.Environ(), "LC_ALL=C", "LANGUAGE=C") // the output is translated
	if output, err := ufw.Output(); err == nil && strings.Contains(string(output), "Status: active") {
		return fmt.Sprintf("如果其他设备连不上，请放行端口：sudo ufw allow %d/tcp", port), nil
	}
	return "", nil
}

func (linuxSetup) OldRenewal() func() error {
	timer := filepath.Join(systemdDirectory, oldRenewalUnit+".timer")
	service := filepath.Join(systemdDirectory, oldRenewalUnit+".service")
	body, err := os.ReadFile(service)
	if err != nil || !strings.Contains(string(body), "issue-renew-cert") {
		return nil
	}
	return func() error {
		if output, err := exec.Command("systemctl", "disable", "--now", oldRenewalUnit+".timer").CombinedOutput(); err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
		}
		for _, path := range []string{timer, service} {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return exec.Command("systemctl", "daemon-reload").Run()
	}
}

func (linuxSetup) LogHint(name string) string { return "journalctl -u " + name + " -n 50" }
