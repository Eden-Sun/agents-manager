package localfs

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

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
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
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
	if err := ctxErr(ctx); err != nil {
		return err
	}
	dir, name := filepath.Dir(path), filepath.Base(path)
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.am-tmp.%d.%d", name, os.Getpid(), seq.Add(1)))
	if err := writeTemp(tmp, data, mode.Perm()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	syncDir(dir)
	return nil
}

func writeTemp(tmp string, data []byte, mode fs.FileMode) error {
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
