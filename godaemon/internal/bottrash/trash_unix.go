//go:build unix

package bottrash

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
)

var errInvalidInput = errors.New("invalid input")

func invalid(msg string) error {
	return &fs.PathError{Op: "bots-trash", Path: msg, Err: errInvalidInput}
}

func OpenRoot(dataDir string) (*os.File, error) {
	return fsbound.OpenBoundDir(dataDir, []string{rootName}, nil)
}

func createRoot(dataDir string) (*os.File, error) {
	return fsbound.CreateBoundDirs(dataDir, []string{rootName})
}

func safeRelative(rel string) ([]string, bool) {
	if rel == "" || rel == "." || filepath.IsAbs(rel) {
		return nil, false
	}
	var out []string
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		switch part {
		case "":
			continue
		case ".", "..":
			return nil, false
		}
		out = append(out, part)
	}
	return out, len(out) > 0
}

func stripPrefix(dataDir, path string) (string, bool) {
	base := filepath.Clean(dataDir)
	if path == base {
		return "", true
	}
	prefix := base
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.CutPrefix(path, prefix)
}

func pathParent(dataDir, path string, create bool) (*os.File, string, error) {
	if rel, ok := stripPrefix(dataDir, path); ok {
		parts, ok := safeRelative(rel)
		if !ok {
			return nil, "", invalid("path has no safe entry name")
		}
		name, parent := parts[len(parts)-1], parts[:len(parts)-1]
		var dir *os.File
		var err error
		switch {
		case len(parent) == 0:
			dir, err = fsbound.OpenBoundDir(dataDir, nil, nil)
		case create:
			dir, err = fsbound.CreateBoundDirs(dataDir, parent)
		default:
			dir, err = fsbound.OpenBoundDir(dataDir, parent, nil)
		}
		if err != nil {
			return nil, "", err
		}
		return dir, name, nil
	}
	if !filepath.IsAbs(path) {
		return nil, "", invalid("path is outside data directory and not absolute")
	}
	parent, name := filepath.Dir(path), filepath.Base(path)
	if name == "." || name == ".." || name == string(filepath.Separator) {
		return nil, "", invalid("invalid file name")
	}
	if create {
		if fi, err := os.Stat(parent); err != nil || !fi.IsDir() {
			if err := os.MkdirAll(parent, 0o700); err != nil {
				return nil, "", err
			}
		}
	}
	dir, err := fsbound.OpenDir(parent)
	if err != nil {
		return nil, "", err
	}
	return dir, name, nil
}

func MoveIn(dataDir, botID, dir string) (string, bool, error) {
	return MoveInKind(dataDir, botID, "", dir)
}

func MoveInKind(dataDir, botID, kind, dir string) (string, bool, error) {
	parent, name, err := pathParent(dataDir, dir, false)
	if err != nil {
		if fsbound.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	defer parent.Close()
	exists, err := fsbound.EntryExistsIn(parent, name)
	if err != nil {
		return "", false, err
	}
	if !exists {
		return "", false, nil
	}
	trash, err := createRoot(dataDir)
	if err != nil {
		return "", false, err
	}
	defer trash.Close()
	to := entryName(botID, kind)
	if err := fsbound.RenameBetween(parent, name, trash, to); err != nil {
		return "", false, err
	}
	return filepath.Join(Root(dataDir), to), true, nil
}

type rootEntry struct {
	name      string
	isDir     bool
	isSymlink bool
	size      uint64
}

func readRoot(dir *os.File) ([]rootEntry, error) {
	var out []rootEntry
	_, err := fsbound.ReadDirBound(dir, func(e fsbound.BoundEntry) bool {
		size := uint64(0)
		if e.Size > 0 {
			size = uint64(e.Size)
		}
		out = append(out, rootEntry{name: e.Name, isDir: e.IsDir, isSymlink: !e.IsDir && !e.IsFile && fsbound.IsSymlinkIn(dir, e.Name), size: size})
		return true
	})
	return out, err
}

func Latest(dataDir, botID, kind string) (string, bool) {
	root, err := OpenRoot(dataDir)
	if err != nil {
		return "", false
	}
	defer root.Close()
	name, ok := latestNameIn(root, botID, kind)
	if !ok {
		return "", false
	}
	return filepath.Join(Root(dataDir), name), true
}

func latestNameIn(root *os.File, botID, kind string) (string, bool) {
	prefix := botID + "."
	if kind != "" {
		prefix = botID + "." + kind + "."
	}
	entries, err := readRoot(root)
	if err != nil {
		return "", false
	}
	var best string
	var bestMS uint64
	found := false
	for _, e := range entries {
		if !e.isDir && !e.isSymlink {
			continue
		}
		rest, ok := strings.CutPrefix(e.name, prefix)
		if !ok {
			continue
		}
		ms, ok := parseMS(rest)
		if !ok {
			continue
		}
		if !found || ms >= bestMS {
			best, bestMS, found = e.name, ms, true
		}
	}
	return best, found
}

func Restore(dataDir, botID, dir string) (string, bool, error) {
	return RestoreKind(dataDir, botID, "", dir)
}

func RestoreKind(dataDir, botID, kind, dir string) (string, bool, error) {
	trash, err := OpenRoot(dataDir)
	if err != nil {
		return "", false, nil
	}
	defer trash.Close()
	name, ok := latestNameIn(trash, botID, kind)
	if !ok {
		return "", false, nil
	}
	parent, destName, err := pathParent(dataDir, dir, true)
	if err != nil {
		return "", false, err
	}
	defer parent.Close()
	entries, err := readRoot(parent)
	if err != nil {
		return "", false, err
	}
	for _, e := range entries {
		if e.name != destName {
			continue
		}
		if !e.isSymlink {
			return "", false, nil
		}
		if err := fsbound.UnlinkIn(parent, destName); err != nil {
			return "", false, err
		}
	}
	exists, err := fsbound.EntryExistsIn(parent, destName)
	if err != nil {
		return "", false, err
	}
	if exists {
		return "", false, nil
	}
	if err := fsbound.RenameBetween(trash, name, parent, destName); err != nil {
		return "", false, err
	}
	return filepath.Join(Root(dataDir), name), true, nil
}

func Entries(dataDir string) []Entry {
	root, err := OpenRoot(dataDir)
	if err != nil {
		return nil
	}
	defer root.Close()
	var out []Entry
	for _, e := range entriesIn(root, KnownIn(dataDir)) {
		size := uint64(0)
		if e.size != nil {
			size = *e.size
		}
		out = append(out, Entry{MS: e.ms, Path: filepath.Join(Root(dataDir), e.name), Size: size})
	}
	return out
}

func KnownIn(dataDir string) map[string]struct{} {
	out := map[string]struct{}{}
	root, err := OpenRoot(dataDir)
	if err != nil {
		return out
	}
	defer root.Close()
	entries, _ := readRoot(root)
	for _, e := range entries {
		if id, _, ok := strings.Cut(e.name, "."); ok {
			out[id] = struct{}{}
		}
	}
	return out
}

type sized struct {
	ms   uint64
	name string
	size *uint64
}

func entriesIn(root *os.File, known map[string]struct{}) []sized {
	entries, _ := readRoot(root)
	var out []sized
	for _, e := range entries {
		if !e.isDir && !e.isSymlink {
			continue
		}
		ms, ok := ownedMS(e.name, known)
		if !ok {
			continue
		}
		var size *uint64
		if e.isDir {
			if dir, err := fsbound.OpenDirEntry(root, e.name); err == nil {
				if n, ok := boundDirSize(dir); ok {
					size = &n
				}
				dir.Close()
			}
		} else {
			n := e.size
			size = &n
		}
		out = append(out, sized{ms: ms, name: e.name, size: size})
	}
	slices.SortStableFunc(out, func(a, b sized) int {
		switch {
		case a.ms < b.ms:
			return -1
		case a.ms > b.ms:
			return 1
		}
		return 0
	})
	return out
}

func boundDirSize(dir *os.File) (uint64, bool) {
	entries, err := readRoot(dir)
	if err != nil {
		return 0, false
	}
	var total uint64
	for _, e := range entries {
		size := e.size
		if e.isDir {
			child, err := fsbound.OpenDirEntry(dir, e.name)
			if err != nil {
				return 0, false
			}
			n, ok := boundDirSize(child)
			child.Close()
			if !ok {
				return 0, false
			}
			size = n
		}
		if total+size < total {
			total = ^uint64(0)
		} else {
			total += size
		}
	}
	return total, true
}

func DirSize(path string) uint64 {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0
	}
	if !fi.IsDir() {
		return uint64(fi.Size())
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return 0
	}
	var total uint64
	for _, e := range entries {
		total += DirSize(filepath.Join(path, e.Name()))
	}
	return total
}

