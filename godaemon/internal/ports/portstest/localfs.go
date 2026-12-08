package portstest

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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

func cleanOrEmpty(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func (f *FakeLocalFS) Mkdir(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mkdirAll(filepath.Clean(path))
}

func (f *FakeLocalFS) Seed(path string, data []byte, mode fs.FileMode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := filepath.Clean(path)
	f.mkdirAll(filepath.Dir(p))
	f.nodes[p] = &fsNode{data: append([]byte(nil), data...), mode: mode.Perm()}
}

func (f *FakeLocalFS) Symlink(target, link string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := filepath.Clean(link)
	if err := f.parentDir(l); err != nil {
		return err
	}
	if _, ok := f.nodes[l]; ok {
		return &fs.PathError{Op: "symlink", Path: l, Err: fs.ErrExist}
	}
	f.nodes[l] = &fsNode{isLink: true, link: target, mode: fs.ModeSymlink | 0o777}
	return nil
}

func (f *FakeLocalFS) Paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.nodes))
	for p := range f.nodes {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

func (f *FakeLocalFS) mkdirAll(p string) {
	if isFSRoot(p) {
		return
	}
	f.mkdirAll(filepath.Dir(p))
	if n, ok := f.nodes[p]; !ok || !n.dir {
		f.nodes[p] = &fsNode{dir: true, mode: fs.ModeDir | 0o755}
	}
}

func isFSRoot(p string) bool {
	return p == "." || filepath.Dir(p) == p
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

func (f *FakeLocalFS) parentDir(p string) error {
	parent := filepath.Dir(p)
	if isFSRoot(parent) {
		return nil
	}
	n, ok := f.nodes[parent]
	if !ok {
		return &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	if !n.dir {
		return &fs.PathError{Op: "open", Path: p, Err: errNotDir}
	}
	return nil
}

var errNotDir = errors.New("not a directory")

func (f *FakeLocalFS) resolve(op, p string) (*fsNode, string, error) {
	cur := p
	for range maxSymlinkHops {
		n, ok := f.nodes[cur]
		if !ok {
			return nil, cur, &fs.PathError{Op: op, Path: p, Err: fs.ErrNotExist}
		}
		if !n.isLink {
			return n, cur, nil
		}
		next := n.link
		if !filepath.IsAbs(next) {
			next = filepath.Join(filepath.Dir(cur), next)
		}
		cur = filepath.Clean(next)
	}
	return nil, cur, &fs.PathError{Op: op, Path: p, Err: errors.New("too many levels of symbolic links")}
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
	n, _, err := f.resolve("open", p)
	if err != nil {
		return nil, err
	}
	if n.dir {
		return nil, &fs.PathError{Op: "read", Path: p, Err: errors.New("is a directory")}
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
	n, real, err := f.resolve("open", p)
	if err != nil {
		return nil, err
	}
	if !n.dir {
		return nil, &fs.PathError{Op: "readdirent", Path: p, Err: errNotDir}
	}
	var out []fs.DirEntry
	for child, cn := range f.nodes {
		if filepath.Dir(child) != real || child == real {
			continue
		}
		info := fakeInfo{name: filepath.Base(child), mode: cn.mode}
		out = append(out, fs.FileInfoToDirEntry(info))
	}
	slices.SortFunc(out, func(a, b fs.DirEntry) int {
		switch {
		case a.Name() < b.Name():
			return -1
		case a.Name() > b.Name():
			return 1
		}
		return 0
	})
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
	var n *fsNode
	var err error
	if follow {
		n, _, err = f.resolve(op, p)
	} else {
		var ok bool
		n, ok = f.nodes[p]
		if !ok {
			err = &fs.PathError{Op: op, Path: p, Err: fs.ErrNotExist}
		}
	}
	if err != nil {
		return nil, err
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
	n, ok := f.nodes[p]
	if !ok {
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
	n, _, err := f.resolve("chmod", p)
	if err != nil {
		return err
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
	src, ok := f.nodes[o]
	if !ok {
		return &os.LinkError{Op: "rename", Old: o, New: nw, Err: fs.ErrNotExist}
	}
	if err := f.parentDir(nw); err != nil {
		return &os.LinkError{Op: "rename", Old: o, New: nw, Err: fs.ErrNotExist}
	}
	if dst, ok := f.nodes[nw]; ok && dst.dir && !src.dir {
		return &os.LinkError{Op: "rename", Old: o, New: nw, Err: errors.New("is a directory")}
	}
	f.move(o, nw)
	return nil
}

func (f *FakeLocalFS) move(o, nw string) {
	prefix := o + string(filepath.Separator)
	var moved []string
	for p := range f.nodes {
		if p == o || len(p) > len(prefix) && p[:len(prefix)] == prefix {
			moved = append(moved, p)
		}
	}
	for _, p := range moved {
		dst := nw + p[len(o):]
		f.nodes[dst] = f.nodes[p]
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
	if err := f.parentDir(p); err != nil {
		return err
	}
	if n, ok := f.nodes[p]; ok && n.dir {
		return &fs.PathError{Op: "rename", Path: p, Err: errors.New("is a directory")}
	}
	f.nodes[p] = &fsNode{data: append([]byte(nil), data...), mode: mode.Perm()}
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
	n, ok := f.nodes[p]
	if !ok {
		return &fs.PathError{Op: "remove", Path: p, Err: fs.ErrNotExist}
	}
	if n.dir {
		prefix := p + string(filepath.Separator)
		for child := range f.nodes {
			if len(child) > len(prefix) && child[:len(prefix)] == prefix {
				return &fs.PathError{Op: "remove", Path: p, Err: errors.New("directory not empty")}
			}
		}
	}
	delete(f.nodes, p)
	return nil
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
