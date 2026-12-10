//go:build unix

package outbox

import (
	"errors"
	"io"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
)

type ShareFileErr int

const (
	ShareFileOK ShareFileErr = iota
	ShareFileNotFound
	ShareFileTooLarge
	ShareFileUnavailable
)

func OpenShareFile(dataDir, botID, requested string) (*os.File, string, int64, ShareFileErr) {
	root, ok := DirFor(dataDir, botID)
	if !ok {
		return nil, "", 0, ShareFileNotFound
	}
	owner, err := statUID(dataDir)
	if err != nil {
		return nil, "", 0, ShareFileUnavailable
	}
	parts, ok := safeOutboxPath(root, requested)
	if !ok || len(parts) != 1 {
		return nil, "", 0, ShareFileNotFound
	}
	f, err := fsbound.OpenBoundFile(dataDir, []string{"outbox", botID, parts[0]}, &owner)
	if err != nil {
		if fsbound.IsNotExist(err) {
			return nil, "", 0, ShareFileNotFound
		}
		return nil, "", 0, ShareFileUnavailable
	}
	size, res := checkShareFd(f)
	if res != ShareFileOK {
		f.Close()
		return nil, "", 0, res
	}
	return f, parts[0], size, ShareFileOK
}

func checkShareFd(f *os.File) (int64, ShareFileErr) {
	fi, err := f.Stat()
	if err != nil {
		return 0, ShareFileUnavailable
	}
	if fi.Size() > MaxBytes {
		return 0, ShareFileTooLarge
	}
	head := make([]byte, 64)
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, ShareFileUnavailable
	}
	if contentIsWithheld(head[:n]) {
		return 0, ShareFileNotFound
	}
	return fi.Size(), ShareFileOK
}
