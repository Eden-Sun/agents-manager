package outbox

import (
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"golang.org/x/sys/unix"
)

const deleteSupported = true

func renameNoReplace(from *os.File, old string, to *os.File, neu string) error {
	return unix.RenameatxNp(fsbound.FdOf(from), old, fsbound.FdOf(to), neu, unix.RENAME_EXCL)
}
