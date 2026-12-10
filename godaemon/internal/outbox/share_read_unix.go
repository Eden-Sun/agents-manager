//go:build unix

package outbox

import (
	"io"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"golang.org/x/sys/unix"
)

func ShareFileReadWithLimit(dataDir, botID, requested string, maxBytes uint64) (ShareFileRead, error) {
	root, ok := DirFor(dataDir, botID)
	if !ok {
		return ShareFileRead{}, ErrShareNotFound
	}
	owner, err := statUID(dataDir)
	if err != nil {
		return ShareFileRead{}, ErrShareUnavailable
	}
	parts, ok := safeOutboxPath(root, requested)
	if !ok || len(parts) != 1 {
		return ShareFileRead{}, ErrShareNotFound
	}
	f, err := fsbound.OpenBoundFile(dataDir, []string{"outbox", botID, parts[0]}, &owner)
	if err != nil {
		if fsbound.IsNotExist(err) {
			return ShareFileRead{}, ErrShareNotFound
		}
		return ShareFileRead{}, ErrShareUnavailable
	}
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fsbound.FdOf(f), &st); err != nil {
		return ShareFileRead{}, ErrShareUnavailable
	}
	if uint64(st.Size) > maxBytes {
		return ShareFileRead{}, ErrShareTooLarge
	}
	limit := maxBytes + 1
	if limit == 0 {
		return ShareFileRead{}, ErrShareTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(min(limit, 1<<62))))
	if err != nil {
		return ShareFileRead{}, ErrShareUnavailable
	}
	if uint64(len(data)) > maxBytes {
		return ShareFileRead{}, ErrShareTooLarge
	}
	if contentIsWithheld(data) {
		return ShareFileRead{}, ErrShareNotFound
	}
	return ShareFileRead{
		Name:    parts[0],
		Data:    data,
		Ino:     uint64(st.Ino),
		MtimeNS: st.Mtim.Nano(),
		CtimeNS: st.Ctim.Nano(),
	}, nil
}
