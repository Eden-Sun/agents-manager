package portstest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const maxSymlinkHops = 16

type fsNode struct {
	data   []byte
	mode   fs.FileMode
	dir    bool
	link   string
	isLink bool
	fifo   bool
	stat   ports.FileStat
	links  int
}

type fsFault struct {
	op   string
	path string
	err  error
}

type FakeLocalFS struct {
	mu    sync.Mutex
	log   *CallLog
	nodes map[string]*fsNode
	err   error
	fault []fsFault
	seq   uint64
	hooks map[string]func()
	locks map[string]chan struct{}
}

func NewFakeLocalFS(log *CallLog) *FakeLocalFS {
	return &FakeLocalFS{log: log, nodes: make(map[string]*fsNode), hooks: make(map[string]func()), locks: make(map[string]chan struct{})}
}

func (f *FakeLocalFS) PortMode() ports.Mode { return ports.ModeReplay }

func (f *FakeLocalFS) SetErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func (f *FakeLocalFS) Fail(op, path string, err error) {
	f.mu.Lock()
	f.fault = append(f.fault, fsFault{op: op, path: cleanOrEmpty(path), err: err})
	f.mu.Unlock()
}

func (f *FakeLocalFS) Mkdir(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, _ = f.mkdirAll(path, 0o755)
}

func (f *FakeLocalFS) MkdirAll(ctx context.Context, path string, perm fs.FileMode) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := filepath.Clean(path)
	f.record("mkdir_all", p)
	if err := f.check("mkdir_all", p); err != nil {
		return err
	}
	_, err := f.mkdirAll(p, perm.Perm())
	return err
}

func (f *FakeLocalFS) Seed(path string, data []byte, mode fs.FileMode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dir, err := f.mkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		panic(err)
	}
	f.nodes[filepath.Join(dir, filepath.Base(path))] = &fsNode{data: append([]byte(nil), data...), mode: mode.Perm()}
}

func (f *FakeLocalFS) Symlink(target, link string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.create(link, &fsNode{isLink: true, link: target, mode: fs.ModeSymlink | 0o777})
}

func (f *FakeLocalFS) Mkfifo(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.create(path, &fsNode{fifo: true, mode: fs.ModeNamedPipe | 0o600})
}

func (f *FakeLocalFS) tick() ports.FileTime {
	f.seq++
	return ports.FileTime{Sec: 1_700_000_000, Nsec: int64(f.seq)}
}

func (f *FakeLocalFS) statOf(n *fsNode) ports.FileStat {
	if !n.stat.Instance.Known {
		now := f.tick()
		n.stat = ports.FileStat{Instance: ports.FileInstance{Known: true, Dev: 1, Ino: f.seq}, Mtime: now, Ctime: now}
	}
	out := n.stat
	out.Len = int64(len(n.data))
	out.Mode = n.mode.Perm()
	return out
}

func (f *FakeLocalFS) changed(n *fsNode, content bool) {
	f.statOf(n)
	n.stat.Ctime = f.tick()
	if content {
		n.stat.Mtime = n.stat.Ctime
	}
}

func (f *FakeLocalFS) mustNode(path string) *fsNode {
	_, n, err := f.resolve("seed", filepath.Clean(path), true)
	if err != nil || n == nil {
		panic("portstest: no such fake file: " + path)
	}
	return n
}

func (f *FakeLocalFS) SetData(path string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.mustNode(path)
	n.data = append([]byte(nil), data...)
	f.changed(n, true)
}

func (f *FakeLocalFS) SetIdentity(path string, instance ports.FileInstance, mtime, ctime ports.FileTime) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.mustNode(path)
	n.stat = ports.FileStat{Instance: instance, Mtime: mtime, Ctime: ctime}
}

func (f *FakeLocalFS) SetLinks(path string, links int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mustNode(path).links = links
}

func (f *FakeLocalFS) AfterRead(path string, hook func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hooks[filepath.Clean(path)] = hook
}

