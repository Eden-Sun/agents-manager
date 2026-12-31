package remote

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const LocalHost = "local"

type Conn interface {
	Name() string
	IsConnected() bool
	RemotePath() string
	Home(ctx context.Context) (string, error)
	ExecTimeout(ctx context.Context, script string, timeout time.Duration) ([]byte, error)
	ExecStdin(ctx context.Context, script string, data []byte, timeout time.Duration) ([]byte, error)
	Stream(ctx context.Context, script string, stdin []byte) (io.ReadCloser, error)
}

type Env interface {
	BotHost(ctx context.Context, botID string) (string, error)
	HostConn(ctx context.Context, host string) (Conn, bool)
	Instance() (string, bool)
	IsShareBot(ctx context.Context, botID string) (bool, error)
}

type Target struct {
	Conn       Conn
	Dir        string
	ExpiredDir string
	Keep       bool
	KeepDays   int
}

var (
	fileHeadTimeout = FileHeadTimeout
	fileIdleTimeout = FileIdleTimeout
)

func conflict(reason string, extra map[string]any) *ports.LcError {
	return ports.NewLcConflict(reason, extra)
}

func unreachable(host string) *ports.LcError {
	return conflict("outbox_remote_unreachable", UnreachableBody(host))
}

func notFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func Gone() *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFoundValue, Body: map[string]any{"error": "not_found", "reason": "outbox_file_gone"}}
}

func Invalid() *ports.LcError {
	return &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "bad_request", "reason": "outbox_untrusted"}}
}

func Changed() *ports.LcError {
	return conflict("outbox_file_changed", nil)
}

func ResolveTarget(ctx context.Context, env Env, botID string) (*Target, error) {
	host, err := env.BotHost(ctx, botID)
	if err != nil {
		return nil, notFound("bot")
	}
	if host == LocalHost {
		return nil, nil
	}
	conn, ok := env.HostConn(ctx, host)
	if !ok || conn == nil || !conn.IsConnected() {
		return nil, unreachable(host)
	}
	home, err := conn.Home(ctx)
	if err != nil {
		return nil, unreachable(host)
	}
	instance, hasInstance := env.Instance()
	dir, ok := RemoteDir(home, instance, hasInstance, botID)
	if !ok {
		return nil, notFound("bot")
	}
	expiredDir, ok := RemoteExpiredDir(home, instance, hasInstance, botID)
	if !ok {
		return nil, notFound("bot")
	}
	share, err := env.IsShareBot(ctx, botID)
	return &Target{Conn: conn, Dir: dir, ExpiredDir: expiredDir, Keep: err != nil || share}, nil
}

func List(ctx context.Context, t *Target, now uint64) map[string]any {
	name := t.Conn.Name()
	if !t.Conn.IsConnected() {
		return DisconnectedListBody(name, t.Keep)
	}
	script := ListScript(t.Dir, t.KeepDays)
	if t.Keep {
		script = ListScriptKeep(t.Dir)
	}
	out, err := t.Conn.ExecTimeout(ctx, script, ListTimeout)
	if err != nil {
		slog.Warn("could not list a remote outbox", "host", name, "error", err)
	}
	return ListBody(t.Dir, name, t.Keep, utf8lossy.String(out), err, now)
}

func acquire(ctx context.Context, host string) func() {
	s := FileSlot(host)
	select {
	case s <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-s }) }
	case <-ctx.Done():
		return func() {}
	}
}

type Download struct {
	Name   string
	Len    uint64
	Inline bool
	Body   io.ReadCloser

	Partial       bool
	Unsatisfiable bool
	Start         uint64
	Size          uint64
	Modified      string
}

var errRetryWhole = errors.New("outbox remote: serve the whole file instead")

func File(ctx context.Context, t *Target, requested string, inline bool) (*Download, error) {
	return open(ctx, t, requested, inline, nil, "")
}

func FileRange(ctx context.Context, t *Target, requested string, inline bool, spec outbox.RangeSpec, ifRange string) (*Download, error) {
	d, err := open(ctx, t, requested, inline, &spec, ifRange)
	if errors.Is(err, errRetryWhole) {
		return File(ctx, t, requested, inline)
	}
	return d, err
}

