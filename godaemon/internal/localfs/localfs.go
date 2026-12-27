package localfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const createAttempts = 16

var seq atomic.Uint64

type FS struct{}

func New() *FS { return &FS{} }

func (*FS) PortMode() ports.Mode { return ports.ModeLive }

func ctxErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	return nil
}

func (*FS) ReadFile(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	f, err := openRead(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "read", Path: path, Err: fmt.Errorf("not a regular file: %s", st.Mode().Type())}
	}
	if maxBytes <= 0 {
		return io.ReadAll(f)
	}
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func (*FS) ReadDir(ctx context.Context, path string) ([]fs.DirEntry, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	return os.ReadDir(path)
}

func (*FS) Stat(ctx context.Context, path string) (fs.FileInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	return os.Stat(path)
}

func (*FS) Lstat(ctx context.Context, path string) (fs.FileInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	return os.Lstat(path)
}

func (*FS) Canonicalize(ctx context.Context, path string) (string, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		return "", &fs.PathError{Op: "canonicalize", Path: path, Err: fs.ErrInvalid}
	}
	return resolvePath(path)
}

func ResolvePath(path string) (string, error) { return resolvePath(path) }

func (*FS) Readlink(ctx context.Context, path string) (string, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	return os.Readlink(path)
}

func (*FS) Chmod(ctx context.Context, path string, mode fs.FileMode) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	return os.Chmod(path, mode.Perm())
}

func (*FS) MkdirAll(ctx context.Context, path string, perm fs.FileMode) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	return mkdirAllPlatform(path, perm.Perm())
}

func (*FS) Rename(ctx context.Context, oldPath, newPath string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	return os.Rename(oldPath, newPath)
}

func (*FS) Remove(ctx context.Context, path string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	return os.Remove(path)
}

func (*FS) WriteFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode) error {
	return writeFileAtomic(ctx, path, data, mode, nil)
}

func (*FS) WriteFileAtomicChecked(ctx context.Context, path string, data []byte, mode fs.FileMode, beforeRename func() error) error {
	return writeFileAtomic(ctx, path, data, mode, beforeRename)
}

func writeFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode, beforeRename func() error) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	return writeAtomicPlatform(ctx, path, data, mode, beforeRename)
}

func SetAside(path string) error {
	err := os.Rename(path, path+".unreadable")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		err = os.Remove(path)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
