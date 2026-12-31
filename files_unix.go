//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"os/user"
	"strconv"
	"syscall"
)

func restrictDirectory(path string) error { return os.Chmod(path, 0o700) }

// lockFile takes the same flock as issue-renew-cert.sh.
func lockFile(path string) (unlock func(), err error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errCertBusy
		}
		return nil, err
	}
	return func() { file.Close() }, nil
}

// checkFileOwner stops root from creating files that the service account
// cannot read afterwards.
func checkFileOwner(directory string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	info, err := os.Stat(directory)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid == 0 {
		return nil
	}
	name := "#" + strconv.FormatUint(uint64(stat.Uid), 10)
	if owner, err := user.LookupId(name[1:]); err == nil {
		name = owner.Username
	}
	return fmt.Errorf("%s belongs to user %s; run this command as that user: sudo -u '%s' ./tvb-transfer cert ...", directory, name, name)
}

// holdSignals keeps a critical section running when the terminal closes. The
// signals are ignored, not caught, so that systemctl inherits this.
func holdSignals() (release func()) {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE}
	signal.Ignore(signals...)
	return func() { signal.Reset(signals...) }
}

// keepOwner lets root replace a file without taking it away from the service
// account: the new file gets the owner, and the group its read access.
func keepOwner(from, to string) error {
	info, err := os.Stat(from)
	if errors.Is(err, os.ErrNotExist) || os.Geteuid() != 0 {
		return nil
	}
	if err != nil {
		return err
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		err := os.Chown(to, int(stat.Uid), int(stat.Gid))
		if errors.Is(err, os.ErrPermission) {
			return nil // the generated unit has no CAP_CHOWN; the file stays private
		}
		if err != nil {
			return err
		}
	}
	return os.Chmod(to, 0o600|info.Mode().Perm()&0o040)
}

// copyOwner gives a replaced program the owner and mode of the old one.
func copyOwner(from, to string) error {
	info, err := os.Stat(from)
	if err != nil {
		return err
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && os.Geteuid() == 0 {
		if err := os.Chown(to, int(stat.Uid), int(stat.Gid)); err != nil {
			return err
		}
	}
	return os.Chmod(to, info.Mode().Perm()|0o100)
}
