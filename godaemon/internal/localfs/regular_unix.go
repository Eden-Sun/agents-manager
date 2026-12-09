//go:build unix

package localfs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func refuse(path, why string, kind error) error {
	return &fs.PathError{Op: "open", Path: path, Err: fmt.Errorf("%s: %w", why, kind)}
}

func openRegular(path string) (*os.File, error) {
	parts := strings.Split(path, "/")
	anchor := -1
	for i, p := range slices.Backward(parts) {
		if p == "projects" || p == "sessions" {
			anchor = i
			break
		}
	}
	var fd int
	var err error
	if anchor < 0 {
		fd, err = unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(err, unix.ELOOP) {
			return nil, refuse(path, "symbolic link", fs.ErrInvalid)
		}
		if err != nil {
			return nil, &fs.PathError{Op: "open", Path: path, Err: err}
		}
	} else {
		fd, err = openAnchored(path, parts, anchor)
		if err != nil {
			return nil, err
		}
	}
	f := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = f.Close()
		return nil, &fs.PathError{Op: "fstat", Path: path, Err: err}
	}
	if uint32(st.Mode)&unix.S_IFMT != unix.S_IFREG {
		_ = f.Close()
		return nil, refuse(path, "not a regular file", fs.ErrInvalid)
	}
	if st.Nlink > 1 {
		_ = f.Close()
		return nil, refuse(path, "file has more than one hard link", fs.ErrPermission)
	}
	return f, nil
}

func openAnchored(path string, parts []string, anchor int) (int, error) {
	if !filepath.IsAbs(path) {
		return -1, refuse(path, "transcript path is not absolute", fs.ErrInvalid)
	}
	root := "/" + filepath.Join(parts[:anchor+1]...)
	info, err := os.Lstat(root)
	if err != nil {
		return -1, err
	}
	if !info.IsDir() {
		return -1, refuse(path, "transcript root is not a real directory", fs.ErrInvalid)
	}
	config, err := filepath.EvalSymlinks(filepath.Dir(root))
	if err != nil {
		return -1, err
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return -1, err
	}
	if resolved != filepath.Join(config, parts[anchor]) {
		return -1, refuse(path, "transcript root escaped its account directory", fs.ErrPermission)
	}
	var chain []string
	for _, p := range append(strings.Split(resolved, "/"), parts[anchor+1:]...) {
		switch p {
		case "", ".":
		case "..":
			return -1, refuse(path, "unsafe transcript path", fs.ErrInvalid)
		default:
			chain = append(chain, p)
		}
	}
	dir, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	last := len(chain) - 1
	for _, part := range chain[:last] {
		next, err := unix.Openat(dir, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(dir)
		if err != nil {
			return -1, &fs.PathError{Op: "openat", Path: path, Err: err}
		}
		dir = next
	}
	defer unix.Close(dir)
	var before unix.Stat_t
	if err := unix.Fstatat(dir, chain[last], &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return -1, &fs.PathError{Op: "fstatat", Path: path, Err: err}
	}
	if uint32(before.Mode)&unix.S_IFMT != unix.S_IFREG {
		return -1, refuse(path, "not a regular file", fs.ErrInvalid)
	}
	fd, err := unix.Openat(dir, chain[last], unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &fs.PathError{Op: "openat", Path: path, Err: err}
	}
	return fd, nil
}

func toFileStat(st *unix.Stat_t) ports.FileStat {
	return ports.FileStat{
		Len:      st.Size,
		Mode:     fs.FileMode(st.Mode) & fs.ModePerm,
		Instance: ports.FileInstance{Known: true, Dev: uint64(st.Dev), Ino: uint64(st.Ino)},
		Mtime:    ports.FileTime{Sec: int64(st.Mtim.Sec), Nsec: int64(st.Mtim.Nsec)},
		Ctime:    ports.FileTime{Sec: int64(st.Ctim.Sec), Nsec: int64(st.Ctim.Nsec)},
	}
}

func statPath(path string) (ports.FileStat, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return ports.FileStat{}, &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	return toFileStat(&st), nil
}

func statFile(f *os.File) (ports.FileStat, error) {
	raw, err := f.SyscallConn()
	if err != nil {
		return ports.FileStat{}, err
	}
	var st unix.Stat_t
	var serr error
	if err := raw.Control(func(fd uintptr) { serr = unix.Fstat(int(fd), &st) }); err != nil {
		return ports.FileStat{}, err
	}
	if serr != nil {
		return ports.FileStat{}, &fs.PathError{Op: "fstat", Path: f.Name(), Err: serr}
	}
	return toFileStat(&st), nil
}
