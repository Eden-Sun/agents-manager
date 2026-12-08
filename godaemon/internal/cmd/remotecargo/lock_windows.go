//go:build windows

package remotecargo

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

const (
	lockSH = 1
	lockEX = 2
	lockNB = 4
)

func lockFile(f *os.File, op int) error {
	var flags uint32
	if op&lockEX != 0 {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	if op&lockNB != 0 {
		flags |= windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, new(windows.Overlapped))
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return errLockBusy
	}
	return err
}

func unlockFile(f *os.File) error {
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, new(windows.Overlapped))
}

func groupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}
