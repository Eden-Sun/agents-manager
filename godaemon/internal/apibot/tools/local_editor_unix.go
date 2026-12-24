//go:build unix

package tools

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

type localEditor struct {
	root string
	dir  *os.File
}

func newLocalEditor(root string) (*localEditor, error) {
	abs, err := filepath.Abs(root)
	if err != nil || root == "" {
		return nil, errors.New("invalid worktree")
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, errors.New("invalid worktree")
	}
	dir, err := os.Open(real)
	if err != nil {
		return nil, errors.New("worktree cannot be opened")
	}
	st, err := dir.Stat()
	if err != nil {
		dir.Close()
		return nil, errors.New("worktree metadata failed")
	}
	if !st.IsDir() {
		dir.Close()
		return nil, errors.New("worktree is not a directory")
	}
	return &localEditor{root: real, dir: dir}, nil
}

func (e *localEditor) close() error { return e.dir.Close() }

func (e *localEditor) parts(path string) ([]string, error) {
	rel := path
	if strings.HasPrefix(path, "/") {
		given := components(path)
		switch {
		case hasPrefixParts(given, components(e.root)):
			rel = strings.Join(given[len(components(e.root)):], "/")
		case len(given) > 0 && given[0] == workspaceAlias:
			rel = strings.Join(given[1:], "/")
		default:
			return nil, errors.New("path outside worktree")
		}
	}
	parts := components(rel)
	for _, p := range parts {
		if p == ".." {
			return nil, errors.New("invalid path traversal")
		}
		if !utf8.ValidString(p) || strings.ContainsRune(p, 0) {
			return nil, errors.New("invalid path")
		}
	}
	return parts, nil
}

func within(root, path string) bool {
	return path == root || strings.HasPrefix(path, strings.TrimRight(root, "/")+"/")
}

func (e *localEditor) open(path string, create, write bool) (*os.File, error) {
	parts, err := e.parts(path)
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		if write {
			return nil, errors.New("file path required")
		}
		fd, err := unix.FcntlInt(e.dir.Fd(), unix.F_DUPFD_CLOEXEC, 3)
		if err != nil {
			return nil, errors.New("worktree fd unavailable")
		}
		return os.NewFile(uintptr(fd), e.root), nil
	}
	candidate := filepath.Join(append([]string{e.root}, parts...)...)
	target := candidate
	if create {
		target = filepath.Dir(candidate)
	}
	checked, err := filepath.EvalSymlinks(target)
	if err != nil {
		return nil, errors.New("path cannot be resolved")
	}
	if !within(e.root, checked) {
		return nil, errors.New("symlink escape denied")
	}
	fd, err := unix.FcntlInt(e.dir.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, errors.New("worktree fd unavailable")
	}
	for i, part := range parts {
		flags := unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
		switch {
		case i+1 != len(parts):
			flags |= unix.O_RDONLY | unix.O_DIRECTORY
		case create:
			flags |= unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL
		case write:
			flags |= unix.O_RDWR
		default:
			flags |= unix.O_RDONLY
		}
		next, err := unix.Openat(fd, part, flags, 0o600)
		unix.Close(fd)
		if err != nil {
			return nil, errors.New("path open refused")
		}
		fd = next
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, errors.New("file metadata unavailable")
	}
	kind := st.Mode & unix.S_IFMT
	regular, directory := kind == unix.S_IFREG, kind == unix.S_IFDIR
	if (!regular && (write || !directory)) || (write && st.Nlink != 1) {
		unix.Close(fd)
		return nil, errors.New("only single-link regular files are editable")
	}
	if st.Size > maxFile {
		unix.Close(fd)
		return nil, errors.New("file size limit exceeded")
	}
	return os.NewFile(uintptr(fd), candidate), nil
}

type fileSnapshot struct {
	dev   uint64
	ino   uint64
	nlink uint64
	mode  uint32
	uid   uint32
	gid   uint32
	size  int64
	mtime time.Time
}

