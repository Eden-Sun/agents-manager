//go:build unix

package portal

import (
	"golang.org/x/sys/unix"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

func boundFileExists(folder, name string) bool {
	f, err := fsbound.OpenBoundFile(folder, []string{"inbox", name}, nil)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func writeLocalInbox(folder, name string, data []byte) InboxResult {
	dir, err := core.EnsureInbox(folder)
	if err != nil {
		return InboxUnavailable
	}
	defer dir.Close()
	entries := 0
	var used uint64
	if _, err := fsbound.ReadDirBound(dir, func(e fsbound.BoundEntry) bool {
		entries++
		if e.IsFile {
			used += uint64(e.Size)
		}
		return true
	}); err != nil {
		return InboxUnavailable
	}
	if entries >= InboxMaxFiles || used+uint64(len(data)) > InboxMaxBytes {
		return InboxFull
	}
	fd, err := unix.Openat(fsbound.FdOf(dir), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return InboxUnavailable
	}
	ok := writeAllFd(fd, data) && unix.Fsync(fd) == nil
	_ = unix.Close(fd)
	if !ok {
		_ = fsbound.UnlinkIn(dir, name)
		return InboxUnavailable
	}
	return InboxWritten
}

func writeAllFd(fd int, data []byte) bool {
	for len(data) > 0 {
		n, err := unix.Write(fd, data)
		if err == unix.EINTR {
			continue
		}
		if err != nil || n <= 0 {
			return false
		}
		data = data[n:]
	}
	return true
}
