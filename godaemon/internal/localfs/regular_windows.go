//go:build windows

package localfs

import (
	"fmt"
	"io/fs"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"golang.org/x/sys/windows"
)

func refuse(path, why string, kind error) error {
	return &fs.PathError{Op: "open", Path: path, Err: fmt.Errorf("%s: %w", why, kind)}
}

func openRegular(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, shareAll, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, &fs.PathError{Op: "fstat", Path: path, Err: err}
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = windows.CloseHandle(handle)
		return nil, refuse(path, "symbolic link", fs.ErrInvalid)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		_ = windows.CloseHandle(handle)
		return nil, refuse(path, "not a regular file", fs.ErrInvalid)
	}
	if fileType, err := windows.GetFileType(handle); err == nil && fileType != windows.FILE_TYPE_DISK {
		_ = windows.CloseHandle(handle)
		return nil, refuse(path, "not a regular file", fs.ErrInvalid)
	}
	if info.NumberOfLinks > 1 {
		_ = windows.CloseHandle(handle)
		return nil, refuse(path, "file has more than one hard link", fs.ErrPermission)
	}
	if !handleAtRequestedPath(handle, path) {
		_ = windows.CloseHandle(handle)
		return nil, refuse(path, "path crosses a link", fs.ErrInvalid)
	}
	return os.NewFile(uintptr(handle), path), nil
}

func statPath(path string) (ports.FileStat, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return ports.FileStat{}, &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, shareAll, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return ports.FileStat{}, &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	return statFile(f)
}

func statFile(f *os.File) (ports.FileStat, error) {
	info, err := f.Stat()
	if err != nil {
		return ports.FileStat{}, err
	}
	raw, err := f.SyscallConn()
	if err != nil {
		return ports.FileStat{}, err
	}
	var id windows.ByHandleFileInformation
	var serr error
	if err := raw.Control(func(fd uintptr) { serr = windows.GetFileInformationByHandle(windows.Handle(fd), &id) }); err != nil {
		return ports.FileStat{}, err
	}
	if serr != nil {
		return ports.FileStat{}, &fs.PathError{Op: "fstat", Path: f.Name(), Err: serr}
	}
	t := info.ModTime()
	return ports.FileStat{
		Len: info.Size(), Mode: info.Mode().Perm(),
		Instance: ports.FileInstance{Known: true, Dev: uint64(id.VolumeSerialNumber), Ino: uint64(id.FileIndexHigh)<<32 | uint64(id.FileIndexLow)},
		Mtime:    ports.FileTime{Sec: t.Unix(), Nsec: int64(t.Nanosecond())},
	}, nil
}