func (f *FakeLocalFS) OpenRegular(ctx context.Context, path string) (ports.FileHandle, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := filepath.Clean(path)
	f.record("open_regular", p)
	if err := f.check("open_regular", p); err != nil {
		return nil, err
	}
	refuse := func(why string, kind error) (ports.FileHandle, error) {
		return nil, &fs.PathError{Op: "open", Path: path, Err: fmt.Errorf("%s: %w", why, kind)}
	}
	parts := strings.Split(path, string(filepath.Separator))
	for i, part := range slices.Backward(parts) {
		if part != "projects" && part != "sessions" {
			continue
		}
		if !filepath.IsAbs(path) || slices.Contains(parts[i+1:], "..") {
			return refuse("unsafe transcript path", fs.ErrInvalid)
		}
		root := string(filepath.Separator) + filepath.Join(parts[:i+1]...)
		_, rn, err := f.resolve("lstat", root, false)
		if err != nil {
			return nil, err
		}
		if rn == nil {
			return nil, &fs.PathError{Op: "lstat", Path: root, Err: fs.ErrNotExist}
		}
		if !rn.dir {
			return refuse("transcript root is not a real directory", fs.ErrInvalid)
		}
		cur, _, err := f.resolve("open", root, true)
		if err != nil {
			return nil, err
		}
		for _, below := range parts[i+1:] {
			cur = filepath.Join(cur, below)
			if n := f.nodes[cur]; n != nil && n.isLink {
				return refuse("symbolic link below transcript root", fs.ErrInvalid)
			}
		}
		break
	}
	_, n, err := f.resolve("open", p, false)
	if err != nil {
		return nil, err
	}
	switch {
	case n == nil:
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	case n.dir || n.fifo || n.isLink:
		return refuse("not a regular file", fs.ErrInvalid)
	case n.links > 1:
		return refuse("file has more than one hard link", fs.ErrPermission)
	}
	return &fakeHandle{fs: f, node: n, path: p}, nil
}

func (f *FakeLocalFS) OpenFollow(ctx context.Context, path string) (ports.FileHandle, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := filepath.Clean(path)
	f.record("open_follow", p)
	if err := f.check("open_follow", p); err != nil {
		return nil, err
	}
	_, n, err := f.resolve("open", p, true)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	if n.dir || n.fifo {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fmt.Errorf("not a regular file: %w", fs.ErrInvalid)}
	}
	return &fakeHandle{fs: f, node: n, path: p}, nil
}

func (f *FakeLocalFS) StatIdentity(ctx context.Context, path string) (ports.FileStat, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.FileStat{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := filepath.Clean(path)
	f.record("stat_identity", p)
	if err := f.check("stat_identity", p); err != nil {
		return ports.FileStat{}, err
	}
	_, n, err := f.resolve("stat", p, true)
	if err != nil {
		return ports.FileStat{}, err
	}
	if n == nil {
		return ports.FileStat{}, &fs.PathError{Op: "stat", Path: p, Err: fs.ErrNotExist}
	}
	return f.statOf(n), nil
}

type fakeHandle struct {
	fs     *FakeLocalFS
	node   *fsNode
	path   string
	closed bool
}

func (h *fakeHandle) begin(ctx context.Context, op string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	h.fs.record(op, h.path)
	if h.closed {
		return &fs.PathError{Op: op, Path: h.path, Err: fs.ErrClosed}
	}
	return h.fs.check(op, h.path)
}

func (h *fakeHandle) ReadAt(ctx context.Context, offset int64, n int) ([]byte, error) {
	h.fs.mu.Lock()
	err := h.begin(ctx, "handle_read")
	if err == nil && (offset < 0 || n < 0) {
		err = &fs.PathError{Op: "read", Path: h.path, Err: fs.ErrInvalid}
	}
	var out []byte
	if err == nil {
		size := int64(len(h.node.data))
		start := min(offset, size)
		end := start + min(int64(n), size-start)
		out = append([]byte{}, h.node.data[start:end]...)
	}
	hook := h.fs.hooks[h.path]
	h.fs.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if hook != nil {
		hook()
	}
	return out, nil
}

func (h *fakeHandle) Stat(ctx context.Context) (ports.FileStat, error) {
	h.fs.mu.Lock()
	defer h.fs.mu.Unlock()
	if err := h.begin(ctx, "handle_stat"); err != nil {
		return ports.FileStat{}, err
	}
	return h.fs.statOf(h.node), nil
}

func (h *fakeHandle) Close() error {
	h.fs.mu.Lock()
	defer h.fs.mu.Unlock()
	h.closed = true
	return nil
}

func (f *FakeLocalFS) openAppend(op, path string) (*fakeHandle, error) {
	p := filepath.Clean(path)
	f.record(op, p)
	if err := f.check(op, p); err != nil {
		return nil, err
	}
	parent, pn, err := f.resolve("open", filepath.Dir(p), true)
	if err != nil {
		return nil, err
	}
	if pn == nil || !pn.dir {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	key := filepath.Join(parent, filepath.Base(p))
	n := f.nodes[key]
	if n == nil {
		n = &fsNode{mode: 0o600}
		f.nodes[key] = n
	}
	if n.dir || n.fifo || n.isLink {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fmt.Errorf("not a regular file: %w", fs.ErrInvalid)}
	}
	return &fakeHandle{fs: f, node: n, path: p}, nil
}

func (f *FakeLocalFS) OpenAppendPrivate(ctx context.Context, path string) (ports.AppendHandle, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	h, err := f.openAppend("open_append", path)
	if err != nil {
		return nil, err
	}
	return h, nil
}

type fakeLock struct {
	ch   chan struct{}
	once sync.Once
}

func (l *fakeLock) Close() error {
	l.once.Do(func() { <-l.ch })
	return nil
}

func (f *FakeLocalFS) LockExclusive(ctx context.Context, path string) (io.Closer, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	h, err := f.openAppend("lock_exclusive", path)
	var ch chan struct{}
	if err == nil {
		if ch = f.locks[h.path]; ch == nil {
			ch = make(chan struct{}, 1)
			f.locks[h.path] = ch
		}
	}
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case ch <- struct{}{}:
		return &fakeLock{ch: ch}, nil
	case <-ctx.Done():
		return nil, ctxErr(ctx)
	}
}

