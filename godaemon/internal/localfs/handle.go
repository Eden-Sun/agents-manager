package localfs

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type handle struct{ f *os.File }

func OpenRegularFile(path string) (*os.File, error) { return openRegular(path) }

func (*FS) OpenRegular(ctx context.Context, path string) (ports.FileHandle, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	return handle{f}, nil
}

func (*FS) OpenFollow(ctx context.Context, path string) (ports.FileHandle, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	f, err := openRead(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = &fs.PathError{Op: "open", Path: path, Err: fmt.Errorf("not a regular file: %w", fs.ErrInvalid)}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return handle{f}, nil
}

func (*FS) StatIdentity(ctx context.Context, path string) (ports.FileStat, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.FileStat{}, err
	}
	return statPath(path)
}

func (h handle) ReadAt(ctx context.Context, offset int64, n int) ([]byte, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	if offset < 0 || n < 0 {
		return nil, &fs.PathError{Op: "read", Path: h.f.Name(), Err: fs.ErrInvalid}
	}
	return io.ReadAll(io.NewSectionReader(h.f, offset, int64(n)))
}

func (h handle) Stat(ctx context.Context) (ports.FileStat, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.FileStat{}, err
	}
	return statFile(h.f)
}

func (h handle) Close() error { return h.f.Close() }
