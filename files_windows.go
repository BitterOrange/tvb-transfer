package main

import (
	"errors"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/windows"
)

// restrictDirectory allows only the current user, SYSTEM and Administrators,
// like issue-renew-cert.ps1.
func restrictDirectory(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	descriptor, err := windows.SecurityDescriptorFromString(
		"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	acl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// lockFile opens the file without sharing, like issue-renew-cert.ps1.
func lockFile(path string) (unlock func(), err error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, errCertBusy
	}
	if err != nil {
		return nil, err
	}
	return func() { windows.CloseHandle(handle) }, nil
}

func checkFileOwner(string) error { return nil }

// holdSignals keeps a critical section running after Ctrl+C. On Windows an
// ignored Ctrl+C still ends the process, so it is caught and dropped. Closing
// the window ends the process within seconds regardless.
func holdSignals() (release func()) {
	dropped := make(chan os.Signal, 1)
	signal.Notify(dropped, os.Interrupt, syscall.SIGTERM)
	return func() { signal.Stop(dropped) }
}

// keepOwner does nothing: access comes from the directory.
func keepOwner(string, string) error { return nil }

// copyOwner does nothing: the new file inherits the directory's permissions.
func copyOwner(string, string) error { return nil }
