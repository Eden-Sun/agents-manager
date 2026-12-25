package voicecall

import (
	"os"
	"syscall"
)

const setPipeSize = 1031

func shrinkPipe(f *os.File) {
	raw, err := f.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		_, _, _ = syscall.Syscall(syscall.SYS_FCNTL, fd, setPipeSize, 4096)
	})
}
