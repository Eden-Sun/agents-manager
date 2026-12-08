package outbox

import (
	"os"

	"golang.org/x/sys/unix"
)

const deleteSupported = true

func renameNoReplace(from *os.File, old string, to *os.File, neu string) error {
	err := unix.Renameat2(fdOf(from), old, fdOf(to), neu, unix.RENAME_NOREPLACE)
	if err == unix.ENOSYS || err == unix.EINVAL {
		if err := unix.Linkat(fdOf(from), old, fdOf(to), neu, 0); err != nil {
			return err
		}
		return unix.Unlinkat(fdOf(from), old, 0)
	}
	return err
}
