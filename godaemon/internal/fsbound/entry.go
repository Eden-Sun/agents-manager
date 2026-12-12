//go:build unix

package fsbound

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func CreateDirEntry(dir *os.File, name string, mode uint32) (*os.File, error) {
	if err := entryName(name); err != nil {
		return nil, err
	}
	if err := unix.Mkdirat(FdOf(dir), name, mode); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, err
	}
	return OpenDirEntry(dir, name)
}

func RenameNoreplaceIn(dir *os.File, oldName, newName string) error {
	if err := entryName(oldName); err != nil {
		return err
	}
	if err := entryName(newName); err != nil {
		return err
	}
	return renameNoreplace(FdOf(dir), oldName, newName)
}

func RenameExclusiveIn(dir *os.File, oldName, newName string) error {
	if err := entryName(oldName); err != nil {
		return err
	}
	if err := entryName(newName); err != nil {
		return err
	}
	return renameExclusive(FdOf(dir), oldName, newName)
}
