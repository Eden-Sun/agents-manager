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

func CreateBoundDirs(base string, components []string) (*os.File, error) {
	return createBoundDirsMode(base, components, 0o755)
}

func CreatePrivateBoundDirs(base string, components []string) (*os.File, error) {
	return createBoundDirsMode(base, components, 0o700)
}

func openDir(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

func createBoundDirsMode(base string, components []string, mode uint32) (*os.File, error) {
	dir, err := openDir(base)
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
	probe := base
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

func RenameIn(dir *os.File, oldName, newName string) error {
	if err := entryName(oldName); err != nil {
		return err
	}
	if err := entryName(newName); err != nil {
		return err
	}
	return unix.Renameat(FdOf(dir), oldName, FdOf(dir), newName)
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
	var entries []BoundEntry
	if _, err := ReadDirBound(child, func(e BoundEntry) bool {
		entries = append(entries, e)
		return true
	}); err != nil {
		return err
	}
	for _, e := range entries {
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
