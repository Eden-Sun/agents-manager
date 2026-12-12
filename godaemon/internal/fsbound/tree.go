//go:build unix

package fsbound

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func OpenDir(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func CreateBoundDirs(base string, components []string) (*os.File, error) {
	dir, err := OpenDir(base)
	if err != nil {
		return nil, err
	}
	for _, part := range components {
		if err := entryName(part); err != nil {
			dir.Close()
			return nil, err
		}
		if err := unix.Mkdirat(FdOf(dir), part, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
			dir.Close()
			return nil, err
		}
		next, err := OpenDirEntry(dir, part)
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

func RenameIn(dir *os.File, oldName, newName string) error {
	return RenameBetween(dir, oldName, dir, newName)
}

func RenameBetween(from *os.File, oldName string, to *os.File, newName string) error {
	if err := entryName(oldName); err != nil {
		return err
	}
	if err := entryName(newName); err != nil {
		return err
	}
	return unix.Renameat(FdOf(from), oldName, FdOf(to), newName)
}

func EntryExistsIn(dir *os.File, name string) (bool, error) {
	if err := entryName(name); err != nil {
		return false, err
	}
	var st unix.Stat_t
	err := unix.Fstatat(FdOf(dir), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	return false, err
}

func IsSymlinkIn(dir *os.File, name string) bool {
	var st unix.Stat_t
	return unix.Fstatat(FdOf(dir), name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK
}

func RemoveTreeIn(dir *os.File, name string) error {
	if err := entryName(name); err != nil {
		return err
	}
	var st unix.Stat_t
	if err := unix.Fstatat(FdOf(dir), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return UnlinkIn(dir, name)
	}
	child, err := OpenDirEntry(dir, name)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return UnlinkIn(dir, name)
		}
		return err
	}
	defer child.Close()
	var names []BoundEntry
	if _, err := ReadDirBound(child, func(e BoundEntry) bool {
		names = append(names, e)
		return true
	}); err != nil {
		return err
	}
	for _, e := range names {
		if e.IsDir {
			err = RemoveTreeIn(child, e.Name)
		} else {
			err = UnlinkIn(child, e.Name)
		}
		if err != nil {
			return err
		}
	}
	return unix.Unlinkat(FdOf(dir), name, unix.AT_REMOVEDIR)
}
