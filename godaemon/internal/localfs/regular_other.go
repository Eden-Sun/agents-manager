//go:build !unix

package localfs

import (
	"io/fs"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func openRegular(string) (*os.File, error) {
	return nil, ports.NewPortError(ports.PortUnavailable, "unsupported_on_windows: transcript open needs reparse-point and final-path checks")
}

func infoStat(info fs.FileInfo) ports.FileStat {
	t := info.ModTime()
	return ports.FileStat{Len: info.Size(), Mode: info.Mode().Perm(), Mtime: ports.FileTime{Sec: t.Unix(), Nsec: int64(t.Nanosecond())}}
}

func statPath(path string) (ports.FileStat, error) {
	info, err := os.Stat(path)
	if err != nil {
		return ports.FileStat{}, err
	}
	return infoStat(info), nil
}

func statFile(f *os.File) (ports.FileStat, error) {
	info, err := f.Stat()
	if err != nil {
		return ports.FileStat{}, err
	}
	return infoStat(info), nil
}
