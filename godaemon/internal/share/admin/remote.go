package admin

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const (
	instructionsStdoutMax = 8 * 1024 * 1024
	outboxListStdoutMax   = 4 * 1024 * 1024
)

func lossy(out []byte) []byte { return []byte(utf8lossy.String(out)) }

func execBytes(ctx context.Context, conn *FencedConn, host, script string, timeout time.Duration, limit uint64, what string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	rc, err := conn.Stream(ctx, script, []byte{})
	if err != nil {
		slog.Warn(what+" ssh failed", "host", host, "error", err)
		return nil, ErrUnavailable
	}
	type result struct {
		out []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer gosafe.Recover("admin.execBytes")
		b, err := io.ReadAll(io.LimitReader(rc, int64(limit)+1))
		done <- result{b, err}
	}()
	select {
	case r := <-done:
		rc.Close()
		if r.err != nil || uint64(len(r.out)) > limit || !conn.IsCurrentNow() {
			return nil, ErrUnavailable
		}
		return r.out, nil
	case <-ctx.Done():
		rc.Close()
		return nil, ErrUnavailable
	}
}

func ResolveFolder(ctx context.Context, conn *FencedConn, p string) (ResolvedFolder, error) {
	if !conn.IsConnected() {
		return ResolvedFolder{}, ErrUnavailable
	}
	permit, err := AcquireSlot(ctx, conn.Name(), TimeoutQuick)
	if err != nil {
		return ResolvedFolder{}, err
	}
	defer permit.Release()
	inst, has := conn.Instance()
	out, err := conn.ExecTimeout(ctx, ResolveFolderScript(p, inst, has), TimeoutQuick)
	if err != nil {
		slog.Warn("resolve_folder ssh failed", "host", conn.Name(), "error", err)
		return ResolvedFolder{}, ErrUnavailable
	}
	return ParseResolveFolder(lossy(out))
}

func CreateFolder(ctx context.Context, conn *FencedConn, root, name string) (string, error) {
	if !conn.IsConnected() {
		return "", ErrUnavailable
	}
	permit, err := AcquireSlot(ctx, conn.Name(), TimeoutQuick)
	if err != nil {
		return "", err
	}
	defer permit.Release()
	out, err := conn.ExecTimeout(ctx, CreateFolderScript(root, name), TimeoutQuick)
	if err != nil {
		slog.Warn("create_folder ssh failed", "host", conn.Name(), "error", err)
		return "", ErrUnavailable
	}
	return ParseCreateFolder(lossy(out))
}

func WritePrivateFiles(ctx context.Context, conn *FencedConn, dir string, files []PrivateFile) error {
	if !conn.IsConnected() {
		return ErrUnavailable
	}
	permit, err := AcquireSlot(ctx, conn.Name(), TimeoutQuick)
	if err != nil {
		return err
	}
	defer permit.Release()
	out, err := conn.ExecStdin(ctx, WritePrivateFilesScript(dir), EncodePrivateFilesStdin(files), TimeoutQuick)
	if err != nil {
		slog.Warn("write_private_files ssh failed", "host", conn.Name(), "error", err)
		return ErrUnavailable
	}
	return ParseWritePrivateFiles(lossy(out), files)
}

func (r *RemoteSite) quick(ctx context.Context, timeout time.Duration, script, what string) ([]byte, func(), error) {
	if !r.Conn.IsConnected() {
		return nil, nil, ErrUnavailable
	}
	permit, err := AcquireSlot(ctx, r.Host, timeout)
	if err != nil {
		return nil, nil, err
	}
	out, err := r.Conn.ExecTimeout(ctx, script, timeout)
	if err != nil {
		permit.Release()
		slog.Warn(what+" ssh failed", "host", r.Host, "error", err)
		return nil, nil, ErrUnavailable
	}
	return lossy(out), permit.Release, nil
}

func (r *RemoteSite) RemoveCreatedFolder(ctx context.Context) error {
	out, done, err := r.quick(ctx, TimeoutQuick, RemoveCreatedFolderScript(r.Workspace), "remove_created_folder")
	if err != nil {
		return err
	}
	defer done()
	return parseOK(out)
}

func (r *RemoteSite) EnsureInbox(ctx context.Context) error {
	out, done, err := r.quick(ctx, TimeoutQuick, EnsureInboxScript(r.Workspace), "ensure_inbox")
	if err != nil {
		return err
	}
	defer done()
	return parseEnsureInbox(out)
}