func open(ctx context.Context, t *Target, requested string, inline bool, spec *outbox.RangeSpec, ifRange string) (*Download, error) {
	host := t.Conn.Name()
	if !t.Conn.IsConnected() {
		return nil, unreachable(host)
	}
	name, ok := SafeName(t.Dir, requested)
	if !ok {
		return nil, notFound("file")
	}
	release := acquire(ctx, host)
	script := FileScript(t.Dir, name)
	if spec != nil {
		script = RangeScript(t.Dir, name, *spec)
	}
	stream, err := t.Conn.Stream(ctx, script, []byte{})
	if err != nil {
		release()
		return nil, unreachable(host)
	}
	br := bufio.NewReader(stream)
	type result struct {
		o   Opening
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer gosafe.Recover("remote.File")
		o, err := ReadOpening(br)
		done <- result{o, err}
	}()
	timer := time.NewTimer(fileHeadTimeout)
	defer timer.Stop()
	var opening Opening
	select {
	case r := <-done:
		if r.err != nil {
			stream.Close()
			release()
			if spec != nil && errors.Is(r.err, errProtocol) {
				return nil, errRetryWhole
			}
			return nil, unreachable(host)
		}
		opening = r.o
	case <-timer.C:
		stream.Close()
		release()
		return nil, unreachable(host)
	}
	switch opening.Kind {
	case OpeningMissing:
		stream.Close()
		release()
		return nil, notFound("file")
	case OpeningTooLarge:
		stream.Close()
		release()
		return nil, conflict("file_too_large", map[string]any{"reason": "file_too_large", "size": opening.Len, "max": uint64(outbox.MaxBytes)})
	case OpeningFile:
	case OpeningRange:
		if spec == nil {
			stream.Close()
			release()
			return nil, unreachable(host)
		}
	}
	if outbox.ContentIsWithheld(opening.Head) {
		stream.Close()
		release()
		return nil, notFound("file")
	}
	download := path.Base(name)
	if opening.Kind == OpeningRange {
		modified := time.Unix(int64(opening.Modified), 0).UTC().Format(http.TimeFormat)
		start, length, kind := spec.Resolve(int64(opening.Len))
		agrees := kind == outbox.RangeOK && opening.Count > 0 && uint64(start) == opening.Start && uint64(length) == opening.Count
		if kind == outbox.RangeUnsatisfiable && opening.Count == 0 {
			stream.Close()
			release()
			return &Download{Name: download, Size: opening.Len, Modified: modified, Unsatisfiable: true, Body: http.NoBody}, nil
		}
		if !agrees || (ifRange != "" && ifRange != modified) {
			stream.Close()
			release()
			return nil, errRetryWhole
		}
		var head []byte
		if held := uint64(len(opening.Head)); opening.Start < held {
			head = opening.Head[opening.Start:min(opening.Start+opening.Count, held)]
		}
		return &Download{
			Name:     download,
			Len:      opening.Count,
			Inline:   inline && outbox.IsInlineAllowed(download),
			Body:     newExactBody(head, br, stream, opening.Count, fileIdleTimeout, release),
			Partial:  true,
			Start:    opening.Start,
			Size:     opening.Len,
			Modified: modified,
		}, nil
	}
	return &Download{
		Name:   download,
		Len:    opening.Len,
		Inline: inline && outbox.IsInlineAllowed(download),
		Body:   newExactBody(opening.Head, br, stream, opening.Len, fileIdleTimeout, release),
	}, nil
}

var (
	errShort = errors.New("outbox file ended before its announced size")
	errIdle  = errors.New("outbox file went idle")
)

const exactChunk = 64 * 1024

type chunk struct {
	b   []byte
	err error
}

type exactBody struct {
	head      []byte
	remaining uint64
	idle      time.Duration
	chunks    chan chunk
	pending   []byte
	failed    error
	closer    io.Closer
	release   func()
	stop      chan struct{}
	closeOnce sync.Once
}

