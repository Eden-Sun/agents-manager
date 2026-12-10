//go:build unix

package compose

import (
	"io"
	"syscall"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
)

type LocalSource struct {
	Folder string
}

func (l LocalSource) Scope() string { return l.Folder }

func (l LocalSource) Stat(parts []string) (PhotoMeta, string) {
	f, err := fsbound.OpenBoundFile(l.Folder, parts, nil)
	if err != nil {
		return PhotoMeta{}, "not_found"
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return PhotoMeta{}, "not_found"
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return PhotoMeta{}, "not_found"
	}
	return PhotoMeta{Ino: uint64(st.Ino), Len: uint64(fi.Size()), MtimeNS: fi.ModTime().UnixNano()}, ""
}

func (l LocalSource) Read(parts []string, max uint64) ([]byte, string) {
	f, err := fsbound.OpenBoundFile(l.Folder, parts, nil)
	if err != nil {
		return nil, "not_found"
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, "read_failed"
	}
	if uint64(len(data)) > max {
		return nil, "source_too_large"
	}
	return data, ""
}