func (h *fakeHandle) Append(ctx context.Context, data []byte) error {
	h.fs.mu.Lock()
	defer h.fs.mu.Unlock()
	if err := h.begin(ctx, "handle_append"); err != nil {
		return err
	}
	h.node.data = append(h.node.data[:len(h.node.data):len(h.node.data)], data...)
	h.fs.changed(h.node, true)
	return nil
}

func (h *fakeHandle) Sync(ctx context.Context) error {
	h.fs.mu.Lock()
	defer h.fs.mu.Unlock()
	return h.begin(ctx, "handle_sync")
}

func (f *FakeLocalFS) create(path string, n *fsNode) error {
	parent, err := f.mkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		return err
	}
	key := filepath.Join(parent, filepath.Base(path))
	if _, ok := f.nodes[key]; ok {
		return &fs.PathError{Op: "create", Path: path, Err: fs.ErrExist}
	}
	f.nodes[key] = n
	return nil
}

func (f *FakeLocalFS) check(op, path string) error {
	if f.err != nil {
		return f.err
	}
	for _, ft := range f.fault {
		if ft.op == op && (ft.path == "" || ft.path == path) {
			return ft.err
		}
	}
	return nil
}

func (f *FakeLocalFS) record(op, path string) {
	f.log.Record("local_fs", op, map[string]any{"path": path})
}

func splitFSPath(p string) (string, []string) {
	clean := filepath.Clean(p)
	root := "."
	if filepath.IsAbs(clean) {
		root = string(filepath.Separator)
	}
	trimmed := strings.TrimPrefix(clean, string(filepath.Separator))
	if trimmed == "." || trimmed == "" {
		return root, nil
	}
	var parts []string
	for _, s := range strings.Split(trimmed, string(filepath.Separator)) {
		if s != "" && s != "." {
			parts = append(parts, s)
		}
	}
	return root, parts
}

func isFSRoot(p string) bool {
	return p == "." || filepath.Dir(p) == p
}

func (f *FakeLocalFS) resolve(op, p string, followFinal bool) (string, *fsNode, error) {
	cur, parts := splitFSPath(p)
	hops := 0
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		last := len(parts) == 0
		next := filepath.Join(cur, part)
		n, ok := f.nodes[next]
		if !ok {
			if last {
				return next, nil, nil
			}
			return "", nil, &fs.PathError{Op: op, Path: p, Err: fs.ErrNotExist}
		}
		if n.isLink && (!last || followFinal) {
			hops++
			if hops > maxSymlinkHops {
				return "", nil, &fs.PathError{Op: op, Path: p, Err: errors.New("too many levels of symbolic links")}
			}
			root, tail := splitFSPath(n.link)
			if filepath.IsAbs(n.link) {
				cur = root
			}
			parts = append(tail, parts...)
			continue
		}
		if !last && !n.dir {
			return "", nil, &fs.PathError{Op: op, Path: p, Err: errors.New("not a directory")}
		}
		cur = next
	}
	if isFSRoot(cur) {
		return cur, &fsNode{dir: true, mode: fs.ModeDir | 0o755}, nil
	}
	return cur, f.nodes[cur], nil
}

