//go:build unix

package hook

import (
	"os"
	"syscall"
)

const oNoFollow = syscall.O_NOFOLLOW

func lockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}
