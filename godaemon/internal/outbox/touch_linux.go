package outbox

import (
	"os"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"golang.org/x/sys/unix"
)

func touchFileNow(dir *os.File, name string, f *os.File) error {
	now := unix.NsecToTimeval(time.Now().UnixNano())
	return unix.Futimesat(fsbound.FdOf(dir), name, []unix.Timeval{now, now})
}
