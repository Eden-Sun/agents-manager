//go:build windows

package localfs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

const lockPoll = 5 * time.Millisecond

func openAppendPrivate(path string) (*os.File, error) {
	return openPrivateAppend(path)
}

func lockExclusive(ctx context.Context, path string) (io.Closer, error) {
	f, err := openAppendPrivate(path)
	if err != nil {
		return nil, err
	}
	return LockOpened(ctx, f, path)
}

func LockOpened(ctx context.Context, f *os.File, path string) (io.Closer, error) {
	for {
		err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{OffsetHigh: 0xFFFFFFFF})
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			_ = f.Close()
			return nil, &fs.PathError{Op: "lock", Path: path, Err: err}
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctxErr(ctx)
		case <-time.After(lockPoll):
		}
	}
}