func (f *FakeLocalFS) mkdirAll(p string, perm fs.FileMode) (string, error) {
	root, parts := splitFSPath(p)
	cur := root
	for _, part := range parts {
		next := filepath.Join(cur, part)
		key, n, err := f.resolve("mkdir", next, true)
		if err != nil {
			return "", err
		}
		if n == nil {
			f.nodes[key] = &fsNode{dir: true, mode: fs.ModeDir | perm}
			cur = key
			continue
		}
		if !n.dir {
			return "", &fs.PathError{Op: "mkdir", Path: p, Err: errors.New("not a directory")}
		}
		cur = key
	}
	return cur, nil
}

func (f *FakeLocalFS) ReadFile(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := filepath.Clean(path)
	f.record("read_file", p)
	if err := f.check("read_file", p); err != nil {
		return nil, err
	}
	_, n, err := f.resolve("open", p, true)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	if n.dir {
		return nil, &fs.PathError{Op: "read", Path: p, Err: errors.New("is a directory")}
	}
	if n.fifo {
		return nil, &fs.PathError{Op: "read", Path: p, Err: errors.New("not a regular file")}
	}
	raw := n.data
	if maxBytes > 0 && int64(len(raw)) > maxBytes {
		raw = raw[:maxBytes]
	}
	return append([]byte(nil), raw...), nil
}

func (f *FakeLocalFS) ReadDir(ctx context.Context, path string) ([]fs.DirEntry, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := filepath.Clean(path)
	f.record("read_dir", p)
	if err := f.check("read_dir", p); err != nil {
		return nil, err
	}
	key, n, err := f.resolve("open", p, true)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	if !n.dir {
		return nil, &fs.PathError{Op: "readdirent", Path: p, Err: errors.New("not a directory")}
	}
	var out []fs.DirEntry
	for child, cn := range f.nodes {
		if filepath.Dir(child) != key || child == key {
			continue
		}
		out = append(out, fs.FileInfoToDirEntry(fakeInfo{name: filepath.Base(child), mode: cn.mode}))
	}
	slices.SortFunc(out, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return out, nil
}

func (f *FakeLocalFS) Stat(ctx context.Context, path string) (fs.FileInfo, error) {
	return f.info(ctx, "stat", path, true)
}

func (f *FakeLocalFS) Canonicalize(ctx context.Context, path string) (string, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("canonicalize", path)
	if err := f.check("canonicalize", path); err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		return "", &fs.PathError{Op: "canonicalize", Path: path, Err: fs.ErrInvalid}
	}
	real, n, err := f.resolve("canonicalize", filepath.Clean(path), true)
	if err != nil {
		return "", err
	}
	if n == nil {
		return "", &fs.PathError{Op: "canonicalize", Path: path, Err: fs.ErrNotExist}
	}
	return real, nil
}

func (f *FakeLocalFS) Lstat(ctx context.Context, path string) (fs.FileInfo, error) {
	return f.info(ctx, "lstat", path, false)
}

func (f *FakeLocalFS) info(ctx context.Context, op, path string, follow bool) (fs.FileInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := filepath.Clean(path)
	f.record(op, p)
	if err := f.check(op, p); err != nil {
		return nil, err
	}
	_, n, err := f.resolve(op, p, follow)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return nil, &fs.PathError{Op: op, Path: p, Err: fs.ErrNotExist}
	}
	return fakeInfo{name: filepath.Base(p), mode: n.mode, size: int64(len(n.data))}, nil
}

func (f *FakeLocalFS) Readlink(ctx context.Context, path string) (string, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := filepath.Clean(path)
	f.record("readlink", p)
	if err := f.check("readlink", p); err != nil {
		return "", err
	}
	_, n, err := f.resolve("readlink", p, false)
	if err != nil {
		return "", err
	}
	if n == nil {
		return "", &fs.PathError{Op: "readlink", Path: p, Err: fs.ErrNotExist}
	}
	if !n.isLink {
		return "", &fs.PathError{Op: "readlink", Path: p, Err: errors.New("invalid argument")}
	}
	return n.link, nil
}

