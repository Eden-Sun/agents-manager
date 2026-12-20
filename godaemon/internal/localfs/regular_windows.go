//go:build windows

package localfs

import (
	"fmt"
	"io/fs"
	"os"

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
	return os.NewFile(uintptr(handle), path), nil
}