func newExactBody(head []byte, r io.Reader, closer io.Closer, length uint64, idle time.Duration, release func()) *exactBody {
	remaining := length - min(length, uint64(len(head)))
	b := &exactBody{head: head, remaining: remaining, idle: idle, chunks: make(chan chunk), closer: closer, release: release, stop: make(chan struct{})}
	go func() {
		defer gosafe.Recover("remote.newExactBody")
		b.pump(r, remaining)
	}()
	return b
}

func (b *exactBody) pump(r io.Reader, remaining uint64) {
	for remaining > 0 {
		buf := make([]byte, min(remaining, exactChunk))
		n, err := r.Read(buf)
		if n > 0 {
			remaining -= uint64(n)
			select {
			case b.chunks <- chunk{b: buf[:n]}:
			case <-b.stop:
				return
			}
			continue
		}
		if err == nil {
			continue
		}
		if err == io.EOF {
			err = errShort
		}
		select {
		case b.chunks <- chunk{err: err}:
		case <-b.stop:
		}
		return
	}
}

func (b *exactBody) Read(p []byte) (int, error) {
	if b.failed != nil {
		return 0, b.failed
	}
	if len(b.head) > 0 {
		n := copy(p, b.head)
		b.head = b.head[n:]
		return n, nil
	}
	if len(b.pending) > 0 {
		n := copy(p, b.pending)
		b.pending = b.pending[n:]
		return n, nil
	}
	if b.remaining == 0 {
		return 0, io.EOF
	}
	timer := time.NewTimer(b.idle)
	defer timer.Stop()
	select {
	case c := <-b.chunks:
		if c.err != nil {
			b.failed = c.err
			return 0, c.err
		}
		b.remaining -= uint64(len(c.b))
		n := copy(p, c.b)
		b.pending = c.b[n:]
		return n, nil
	case <-timer.C:
		b.failed = errIdle
		return 0, errIdle
	}
}

func (b *exactBody) Close() error {
	var err error
	b.closeOnce.Do(func() {
		close(b.stop)
		err = b.closer.Close()
		b.release()
	})
	return err
}