func (f *FakeLocalFS) Chmod(ctx context.Context, path string, mode fs.FileMode) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := filepath.Clean(path)
	f.record("chmod", p)
	if err := f.check("chmod", p); err != nil {
		return err
	}
	_, n, err := f.resolve("chmod", p, true)
	if err != nil {
		return err
	}
	if n == nil {
		return &fs.PathError{Op: "chmod", Path: p, Err: fs.ErrNotExist}
	}
	n.mode = (n.mode &^ fs.ModePerm) | mode.Perm()
	f.changed(n, false)
	return nil
}

func (f *FakeLocalFS) Rename(ctx context.Context, oldPath, newPath string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	o, nw := filepath.Clean(oldPath), filepath.Clean(newPath)
	f.record("rename", o)
	if err := f.check("rename", o); err != nil {
		return err
	}
	oKey, src, err := f.resolve("rename", o, false)
	if err != nil {
		return &os.LinkError{Op: "rename", Old: o, New: nw, Err: errors.Unwrap(err)}
	}
	if src == nil {
		return &os.LinkError{Op: "rename", Old: o, New: nw, Err: fs.ErrNotExist}
	}
	nKey, dst, err := f.resolve("rename", nw, false)
	if err != nil {
		return &os.LinkError{Op: "rename", Old: o, New: nw, Err: errors.Unwrap(err)}
	}
	parent := filepath.Dir(nKey)
	if !isFSRoot(parent) {
		pn, ok := f.nodes[parent]
		if !ok || !pn.dir {
			return &os.LinkError{Op: "rename", Old: o, New: nw, Err: fs.ErrNotExist}
		}
	}
	if oKey == nKey {
		return nil
	}
	if dst != nil && dst.dir && !src.dir {
		return &os.LinkError{Op: "rename", Old: o, New: nw, Err: errors.New("is a directory")}
	}
	f.move(oKey, nKey)
	f.changed(src, false)
	return nil
}

func (f *FakeLocalFS) move(o, nw string) {
	prefix := o + string(filepath.Separator)
	var moved []string
	for p := range f.nodes {
		if p == o || strings.HasPrefix(p, prefix) {
			moved = append(moved, p)
		}
	}
	delete(f.nodes, nw)
	for _, p := range moved {
		f.nodes[nw+p[len(o):]] = f.nodes[p]
		delete(f.nodes, p)
	}
}

func (f *FakeLocalFS) WriteFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode) error {
	return f.WriteFileAtomicChecked(ctx, path, data, mode, nil)
}

func (f *FakeLocalFS) WriteFileAtomicChecked(ctx context.Context, path string, data []byte, mode fs.FileMode, beforeRename func() error) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := filepath.Clean(path)
	f.record("write_file_atomic", p)
	if err := f.check("write_file_atomic", p); err != nil {
		return err
	}
	parent, pn, perr := f.resolve("open", filepath.Dir(p), true)
	if perr != nil {
		return perr
	}
	if pn == nil || !pn.dir {
		return &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	key := filepath.Join(parent, filepath.Base(p))
	if n, ok := f.nodes[key]; ok && n.dir {
		return &fs.PathError{Op: "rename", Path: p, Err: errors.New("is a directory")}
	}
	if beforeRename != nil {
		f.mu.Unlock()
		err := beforeRename()
		f.mu.Lock()
		if err != nil {
			return err
		}
	}
	f.nodes[key] = &fsNode{data: append([]byte(nil), data...), mode: mode.Perm()}
	return nil
}

func (f *FakeLocalFS) Remove(ctx context.Context, path string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := filepath.Clean(path)
	f.record("remove", p)
	if err := f.check("remove", p); err != nil {
		return err
	}
	key, n, err := f.resolve("remove", p, false)
	if err != nil {
		return err
	}
	if n == nil {
		return &fs.PathError{Op: "remove", Path: p, Err: fs.ErrNotExist}
	}
	if n.dir {
		prefix := key + string(filepath.Separator)
		for child := range f.nodes {
			if strings.HasPrefix(child, prefix) {
				return &fs.PathError{Op: "remove", Path: p, Err: errors.New("directory not empty")}
			}
		}
	}
	delete(f.nodes, key)
	return nil
}

func cleanOrEmpty(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

type fakeInfo struct {
	name string
	mode fs.FileMode
	size int64
}

func (i fakeInfo) Name() string       { return i.name }
func (i fakeInfo) Size() int64        { return i.size }
func (i fakeInfo) Mode() fs.FileMode  { return i.mode }
func (i fakeInfo) ModTime() time.Time { return time.Time{} }
func (i fakeInfo) IsDir() bool        { return i.mode.IsDir() }
func (i fakeInfo) Sys() any           { return nil }