func snapshotOfFile(f *os.File) (fileSnapshot, bool) {
	info, err := f.Stat()
	if err != nil {
		return fileSnapshot{}, false
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return fileSnapshot{}, false
	}
	return fileSnapshot{dev: uint64(st.Dev), ino: uint64(st.Ino), nlink: uint64(st.Nlink), mode: uint32(st.Mode), uid: uint32(st.Uid), gid: uint32(st.Gid), size: info.Size(), mtime: info.ModTime()}, true
}

var tempSeq atomic.Uint64

var beforeAtomicReplace = func() {}

func (e *localEditor) openParent(parts []string) (*os.File, error) {
	fd, err := unix.FcntlInt(e.dir.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, errors.New("worktree fd unavailable")
	}
	for _, part := range parts[:len(parts)-1] {
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		unix.Close(fd)
		if err != nil {
			return nil, errors.New("path open refused")
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), filepath.Join(append([]string{e.root}, parts[:len(parts)-1]...)...)), nil
}

func writeTemp(parent *os.File, base, data string) (string, error) {
	pfd := int(parent.Fd())
	for range 100 {
		tmp := fmt.Sprintf(".%s.am-tmp.%d.%d", base, unix.Getpid(), tempSeq.Add(1))
		fd, err := unix.Openat(pfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if err != nil {
			return "", errors.New("file write failed")
		}
		raw := []byte(data)
		for len(raw) > 0 {
			n, werr := unix.Write(fd, raw)
			if werr == unix.EINTR {
				continue
			}
			if werr != nil || n <= 0 {
				unix.Close(fd)
				unix.Unlinkat(pfd, tmp, 0)
				return "", errors.New("file write failed")
			}
			raw = raw[n:]
		}
		if err := unix.Fsync(fd); err != nil {
			unix.Close(fd)
			unix.Unlinkat(pfd, tmp, 0)
			return "", errors.New("file write failed")
		}
		if err := unix.Close(fd); err != nil {
			unix.Unlinkat(pfd, tmp, 0)
			return "", errors.New("file write failed")
		}
		return tmp, nil
	}
	return "", errors.New("file write failed")
}

func (e *localEditor) replaceFile(path, data string, orig fileSnapshot) error {
	parts, err := e.parts(path)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return errors.New("file path required")
	}
	parent, err := e.openParent(parts)
	if err != nil {
		return err
	}
	defer parent.Close()
	pfd := int(parent.Fd())
	base := parts[len(parts)-1]
	beforeAtomicReplace()
	tmp, err := writeTemp(parent, base, data)
	if err != nil {
		return err
	}
	fail := func(msg string) error {
		unix.Unlinkat(pfd, tmp, 0)
		return errors.New(msg)
	}
	tfd, err := unix.Openat(pfd, tmp, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return fail("file write failed")
	}
	if err := unix.Fchmod(tfd, orig.mode&0o7777); err != nil {
		unix.Close(tfd)
		return fail("file write failed")
	}
	if err := unix.Fchown(tfd, int(orig.uid), int(orig.gid)); err != nil && orig.uid != uint32(unix.Geteuid()) {
		unix.Close(tfd)
		return fail("file write failed")
	}
	unix.Close(tfd)
	vfd, err := unix.Openat(pfd, base, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return fail("file changed during edit")
	}
	verify := os.NewFile(uintptr(vfd), base)
	now, ok := snapshotOfFile(verify)
	verify.Close()
	if !ok || now != orig || now.mode&unix.S_IFMT != unix.S_IFREG || now.nlink != 1 {
		return fail("file changed during edit")
	}
	if err := unix.Renameat(pfd, tmp, pfd, base); err != nil {
		return fail("file write failed")
	}
	_ = unix.Fsync(pfd)
	return nil
}

