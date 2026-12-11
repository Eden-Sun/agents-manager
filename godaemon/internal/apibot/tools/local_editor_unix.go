//go:build unix

package tools

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
	if create {
		if _, err := file.WriteString(content); err != nil {
			return "", errors.New("file write failed")
		}
		if err := file.Sync(); err != nil {
			return "", errors.New("file write failed")
		}
		return "created", nil
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxFile+1))
	if err != nil || !utf8.Valid(raw) {
		return "", errors.New("file read failed or not UTF-8")
	}
	if len(raw) > maxFile {
		return "", errors.New("file size limit exceeded")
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
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", errors.New("file write failed")
	}
	if _, err := file.WriteString(updated); err != nil {
		return "", errors.New("file write failed")
	}
	if err := file.Truncate(int64(len(updated))); err != nil {
		return "", errors.New("file write failed")
	}
	if err := file.Sync(); err != nil {
		return "", errors.New("file write failed")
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