func Remove(root *os.File, name string) bool {
	staged, ok := TakeAside(root, name)
	if !ok {
		return false
	}
	if err := fsbound.RemoveTreeIn(root, staged); err != nil {
		slog.Warn("could not remove a bots-trash entry that was set aside", "dir", name, "error", err)
	}
	return true
}

func TakeAside(root *os.File, name string) (string, bool) {
	staged := name + "." + strconv.FormatUint(NowMS(), 10) + "." + deletingSuffix
	if err := fsbound.RenameIn(root, name, staged); err != nil {
		if !errors.Is(err, unix.ENOENT) {
			slog.Warn("could not set a bots-trash entry aside for removal", "dir", name, "error", err)
		}
		return "", false
	}
	return staged, true
}

func sweepLeftovers(root *os.File) {
	entries, err := readRoot(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.name, "."+deletingSuffix) {
			continue
		}
		if err := fsbound.RemoveTreeIn(root, e.name); err != nil && !errors.Is(err, unix.ENOENT) {
			slog.Warn("could not remove a leftover bots-trash .deleting entry", "dir", e.name, "error", err)
		}
	}
}

func GC(dataDir string, keep time.Duration) int {
	expired, _ := GCWithCap(dataDir, keep, MaxBytes, KnownIn(dataDir))
	return expired
}

func GCWithCap(dataDir string, keep time.Duration, maxBytes uint64, known map[string]struct{}) (int, int) {
	root, err := OpenRoot(dataDir)
	if err != nil {
		return 0, 0
	}
	defer root.Close()
	sweepLeftovers(root)
	now, keepMS := NowMS(), uint64(keep.Milliseconds())
	cutoff := uint64(0)
	if now > keepMS {
		cutoff = now - keepMS
	}
	var live []sized
	expired, evicted := 0, 0
	for _, e := range entriesIn(root, known) {
		if e.ms <= cutoff && Remove(root, e.name) {
			expired++
		} else {
			live = append(live, e)
		}
	}
	var total uint64
	for _, e := range live {
		if e.size == nil {
			slog.Warn("some bots-trash entries could not be measured; no size-based eviction this round")
			return expired, 0
		}
		total += *e.size
	}
	for i := 0; i+1 < len(live); i++ {
		if total <= maxBytes {
			break
		}
		if Remove(root, live[i].name) {
			evicted++
			if *live[i].size > total {
				total = 0
			} else {
				total -= *live[i].size
			}
		}
	}
	if evicted > 0 {
		slog.Warn("bots-trash is over its size cap; removed the oldest entries", "evicted", evicted, "total", total, "max_bytes", maxBytes)
	}
	return expired, evicted
}