func (e *localEditor) createFile(path, content string) (string, error) {
	parts, err := e.parts(path)
	if err != nil {
		return "", err
	}
	if len(parts) == 0 {
		return "", errors.New("file path required")
	}
	candidate := filepath.Join(append([]string{e.root}, parts...)...)
	checked, err := filepath.EvalSymlinks(filepath.Dir(candidate))
	if err != nil {
		return "", errors.New("path cannot be resolved")
	}
	if !within(e.root, checked) {
		return "", errors.New("symlink escape denied")
	}
	parent, err := e.openParent(parts)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	pfd := int(parent.Fd())
	base := parts[len(parts)-1]
	tmp, err := writeTemp(parent, base, content)
	if err != nil {
		return "", err
	}
	if err := unix.Linkat(pfd, tmp, pfd, base, 0); err != nil {
		unix.Unlinkat(pfd, tmp, 0)
		if errors.Is(err, unix.EEXIST) {
			return "", errors.New("path open refused")
		}
		return "", errors.New("file write failed")
	}
	unix.Unlinkat(pfd, tmp, 0)
	_ = unix.Fsync(pfd)
	return "created", nil
}

func (e *localEditor) execute(in map[string]any) (string, error) {
	command, ok := in["command"].(string)
	if !ok {
		return "", errors.New("missing editor command")
	}
	path, ok := in["path"].(string)
	if !ok {
		return "", errors.New("missing path")
	}
	field := func(key string) (string, error) {
		v, ok := in[key].(string)
		if !ok {
			return "", errors.New("missing " + key)
		}
		return v, nil
	}
	switch command {
	case "view", "create", "str_replace", "insert":
	default:
		return "", errors.New("unsupported editor command")
	}
	var content string
	create := command == "create"
	if create {
		text, err := field("file_text")
		if err != nil {
			return "", err
		}
		if len(text) > maxFile {
			return "", errors.New("file size limit exceeded")
		}
		content = text
	}
	if create {
		return e.createFile(path, content)
	}
	file, err := e.open(path, create, command != "view")
	if err != nil {
		return "", err
	}
	defer file.Close()
	_, hasRange := in["view_range"]
	if command == "view" {
		st, err := file.Stat()
		if err != nil {
			return "", errors.New("metadata unavailable")
		}
		if st.IsDir() {
			if hasRange {
				return "", errors.New("view_range requires a file")
			}
			return listLocalDir(file)
		}
	}
	before, ok := snapshotOfFile(file)
	if !ok {
		return "", errors.New("file read failed or not UTF-8")
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxFile+1))
	if err != nil || !utf8.Valid(raw) {
		return "", errors.New("file read failed or not UTF-8")
	}
	if len(raw) > maxFile {
		return "", errors.New("file size limit exceeded")
	}
	after, ok := snapshotOfFile(file)
	if !ok {
		return "", errors.New("file read failed or not UTF-8")
	}
	if before != after {
		return "", errors.New("file changed during edit")
	}
	text := string(raw)
	if command == "view" {
		return renderView(text, in["view_range"], hasRange)
	}
	var updated string
	if command == "str_replace" {
		oldStr, err := field("old_str")
		if err != nil {
			return "", err
		}
		newStr, err := field("new_str")
		if err != nil {
			return "", err
		}
		if updated, err = applyStrReplace(text, oldStr, newStr); err != nil {
			return "", err
		}
	} else {
		line, ok := jsonUint(in["insert_line"])
		if !ok {
			return "", errors.New("invalid insert_line")
		}
		newStr, err := field("new_str")
		if err != nil {
			return "", err
		}
		if updated, err = applyInsert(text, line, newStr); err != nil {
			return "", err
		}
	}
	if len(updated) > maxFile {
		return "", errors.New("file size limit exceeded")
	}
	if err := e.replaceFile(path, updated, after); err != nil {
		return "", err
	}
	return "updated", nil
}

const listBatch = 256

var readDirBatch = func(f *os.File, n int) ([]string, error) { return f.Readdirnames(n) }

func listLocalDir(dir *os.File) (string, error) {
	fd, err := unix.Openat(int(dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", errors.New("directory fd unavailable")
	}
	listing := os.NewFile(uintptr(fd), dir.Name())
	defer listing.Close()
	var names []string
	total := 0
	for {
		batch, err := readDirBatch(listing, listBatch)
		for _, name := range batch {
			name = lossyUTF8([]byte(name))
			total += len(name) + 1
			if total > maxOutput {
				return "", errors.New("directory output limit exceeded")
			}
			names = append(names, name)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", errors.New("directory could not be read")
		}
	}
	sort.Strings(names)
	return strings.Join(names, "\n"), nil
}
