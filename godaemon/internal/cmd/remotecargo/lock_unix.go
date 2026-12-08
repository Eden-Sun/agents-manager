//go:build unix

package remotecargo

import (
	"errors"
	"os"
	"syscall"
)

const (
	lockSH = syscall.LOCK_SH
	lockEX = syscall.LOCK_EX
	lockNB = syscall.LOCK_NB
)

func lockFile(f *os.File, op int) error {
	err := syscall.Flock(int(f.Fd()), op)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return errLockBusy
	}
	return err
}

func unlockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

func groupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
