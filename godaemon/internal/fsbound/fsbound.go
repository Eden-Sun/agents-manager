//go:build unix

package fsbound

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

var (
	ErrGone    = errors.New("outbox file gone")
	ErrInvalid = errors.New("outbox path untrusted")
	ErrChanged = errors.New("outbox file changed")

	errOwnerMismatch = errors.New("directory owner mismatch")
	errNotRegular    = errors.New("not a regular file")
	errHardLinked    = errors.New("file has more than one hard link")
	errEntryName     = errors.New("not a single directory entry name")
)

type BoundEntry struct {
	Name     string
	IsFile   bool
	IsDir    bool
	Size     int64
	Modified time.Time
	Changed  time.Time
}

func entryName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return errEntryName
	}
	return nil
}

func FdOf(f *os.File) int {
	return int(f.Fd())
}

func UIDOf(f *os.File) (uint32, error) {
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("stat without unix info")
	}
	return st.Uid, nil
}

func OpenDirEntry(dir *os.File, name string) (*os.File, error) {
	if err := entryName(name); err != nil {
		return nil, err
	}
	fd, err := unix.Openat(FdOf(dir), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func OpenBoundDir(base string, components []string, owner *uint32) (*os.File, error) {
	fd, err := unix.Open(base, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), base)
	for _, part := range components {
		next, err := OpenDirEntry(dir, part)
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = next
		if owner != nil {
			uid, err := UIDOf(dir)
			if err != nil {
				dir.Close()
				return nil, err
			}
			if uid != *owner {
				dir.Close()
				return nil, errOwnerMismatch
			}
		}
	}
	return dir, nil
}

func OpenBoundFile(base string, components []string, owner *uint32) (*os.File, error) {
	if len(components) == 0 {
		return nil, errEntryName
	}
	dir, err := OpenBoundDir(base, components[:len(components)-1], owner)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return OpenEntry(dir, components[len(components)-1])
}

func OpenEntry(dir *os.File, name string) (*os.File, error) {
	if err := entryName(name); err != nil {
		return nil, err
	}
	var before unix.Stat_t
	if err := unix.Fstatat(FdOf(dir), name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, err
	}
	if before.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, errNotRegular
	}
	fd, err := unix.Openat(FdOf(dir), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		f.Close()
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		f.Close()
		return nil, errNotRegular
	}
	if st.Nlink > 1 {
		f.Close()
		return nil, errHardLinked
	}
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		f.Close()
		return nil, err
	}
	if flags&unix.O_NONBLOCK != 0 {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags&^unix.O_NONBLOCK); err != nil {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}

func ReadDirBound(dir *os.File, visit func(BoundEntry) bool) (bool, error) {
	fd, err := unix.Openat(FdOf(dir), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, err
	}
	rd := os.NewFile(uintptr(fd), ".")
	defer rd.Close()
	for {
		batch, err := rd.ReadDir(256)
		for _, de := range batch {
			var st unix.Stat_t
			if unix.Fstatat(FdOf(dir), de.Name(), &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
				continue
			}
			kind := st.Mode & unix.S_IFMT
			e := BoundEntry{
				Name:     de.Name(),
				IsFile:   kind == unix.S_IFREG,
				IsDir:    kind == unix.S_IFDIR,
				Size:     st.Size,
				Modified: statMtime(&st),
				Changed:  statCtime(&st),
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

func MakeNewDir(dir *os.File, name string, mode uint32) (*os.File, error) {
	if err := entryName(name); err != nil {
		return nil, err
	}
	if err := unix.Mkdirat(FdOf(dir), name, mode); err != nil {
		return nil, err
	}
	return OpenDirEntry(dir, name)
}

func RemoveEmptyDir(dir *os.File, name string, child *os.File) error {
	if err := entryName(name); err != nil {
		return err
	}
	var meta unix.Stat_t
	if err := unix.Fstat(FdOf(child), &meta); err != nil {
		return err
	}
	var cur unix.Stat_t
	if err := unix.Fstatat(FdOf(dir), name, &cur, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if cur.Dev != meta.Dev || cur.Ino != meta.Ino {
		return errors.New("directory was replaced")
	}
	return unix.Unlinkat(FdOf(dir), name, unix.AT_REMOVEDIR)
}

func UnlinkIn(dir *os.File, name string) error {
	if err := entryName(name); err != nil {
		return err
	}
	return unix.Unlinkat(FdOf(dir), name, 0)
}

func statMtime(st *unix.Stat_t) time.Time {
	return time.Unix(st.Mtim.Unix())
}

func statCtime(st *unix.Stat_t) time.Time {
	return time.Unix(st.Ctim.Unix())
}

func IsNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOENT)
}

func IsInvalid(err error) bool {
	return errors.Is(err, errEntryName) || errors.Is(err, errNotRegular) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EINVAL)
}

func IsPermissionDenied(err error) bool {
	return errors.Is(err, errOwnerMismatch) || errors.Is(err, errHardLinked) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM)
}
