//go:build unix

package admin

import (
	"errors"
	"log/slog"
	"os"

	"golang.org/x/sys/unix"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
)

const shareKeepNote = "share bot outbox: share retention policy in outbox-gc.sh (SPEC 20, #850)\n"

func writeKeepMark(dataDir, botID string) error {
	dir, err := fsbound.CreateBoundDirs(dataDir, []string{"outbox", botID})
	if err != nil {
		return err
	}
	defer dir.Close()
	fd, err := unix.Openat(fsbound.FdOf(dir), outbox.ShareKeepMark, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), outbox.ShareKeepMark)
	_, err = f.WriteString(shareKeepNote)
	return errors.Join(err, f.Close())
}

func MarkLocalShareKeep(dataDir, botID string) {
	dir, ok := outbox.DirFor(dataDir, botID)
	if !ok {
		return
	}
	if err := writeKeepMark(dataDir, botID); err != nil && !errors.Is(err, unix.EEXIST) {
		slog.Warn("could not mark the share bot's outbox as kept", "bot", botID, "dir", dir, "error", err)
	}
}

func UnmarkLocalShareKeep(dataDir, botID string) {
	path, ok := outbox.DirFor(dataDir, botID)
	if !ok {
		return
	}
	dir, err := outbox.OpenTrustedDir(dataDir, botID)
	if fsbound.IsNotExist(err) {
		return
	}
	if err != nil {
		slog.Warn("outbox is a symlink or not ours; not touching its share marker", "bot", botID, "dir", path, "error", err)
		return
	}
	defer dir.Close()
	if err := fsbound.UnlinkIn(dir, outbox.ShareKeepMark); err != nil && !fsbound.IsNotExist(err) {
		slog.Warn("could not unmark a deleted share bot's outbox", "bot", botID, "error", err)
	}
}