func (r *RemoteSite) Instructions(ctx context.Context) (string, error) {
	if !r.Conn.IsConnected() {
		return "", ErrUnavailable
	}
	permit, err := AcquireSlot(ctx, r.Host, TimeoutQuick)
	if err != nil {
		return "", err
	}
	defer permit.Release()
	out, err := execBytes(ctx, r.Conn, r.Host, InstructionsScript(r.Workspace), TimeoutQuick, instructionsStdoutMax, "instructions")
	if err != nil {
		return "", err
	}
	return ParseInstructions(out)
}

func (r *RemoteSite) MarkShareKeep(ctx context.Context, keep bool) error {
	out, done, err := r.quick(ctx, TimeoutQuick, MarkShareKeepScript(r.Outbox, keep), "mark_share_keep")
	if err != nil {
		return err
	}
	defer done()
	return parseOK(out)
}

func (r *RemoteSite) InboxWrite(ctx context.Context, storedName string, data []byte, maxBytes uint64, maxFiles int) error {
	return r.inboxWriteWith(ctx, storedName, data, maxBytes, maxFiles, "")
}

func (r *RemoteSite) inboxWriteWith(ctx context.Context, storedName string, data []byte, maxBytes uint64, maxFiles int, race string) error {
	if !r.Conn.IsConnected() {
		return ErrInboxUnavailable
	}
	permit, err := AcquireSlot(ctx, r.Host, TimeoutUpload)
	if err != nil {
		return ErrInboxUnavailable
	}
	defer permit.Release()
	out, err := r.Conn.ExecStdin(ctx, InboxWriteScript(r.Workspace, storedName, len(data), maxBytes, maxFiles, race), data, TimeoutUpload)
	if err != nil {
		slog.Warn("inbox_write ssh failed", "host", r.Host, "error", err)
		return ErrInboxUnavailable
	}
	return ParseInboxWrite(lossy(out))
}

func (r *RemoteSite) InboxHas(ctx context.Context, names []string) ([]bool, error) {
	out, done, err := r.quick(ctx, TimeoutQuick, InboxHasScript(r.Workspace, names), "inbox_has")
	if err != nil {
		return nil, err
	}
	defer done()
	return ParseInboxHas(out, len(names))
}

func (r *RemoteSite) OutboxList(ctx context.Context, now uint64) ([]OutboxEntry, error) {
	if !r.Conn.IsConnected() {
		return nil, ErrUnavailable
	}
	permit, err := AcquireSlot(ctx, r.Host, TimeoutQuick)
	if err != nil {
		return nil, err
	}
	defer permit.Release()
	out, err := execBytes(ctx, r.Conn, r.Host, OutboxListScript(r.Outbox), TimeoutQuick, outboxListStdoutMax, "outbox_list")
	if err != nil {
		return nil, err
	}
	return ParseOutboxList(out, now)
}

func shareNameRefused(name string) bool {
	return name == "" || strings.Contains(name, "/") || hasControl(name) || outbox.WithheldName(name)
}

type RemoteFile struct {
	Len      uint64
	Head     []byte
	Body     io.Reader
	Fence    ports.HostFence
	closer   io.Closer
	permit   *Permit
	download *Permit
}

func (f *RemoteFile) Close() error {
	if f == nil {
		return nil
	}
	f.download.Release()
	f.permit.Release()
	if f.closer != nil {
		return f.closer.Close()
	}
	return nil
}

var ErrSuperseded = errors.New("host authority superseded; the share site must be re-resolved")

type fencedBody struct {
	conn *FencedConn
	r    io.Reader
	err  error
}

func (b *fencedBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if b.conn == nil || b.conn.Auth == nil {
		b.err = ErrSuperseded
		return 0, b.err
	}
	var n int
	var rerr error
	ran, err := b.conn.Auth.RunIfCurrent(context.Background(), b.conn.Fence, func(context.Context) error {
		n, rerr = b.r.Read(p)
		return nil
	})
	switch {
	case err != nil:
		b.err = err
		return 0, err
	case !ran:
		b.err = ErrSuperseded
		return 0, b.err
	}
	if rerr != nil && rerr != io.EOF {
		b.err = rerr
	}
	return n, rerr
}

