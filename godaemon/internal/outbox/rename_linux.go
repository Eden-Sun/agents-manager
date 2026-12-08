package outbox

import (
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"golang.org/x/sys/unix"
)

const deleteSupported = true

func renameNoReplace(from *os.File, old string, to *os.File, neu string) error {
	err := unix.Renameat2(fsbound.FdOf(from), old, fsbound.FdOf(to), neu, unix.RENAME_NOREPLACE)
	if err == unix.ENOSYS || err == unix.EINVAL {
		if err := unix.Linkat(fsbound.FdOf(from), old, fsbound.FdOf(to), neu, 0); err != nil {
			return err
		}
		return unix.Unlinkat(fsbound.FdOf(from), old, 0)
	}
	return err
}
