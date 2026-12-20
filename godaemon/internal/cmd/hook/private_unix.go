//go:build unix

package hook

import (
	"os"
	"syscall"
)

const oNoFollow = syscall.O_NOFOLLOW

func appendPrivate(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND|oNoFollow, 0o600)
}

func lockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}