func readStreamLine(br *bufio.Reader) []byte {
	line := []byte{}
	for {
		b, err := br.ReadByte()
		if err != nil {
			return line
		}
		line = append(line, b)
		if b == '\n' {
			return line
		}
	}
}

func (r *RemoteSite) OutboxStream(ctx context.Context, name string, max uint64) (*RemoteFile, error) {
	if !r.Conn.IsConnected() {
		return nil, ErrFileUnavailable
	}
	if shareNameRefused(name) {
		return nil, ErrFileNotFound
	}
	download, ok := HostDownloadSlot(r.Host).TryAcquire()
	if !ok {
		return nil, ErrFileBusy
	}
	permit, ok := HostSlot(r.Host).TryAcquire()
	if !ok {
		download.Release()
		return nil, ErrFileBusy
	}
	fail := func(rc io.Closer, err error) (*RemoteFile, error) {
		permit.Release()
		download.Release()
		if rc != nil {
			rc.Close()
		}
		return nil, err
	}
	rc, err := r.Conn.Stream(ctx, OutboxStreamScript(r.Outbox, name, max), []byte{})
	if err != nil {
		return fail(nil, ErrFileUnavailable)
	}
	br := bufio.NewReader(rc)
	type headRes struct{ line []byte }
	hc := make(chan headRes, 1)
	go func() {
		defer gosafe.Recover("admin.RemoteSite.OutboxStream")
		line := readStreamLine(br)
		if bytes.HasPrefix(line, []byte(RFSVersionTag)) {
			line = readStreamLine(br)
		}
		if bytes.HasPrefix(line, []byte("ERR")) {
			line = append(line, readStreamLine(br)...)
		}
		hc <- headRes{line}
	}()
	timer := time.NewTimer(TimeoutStreamHead)
	defer timer.Stop()
	var line []byte
	select {
	case h := <-hc:
		line = h.line
	case <-timer.C:
		return fail(rc, ErrFileUnavailable)
	case <-ctx.Done():
		return fail(rc, ErrFileUnavailable)
	}
	ls, ok := utf8String(line)
	if !ok {
		return fail(rc, ErrFileUnavailable)
	}
	ls = trimUnicode(ls)
	if strings.HasPrefix(ls, "ERR") {
		switch {
		case strings.Contains(ls, "NOTFOUND"):
			return fail(rc, ErrFileNotFound)
		case strings.Contains(ls, "TOOLARGE"):
			return fail(rc, ErrFileTooLarge)
		}
		return fail(rc, ErrFileUnavailable)
	}
	rest, isFile := strings.CutPrefix(ls, "FILE")
	if !isFile {
		return fail(rc, ErrFileUnavailable)
	}
	n, ok := parseU64(trimUnicode(rest))
	if !ok {
		return fail(rc, ErrFileUnavailable)
	}
	if n > max {
		return fail(rc, ErrFileTooLarge)
	}
	head := make([]byte, min(n, 64))
	rd := make(chan error, 1)
	go func() {
		defer gosafe.Recover("admin.RemoteSite.OutboxStream")
		_, err := io.ReadFull(br, head)
		rd <- err
	}()
	timer.Reset(TimeoutStreamHead)
	select {
	case err := <-rd:
		if err != nil {
			return fail(rc, ErrFileUnavailable)
		}
	case <-timer.C:
		return fail(rc, ErrFileUnavailable)
	case <-ctx.Done():
		return fail(rc, ErrFileUnavailable)
	}
	if outbox.ContentIsWithheld(head) {
		return fail(rc, ErrFileNotFound)
	}
	if !r.Conn.IsCurrentNow() {
		return fail(rc, ErrFileUnavailable)
	}
	return &RemoteFile{Len: n, Head: head, Body: &fencedBody{conn: r.Conn, r: br}, Fence: r.Conn.Fence, closer: rc, permit: permit, download: download}, nil
}

func (r *RemoteSite) OutboxRead(ctx context.Context, name string, max uint64) (ReadWithStat, error) {
	if !r.Conn.IsConnected() {
		return ReadWithStat{}, ErrFileUnavailable
	}
	permit, err := AcquireSlot(ctx, r.Host, TimeoutQuick)
	if err != nil {
		return ReadWithStat{}, ErrFileUnavailable
	}
	defer permit.Release()
	if shareNameRefused(name) {
		return ReadWithStat{}, ErrFileNotFound
	}
	limit := max + 4096
	if limit < max {
		limit = ^uint64(0)
	}
	out, err := execBytes(ctx, r.Conn, r.Host, OutboxReadScript(r.Outbox, name, max), TimeoutQuick, limit, "outbox_read")
	if err != nil {
		return ReadWithStat{}, ErrFileUnavailable
	}
	return ParseOutboxRead(out, name)
}

