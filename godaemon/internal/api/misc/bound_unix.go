//go:build unix

package misc

import (
	"errors"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func validEntryName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') || strings.ContainsRune(name, '\x00') {
		return errors.New("invalid directory entry name")
	}
	return nil
}

func openDir(path string) (*os.File, error) {
	if strings.ContainsRune(path, '\x00') {
		return nil, errors.New("path has an embedded NUL")
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func openBoundDir(base string, components []string) (*os.File, error) {
	dir, err := openDir(base)
	if err != nil {
		return nil, err
	}
	for _, part := range components {
		if err := validEntryName(part); err != nil {
			_ = dir.Close()
			return nil, err
		}
		fd, err := unix.Openat(int(dir.Fd()), part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = dir.Close()
		if err != nil {
			return nil, err
		}
		dir = os.NewFile(uintptr(fd), part)
	}
	return dir, nil
}

func openEntryIn(dir *os.File, name string) (*os.File, error) {
	if err := validEntryName(name); err != nil {
		return nil, err
	}
	var before unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, err
	}
	if uint32(before.Mode)&unix.S_IFMT != unix.S_IFREG {
		return nil, errors.New("not a regular file")
	}
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		_ = file.Close()
		return nil, err
	}
	if uint32(opened.Mode)&unix.S_IFMT != unix.S_IFREG {
		_ = file.Close()
		return nil, errors.New("not a regular file")
	}
	if opened.Nlink > 1 {
		_ = file.Close()
		return nil, errors.New("file has more than one hard link")
	}
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if flags&unix.O_NONBLOCK != 0 {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags&^unix.O_NONBLOCK); err != nil {
			_ = file.Close()
			return nil, err
		}
	}
	return file, nil
}

func openBoundFile(base string, components []string) (*os.File, error) {
	if len(components) == 0 {
		return nil, errors.New("empty path")
	}
	dir, err := openBoundDir(base, components[:len(components)-1])
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return openEntryIn(dir, components[len(components)-1])
}

type boundEntry struct {
	name      string
	isDir     bool
	isSymlink bool
}

func readDirBoundWhile(dir *os.File, visit func(boundEntry) bool) (bool, error) {
	fd, err := unix.Openat(int(dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, err
	}
	reopened := os.NewFile(uintptr(fd), ".")
	defer reopened.Close()

	for {
		names, err := reopened.Readdirnames(1024)
		for _, name := range names {
			if name == "." || name == ".." || validEntryName(name) != nil {
				continue
			}
			var st unix.Stat_t
			if unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
				continue
			}
			kind := uint32(st.Mode) & unix.S_IFMT
			e := boundEntry{
				name:      name,
				isDir:     kind == unix.S_IFDIR,
				isSymlink: kind == unix.S_IFLNK,
			}
			if !visit(e) {
				return false, nil
			}
		}
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
	}
}

func entryFollowsToDir(dir *os.File, name string) bool {
	var st unix.Stat_t
	return unix.Fstatat(int(dir.Fd()), name, &st, 0) == nil && uint32(st.Mode)&unix.S_IFMT == unix.S_IFDIR
}

func hasGitEntry(dir *os.File, name string) bool {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	return unix.Fstatat(fd, ".git", &st, unix.AT_SYMLINK_NOFOLLOW) == nil
}

func makeNewDirIn(dir *os.File, name string) error {
	if err := validEntryName(name); err != nil {
		return err
	}
	if err := unix.Mkdirat(int(dir.Fd()), name, 0o755); err != nil {
		return err
	}
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	return unix.Close(fd)
}

func isAlreadyExists(err error) bool {
	return errors.Is(err, unix.EEXIST) || os.IsExist(err)
}

func symlinkLoopErr() error {
	return unix.ELOOP
}