func (d *Download) Write(w http.ResponseWriter) error {
	defer d.Body.Close()
	h := w.Header()
	if d.Unsatisfiable {
		h.Set("Accept-Ranges", "bytes")
		h.Set("Last-Modified", d.Modified)
		h.Set("Content-Range", "bytes */"+strconv.FormatUint(d.Size, 10))
		h.Set("Cache-Control", "private, no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return nil
	}
	status := http.StatusOK
	if d.Partial {
		status = http.StatusPartialContent
		h.Set("Accept-Ranges", "bytes")
		h.Set("Last-Modified", d.Modified)
		h.Set("Content-Range", "bytes "+strconv.FormatUint(d.Start, 10)+"-"+strconv.FormatUint(d.Start+d.Len-1, 10)+"/"+strconv.FormatUint(d.Size, 10))
	}
	h.Set("Content-Type", outbox.MimeOf(d.Name))
	h.Set("Content-Disposition", outbox.ContentDisposition(d.Name, d.Inline))
	h.Set("Content-Length", strconv.FormatUint(d.Len, 10))
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if d.Inline {
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	}
	w.WriteHeader(status)
	_, err := io.Copy(w, d.Body)
	return err
}

func Delete(ctx context.Context, t *Target, requested string) error {
	host := t.Conn.Name()
	if !t.Conn.IsConnected() {
		return unreachable(host)
	}
	name, ok := SafeName(t.Dir, requested)
	if !ok {
		return Invalid()
	}
	payload, err := DeletePayload(t.Dir, name)
	if err != nil {
		return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	release := acquire(ctx, host)
	defer release()
	out, err := t.Conn.ExecStdin(ctx, hosts.RemotePathPrefix(t.Conn.RemotePath())+DeleteCommand(), payload, ListTimeout)
	if err != nil {
		slog.Warn("could not delete a remote outbox file", "host", host, "error", err)
		return unreachable(host)
	}
	switch kind, msg := ParseDeleteResult(utf8lossy.String(out)); kind {
	case DeleteDone:
		return nil
	case DeleteGone:
		return Gone()
	case DeleteInvalid:
		return Invalid()
	case DeleteChanged:
		return Changed()
	case DeleteUnavailable:
		return conflict("outbox_remote_delete_unavailable", map[string]any{"host": host})
	case DeleteFailed:
		return &ports.LcError{Kind: ports.LcUpstream, Message: msg}
	default:
		return &ports.LcError{Kind: ports.LcUpstream, Message: msg}
	}
}

func ListFor(ctx context.Context, env Env, botID string, now uint64, keepDays int) (map[string]any, bool, error) {
	t, err := ResolveTarget(ctx, env, botID)
	if err != nil {
		var lc *ports.LcError
		if errors.As(err, &lc) && lc.Kind == ports.LcConflict {
			return map[string]any{"files": []Entry{}, "ttl_secs": uint64(outbox.TTLSecs), "reason": lc.Body["reason"], "host": lc.Body["host"]}, true, nil
		}
		return nil, false, err
	}
	if t == nil {
		return nil, false, nil
	}
	t.KeepDays = outbox.ExpiredKeepDaysOrDefault(keepDays)
	return List(ctx, t, now), true, nil
}

func ListExpired(ctx context.Context, t *Target) map[string]any {
	name := t.Conn.Name()
	keepDays := outbox.ExpiredKeepDaysOrDefault(t.KeepDays)
	if !t.Conn.IsConnected() {
		return map[string]any{"files": []any{}, "keep_days": keepDays, "reason": "outbox_remote_unreachable", "host": name}
	}
	out, err := t.Conn.ExecTimeout(ctx, ListExpiredScript(t.ExpiredDir, keepDays), ListTimeout)
	if err != nil {
		slog.Warn("could not list a remote expired outbox", "host", name, "error", err)
	}
	return ExpiredListBody(name, keepDays, utf8lossy.String(out), err)
}

func ListExpiredFor(ctx context.Context, env Env, botID string, keepDays int) (map[string]any, bool, error) {
	keepDays = outbox.ExpiredKeepDaysOrDefault(keepDays)
	t, err := ResolveTarget(ctx, env, botID)
	if err != nil {
		var lc *ports.LcError
		if errors.As(err, &lc) && lc.Kind == ports.LcConflict {
			return map[string]any{"files": []any{}, "keep_days": keepDays, "reason": lc.Body["reason"], "host": lc.Body["host"]}, true, nil
		}
		return nil, false, err
	}
	if t == nil {
		return nil, false, nil
	}
	t.KeepDays = keepDays
	return ListExpired(ctx, t), true, nil
}

func RestoreExpired(ctx context.Context, t *Target, requested string) (string, error) {
	host := t.Conn.Name()
	if !t.Conn.IsConnected() {
		return "", unreachable(host)
	}
	name, ok := SafeName(t.ExpiredDir, requested)
	if !ok {
		return "", Invalid()
	}
	payload, err := RestorePayload(t.ExpiredDir, t.Dir, name)
	if err != nil {
		return "", &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	release := acquire(ctx, host)
	defer release()
	out, err := t.Conn.ExecStdin(ctx, hosts.RemotePathPrefix(t.Conn.RemotePath())+RestoreCommand(), payload, ListTimeout)
	if err != nil {
		slog.Warn("could not restore a remote expired outbox file", "host", host, "error", err)
		return "", unreachable(host)
	}
	restored, kind, msg := ParseRestoreResult(utf8lossy.String(out))
	switch kind {
	case RestoreDone:
		return restored, nil
	case RestoreGone:
		return "", Gone()
	case RestoreInvalid:
		return "", Invalid()
	case RestoreChanged:
		return "", Changed()
	case RestoreUnavailable:
		return "", conflict("outbox_remote_restore_unavailable", map[string]any{"host": host})
	case RestoreFailed:
		return "", &ports.LcError{Kind: ports.LcUpstream, Message: msg}
	default:
		return "", &ports.LcError{Kind: ports.LcUpstream, Message: msg}
	}
}