func (r *RemoteSite) PhotoStats(ctx context.Context, rels [][]string) ([]*PhotoStat, error) {
	out, done, err := r.quick(ctx, TimeoutQuick, PhotoStatsScript(r.Workspace, rels), "photo_stats")
	if err != nil {
		return nil, err
	}
	defer done()
	return ParsePhotoStats(out, len(rels))
}

func satAddU(a, b uint64) uint64 {
	if a+b < a {
		return ^uint64(0)
	}
	return a + b
}

func (r *RemoteSite) PhotoFetch(ctx context.Context, rels [][]string, eachMax, totalMax uint64) ([]PhotoResult, error) {
	if !r.Conn.IsConnected() {
		return nil, ErrUnavailable
	}
	permit, err := AcquireSlot(ctx, r.Host, TimeoutMaintain)
	if err != nil {
		return nil, err
	}
	defer permit.Release()
	per := uint64(64*1024) * uint64(len(rels))
	if len(rels) != 0 && per/uint64(len(rels)) != 64*1024 {
		per = ^uint64(0)
	}
	limit := satAddU(satAddU(totalMax, per), 4096)
	out, err := execBytes(ctx, r.Conn, r.Host, PhotoFetchScript(r.Workspace, rels, eachMax, totalMax), TimeoutMaintain, limit, "photo_fetch")
	if err != nil {
		return nil, err
	}
	return ParsePhotoFetch(out, rels, eachMax, totalMax)
}

func (r *RemoteSite) Measure(ctx context.Context) (core.Measured, error) {
	return r.measureWith(ctx, "")
}

func (r *RemoteSite) measureWith(ctx context.Context, race string) (core.Measured, error) {
	out, done, err := r.quick(ctx, TimeoutMaintain, MeasureScriptAt(r.Workspace, r.Outbox, race), "measure")
	if err != nil {
		return core.Measured{}, err
	}
	defer done()
	return ParseMeasure(out)
}

func (r *RemoteSite) PruneOutbox(ctx context.Context, keepDays, capBytes uint64, capFiles int) (uint64, error) {
	out, done, err := r.quick(ctx, TimeoutMaintain, PruneOutboxScript(r.Outbox, keepDays, capBytes, capFiles), "prune_outbox")
	if err != nil {
		return 0, err
	}
	defer done()
	return ParsePruneOutbox(out)
}

func PreflightConnected(conn *FencedConn) error {
	if conn.IsConnected() {
		return nil
	}
	return ErrPreflightUnreachable
}

func PreflightRestricted(ctx context.Context, conn *FencedConn, minClaude string) error {
	if err := PreflightConnected(conn); err != nil {
		return err
	}
	permit, err := AcquireSlot(ctx, conn.Name(), TimeoutQuick)
	if err != nil {
		return ErrPreflightUnreachable
	}
	defer permit.Release()
	ver, err := conn.ExecPathTimeout(ctx, "claude --version 2>/dev/null || printf NOCLAUDE", TimeoutQuick)
	if err != nil {
		slog.Warn("preflight: claude --version ssh failed", "host", conn.Name(), "error", err)
		return ErrPreflightUnreachable
	}
	found, why := classifyClaudeVersion(utf8lossy.String(ver))
	if found == "" || !VersionAtLeast(found, minClaude) {
		return &ClaudeTooOldError{Found: found, Why: why}
	}
	managed, err := conn.ExecTimeout(ctx, ManagedSettingsScript(), TimeoutQuick)
	if err != nil {
		slog.Warn("preflight: managed settings check ssh failed", "host", conn.Name(), "error", err)
		return ErrPreflightUnreachable
	}
	m := utf8lossy.String(managed)
	err = classifyManaged(m)
	if err == ErrManagedUnknown {
		slog.Warn("preflight: managed settings answer missing or unreadable; refusing", "host", conn.Name(), "bytes", len(m))
	}
	return err
}
