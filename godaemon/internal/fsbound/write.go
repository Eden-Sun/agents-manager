//go:build unix

package fsbound

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

var (
	errBaseNotDir      = errors.New("private directory base is not a directory")
	errBaseNotAbsolute = errors.New("private base is not absolute")
	errNoAncestor      = errors.New("private base has no existing ancestor")
)

func CreatePrivateBoundDirs(base string, components []string) (*os.File, error) {
	return createBoundDirsMode(base, components, 0o700)
}

func createBoundDirsMode(base string, components []string, mode uint32) (*os.File, error) {
	dir, err := OpenDir(base)
	if err != nil {
		if mode != 0o700 || !IsNotExist(err) {
			return nil, err
		}
		if dir, err = createPrivateBase(base, mode); err != nil {
			return nil, err
		}
	}
	for _, part := range components {
		next, err := createBoundChild(dir, part, mode)
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

func createPrivateBase(base string, mode uint32) (*os.File, error) {
	probe := strings.TrimRight(base, "/")
	if probe == "" {
		probe = base
	}
	var missing []string
	for {
		real, err := filepath.EvalSymlinks(probe)
		if err == nil {
			real, err = filepath.Abs(real)
		}
		if err == nil {
			fi, err := os.Stat(real)
			if err != nil {
				return nil, err
			}
			if !fi.IsDir() {
				return nil, errBaseNotDir
			}
			rel, ok := strings.CutPrefix(real, "/")
			if !ok {
				return nil, errBaseNotAbsolute
			}
			var parts []string
			for _, p := range strings.Split(rel, "/") {
				if p != "" {
					parts = append(parts, p)
				}
			}
			dir, err := OpenBoundDir("/", parts, nil)
			if err != nil {
				return nil, err
			}
			for i := len(missing) - 1; i >= 0; i-- {
				next, err := createBoundChild(dir, missing[i], mode)
				dir.Close()
				if err != nil {
					return nil, err
				}
				dir = next
			}
			return dir, nil
		}
		if !IsNotExist(err) {
			return nil, err
		}
		name := filepath.Base(probe)
		if probe == "" || name == "/" || name == "." {
			return nil, errNoAncestor
		}
		if err := entryName(name); err != nil {
			return nil, err
		}
		missing = append(missing, name)
		parent := filepath.Dir(probe)
		if parent == probe {
			return nil, errNoAncestor
		}
		probe = parent
	}
}

func createBoundChild(dir *os.File, name string, mode uint32) (*os.File, error) {
	if err := entryName(name); err != nil {
		return nil, err
	}
	if err := unix.Mkdirat(FdOf(dir), name, mode); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, err
	}
	return OpenDirEntry(dir, name)
}

func CreateNewFileIn(dir *os.File, name string, mode uint32) (*os.File, error) {
	if err := entryName(name); err != nil {
		return nil, err
	}
	fd, err := unix.Openat(FdOf(dir), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func LinkIn(dir *os.File, oldName, newName string) error {
	if err := entryName(oldName); err != nil {
		return err
	}
	if err := entryName(newName); err != nil {
		return err
	}
	return unix.Linkat(FdOf(dir), oldName, FdOf(dir), newName, 0)
}
