package localfs

import (
	"context"
	"io"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (*FS) OpenAppendPrivate(ctx context.Context, path string) (ports.AppendHandle, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	f, err := openAppendPrivate(path)
	if err != nil {
		return nil, err
	}
	return appendHandle{handle{f}}, nil
}

func (*FS) LockExclusive(ctx context.Context, path string) (io.Closer, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	return lockExclusive(ctx, path)
}

type appendHandle struct{ handle }

func AppendHandleOf(f *os.File) ports.AppendHandle { return appendHandle{handle{f}} }

func (h appendHandle) Append(ctx context.Context, data []byte) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	_, err := h.f.Write(data)
	return err
}

func (h appendHandle) Sync(ctx context.Context) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	return h.f.Sync()
}
