package portstest

import (
	"context"
	"errors"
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
}

func NewFakeLocalFS(log *CallLog) *FakeLocalFS {
	return &FakeLocalFS{log: log, nodes: make(map[string]*fsNode)}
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
	_, _ = f.mkdirAll(path)
}

func (f *FakeLocalFS) Seed(path string, data []byte, mode fs.FileMode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dir, err := f.mkdirAll(filepath.Dir(path))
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

func (f *FakeLocalFS) create(path string, n *fsNode) error {
	parent, err := f.mkdirAll(filepath.Dir(path))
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

func (f *FakeLocalFS) mkdirAll(p string) (string, error) {
	root, parts := splitFSPath(p)
	cur := root
	for _, part := range parts {
		next := filepath.Join(cur, part)
		key, n, err := f.resolve("mkdir", next, true)
		if err != nil {
			return "", err
		}
		if n == nil {
			f.nodes[key] = &fsNode{dir: true, mode: fs.ModeDir | 0o755}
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
