//go:build unix

package fsbound

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func openErr(err error) error {
	if errors.Is(err, unix.ENOENT) {
		return ErrEditUnresolved
	}
	return ErrEditRefused
}

func OpenEditTarget(root *os.File, parts []string, mode EditMode, maxBytes int64) (*os.File, error) {
	if len(parts) == 0 {
		if mode != EditRead {
			return nil, ErrEditPathRequired
		}
		fd, err := unix.Openat(FdOf(root), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, ErrEditRefused
		}
		return checkEditTarget(os.NewFile(uintptr(fd), "."), false, maxBytes)
	}
	fd, err := unix.FcntlInt(uintptr(FdOf(root)), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, ErrEditRefused
	}
	dir := os.NewFile(uintptr(fd), ".")
	for _, part := range parts[:len(parts)-1] {
		next, err := OpenDirEntry(dir, part)
		dir.Close()
		if err != nil {
			return nil, openErr(err)
		}
		dir = next
	}
	defer dir.Close()
	name := parts[len(parts)-1]
	if err := entryName(name); err != nil {
		return nil, ErrEditRefused
	}
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	var perm uint32
	switch mode {
	case EditRead:
	case EditWrite:
		flags = unix.O_RDWR | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	case EditCreate:
		flags = unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
		perm = 0o600
	}
	nfd, err := unix.Openat(FdOf(dir), name, flags, perm)
	if err != nil {
		return nil, openErr(err)
	}
	return checkEditTarget(os.NewFile(uintptr(nfd), name), mode != EditRead, maxBytes)
}

func ReplaceContent(f *os.File, data []byte) error {
	if _, err := f.WriteAt(data, 0); err != nil {
		return err
	}
	if err := f.Truncate(int64(len(data))); err != nil {
		return err
	}
	return f.Sync()
}

func checkEditTarget(f *os.File, write bool, maxBytes int64) (*os.File, error) {
	var st unix.Stat_t
	if err := unix.Fstat(FdOf(f), &st); err != nil {
		f.Close()
		return nil, ErrEditRefused
	}
	kind := st.Mode & unix.S_IFMT
	isFile := kind == unix.S_IFREG
	isDir := kind == unix.S_IFDIR
	if (!isFile && (write || !isDir)) || (write && st.Nlink != 1) {
		f.Close()
		return nil, ErrEditNotEditable
	}
	if st.Size > maxBytes {
		f.Close()
		return nil, ErrEditTooLarge
	}
	flags, err := unix.FcntlInt(uintptr(FdOf(f)), unix.F_GETFL, 0)
	if err != nil {
		f.Close()
		return nil, ErrEditRefused
	}
	if flags&unix.O_NONBLOCK != 0 {
		if _, err := unix.FcntlInt(uintptr(FdOf(f)), unix.F_SETFL, flags&^unix.O_NONBLOCK); err != nil {
			f.Close()
			return nil, ErrEditRefused
		}
	}
	return f, nil
}
