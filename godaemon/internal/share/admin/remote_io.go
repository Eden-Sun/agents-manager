package admin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
)

const streamChunk = 64 * 1024

var (
	ErrStreamTruncated = errors.New("remote file was truncated")
	ErrStreamIdle      = errors.New("remote download went idle")
	ErrStreamCancelled = errors.New("remote download was cancelled")
)

type bodyWatch struct {
	file  *RemoteFile
	timer *time.Timer
	stop  func() bool
	idle  atomic.Bool
	gone  atomic.Bool
}

func watchBody(ctx context.Context, f *RemoteFile, idle time.Duration) *bodyWatch {
	w := &bodyWatch{file: f}
	w.timer = time.AfterFunc(idle, func() {
		w.idle.Store(true)
		_ = f.Close()
	})
	w.stop = context.AfterFunc(ctx, func() {
		w.gone.Store(true)
		_ = f.Close()
	})
	return w
}

func (w *bodyWatch) done() {
	w.timer.Stop()
	w.stop()
}

func (w *bodyWatch) why(err error) error {
	switch {
	case w.idle.Load():
		return ErrStreamIdle
	case w.gone.Load():
		return ErrStreamCancelled
	}
	return err
}

func (f *RemoteFile) pump(ctx context.Context, idle time.Duration, emit func([]byte) error) error {
	defer f.Close()
	if uint64(len(f.Head)) > f.Len {
		return ErrStreamTruncated
	}
	if len(f.Head) > 0 {
		if err := emit(f.Head); err != nil {
			return err
		}
	}
	remaining := f.Len - uint64(len(f.Head))
	if remaining == 0 {
		return nil
	}
	if f.Body == nil {
		return ErrStreamTruncated
	}
	w := watchBody(ctx, f, idle)
	defer w.done()
	buf := make([]byte, min(remaining, streamChunk))
	for remaining > 0 {
		w.timer.Reset(idle)
		n, err := f.Body.Read(buf[:min(remaining, uint64(len(buf)))])
		w.timer.Stop()
		if w.idle.Load() || w.gone.Load() {
			return w.why(err)
		}
		if n > 0 {
			remaining -= uint64(n)
			if werr := emit(buf[:n]); werr != nil {
				return werr
			}
		}
		switch {
		case err == nil && n == 0:
			return io.ErrNoProgress
		case err == nil, remaining == 0:
		case err == io.EOF:
			return ErrStreamTruncated
		default:
			return err
		}
	}
	return nil
}

func (f *RemoteFile) CopyTo(ctx context.Context, dst io.Writer, idle time.Duration) error {
	if f == nil {
		return ErrStreamTruncated
	}
	return f.pump(ctx, idle, func(p []byte) error {
		_, err := dst.Write(p)
		return err
	})
}

func (f *RemoteFile) Collect(ctx context.Context, idle time.Duration) ([]byte, error) {
	if f == nil {
		return nil, ErrStreamTruncated
	}
	out := make([]byte, 0, f.Len)
	conn := f.conn
	if err := f.pump(ctx, idle, func(p []byte) error {
		out = append(out, p...)
		return nil
	}); err != nil {
		return nil, err
	}
	if conn != nil && !conn.IsCurrentNow() {
		return nil, ErrSuperseded
	}
	return out, nil
}

func StreamHeaders(h http.Header, name string, size uint64) {
	h.Set("Content-Type", outbox.MimeOf(name))
	h.Set("Content-Disposition", outbox.ContentDisposition(name, false))
	h.Set("Content-Length", strconv.FormatUint(size, 10))
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
}

func StreamResponse(w http.ResponseWriter, r *http.Request, name string, f *RemoteFile) {
	defer f.Close()
	StreamHeaders(w.Header(), name, f.Len)
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	err := f.pump(r.Context(), TimeoutStreamIdle, func(p []byte) error {
		if _, err := w.Write(p); err != nil {
			return err
		}
		_ = rc.Flush()
		return nil
	})
	if err != nil {
		panic(http.ErrAbortHandler)
	}
}
