//go:build unix

package joiner

import (
	"os"

	"golang.org/x/sys/unix"
)

func control(f *os.File, do func(fd uintptr) error) error {
	raw, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var done error
	if err := raw.Control(func(fd uintptr) { done = do(fd) }); err != nil {
		return err
	}
	return done
}

func secondHandle(f *os.File) (*os.File, error) {
	n := -1
	err := control(f, func(fd uintptr) (err error) {
		n, err = unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 3)
		return err
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(n), f.Name()), nil
}

func keepPollable(f *os.File) error {
	return control(f, func(fd uintptr) error { return unix.SetNonblock(int(fd), true) })
}
