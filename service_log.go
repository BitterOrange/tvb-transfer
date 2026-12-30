package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	serviceLogMaxBytes = 10 << 20
	serviceLogBackups  = 3
	// After a failed rotation (on Windows, usually a viewer holding the log
	// open without FILE_SHARE_DELETE) keep appending and retry this much later.
	serviceLogRetryDelay = time.Minute
)

// rotatingFile is an io.Writer for service logs: once the file would exceed
// maxBytes it is renamed to name.1.log (older backups shift up to
// name.<backups>.log, the oldest is dropped) and a fresh file is started.
type rotatingFile struct {
	mu         sync.Mutex
	path       string
	maxBytes   int64
	backups    int
	file       *os.File
	size       int64
	retryAfter time.Time
	// rename and now are os.Rename and time.Now; fields for tests.
	rename func(oldPath, newPath string) error
	now    func() time.Time
}

func openRotatingFile(path string, maxBytes int64, backups int) (*rotatingFile, error) {
	if maxBytes <= 0 || backups < 0 {
		return nil, errors.New("rotating log: maxBytes must be positive and backups non-negative")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("rotating log: %w", err)
	}
	r := &rotatingFile{path: path, maxBytes: maxBytes, backups: backups, rename: os.Rename, now: time.Now}
	if err := r.open(os.O_APPEND); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *rotatingFile) open(mode int) error {
	file, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|mode, 0o640)
	if err != nil {
		return fmt.Errorf("rotating log: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return fmt.Errorf("rotating log: %w", err)
	}
	r.file, r.size = file, info.Size()
	return nil
}

func (r *rotatingFile) backupPath(index int) string {
	ext := filepath.Ext(r.path)
	return fmt.Sprintf("%s.%d%s", strings.TrimSuffix(r.path, ext), index, ext)
}

func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return 0, os.ErrClosed
	}
	if r.size > 0 && r.size+int64(len(p)) > r.maxBytes && !r.now().Before(r.retryAfter) {
		// A failed rotation must not lose log lines; rotate reopens the
		// current file on error, so keep writing to whatever is open.
		if err := r.rotate(); err != nil {
			r.retryAfter = r.now().Add(serviceLogRetryDelay)
		}
		if r.file == nil {
			return 0, os.ErrClosed
		}
	}
	n, err := r.file.Write(p)
	r.size += int64(n)
	return n, err
}

// rotate renames instead of copying. The active file is moved aside first:
// if that fails nothing else has been touched, so existing backups survive.
func (r *rotatingFile) rotate() error {
	if err := r.file.Close(); err != nil {
		return err
	}
	r.file = nil
	if r.backups == 0 {
		return r.open(os.O_TRUNC)
	}
	pending := r.path + ".rotating"
	if err := r.rename(r.path, pending); err != nil {
		if openErr := r.open(os.O_APPEND); openErr != nil {
			return openErr
		}
		return err
	}
	if err := r.open(os.O_APPEND); err != nil {
		return err
	}
	// Targets are removed first because rename does not replace existing
	// files on every platform.
	var rotateErr error
	_ = os.Remove(r.backupPath(r.backups))
	for i := r.backups - 1; i >= 1; i-- {
		if err := r.rename(r.backupPath(i), r.backupPath(i+1)); err != nil && !errors.Is(err, os.ErrNotExist) {
			rotateErr = err
		}
	}
	if err := r.rename(pending, r.backupPath(1)); err != nil {
		rotateErr = err
	}
	return rotateErr
}

func (r *rotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}
