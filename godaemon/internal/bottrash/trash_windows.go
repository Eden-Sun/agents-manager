//go:build windows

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
)

var errInvalidInput = errors.New("invalid input")

func invalid(msg string) error {
	return &fs.PathError{Op: "bots-trash", Path: msg, Err: errInvalidInput}
}

func OpenRoot(dataDir string) (*os.File, error) {
	return os.Open(Root(dataDir))
}

func createRoot(dataDir string) (*os.File, error) {
	if err := os.MkdirAll(Root(dataDir), 0o700); err != nil {
		return nil, err
	}
	return OpenRoot(dataDir)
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

func isLink(mode fs.FileMode) bool {
	return mode&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

func stripPrefix(dataDir, path string) (string, bool) {
	base := filepath.Clean(dataDir)
	if strings.EqualFold(path, base) {
		return "", true
	}
	prefix := base
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	if len(path) >= len(prefix) && strings.EqualFold(path[:len(prefix)], prefix) {
		return path[len(prefix):], true
	}
	return "", false
}

func hasSymlinkComponent(root string, parts []string) bool {
	current := root
	for _, part := range parts {
		current = filepath.Join(current, part)
		fi, err := os.Lstat(current)
		if err != nil {
			return false
		}
		if isLink(fi.Mode()) {
			return true
		}
	}
	return false
}

func isSymlinkPath(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && isLink(fi.Mode())
}

func pathParent(dataDir, path string, create bool) (string, string, error) {
	if rel, ok := stripPrefix(dataDir, path); ok {
		parts, ok := safeRelative(rel)
		if !ok {
			return "", "", invalid("path has no safe entry name")
		}
		if hasSymlinkComponent(dataDir, parts[:len(parts)-1]) {
			return "", "", invalid("path crosses a symlink")
		}
		parent, name := dataDir, parts[len(parts)-1]
		for _, part := range parts[:len(parts)-1] {
			parent = filepath.Join(parent, part)
		}
		if create {
			if err := os.MkdirAll(parent, 0o700); err != nil {
				return "", "", err
			}
		}
		return parent, name, nil
	}
	if !filepath.IsAbs(path) {
		return "", "", invalid("path is outside data directory and not absolute")
	}
	parent, name := filepath.Dir(path), filepath.Base(path)
	if name == "." || name == ".." || name == string(filepath.Separator) {
		return "", "", invalid("invalid file name")
	}
	if isSymlinkPath(parent) {
		return "", "", invalid("path crosses a symlink")
	}
	if create {
		if fi, err := os.Stat(parent); err != nil || !fi.IsDir() || isLink(fi.Mode()) {
			if err := os.MkdirAll(parent, 0o700); err != nil {
				return "", "", err
			}
		}
	}
	return parent, name, nil
}

func entryExists(parent, name string) (bool, error) {
	_, err := os.Lstat(filepath.Join(parent, name))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func MoveIn(dataDir, botID, dir string) (string, bool, error) {
	return MoveInKind(dataDir, botID, "", dir)
}

func MoveInKind(dataDir, botID, kind, dir string) (string, bool, error) {
	parent, name, err := pathParent(dataDir, dir, false)
	if err != nil {
		return "", false, err
	}
	exists, err := entryExists(parent, name)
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
	if err := os.Rename(filepath.Join(parent, name), filepath.Join(trash.Name(), to)); err != nil {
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
	entries, err := os.ReadDir(dir.Name())
	if err != nil {
		return nil, err
	}
	var out []rootEntry
	for _, e := range entries {
		size := uint64(0)
		if e.Type().IsRegular() {
			if fi, err := e.Info(); err == nil && fi.Size() > 0 {
				size = uint64(fi.Size())
			}
		}
		out = append(out, rootEntry{name: e.Name(), isDir: e.IsDir(), isSymlink: isLink(e.Type()), size: size})
	}
	return out, nil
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
	dest := filepath.Join(parent, destName)
	if fi, err := os.Lstat(dest); err == nil {
		if !isLink(fi.Mode()) {
			return "", false, nil
		}
		if err := os.Remove(dest); err != nil {
			return "", false, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", false, err
	}
	if err := os.Rename(filepath.Join(trash.Name(), name), dest); err != nil {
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
			if n, ok := walkDirSize(filepath.Join(root.Name(), e.name)); ok {
				size = &n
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

func walkDirSize(path string) (uint64, bool) {
	var total uint64
	ok := true
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			ok = false
			return nil
		}
		if d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			ok = false
			return nil
		}
		if fi.Mode().IsRegular() && fi.Size() > 0 {
			size := uint64(fi.Size())
			if total+size < total {
				total = ^uint64(0)
			} else {
				total += size
			}
		}
		return nil
	})
	if err != nil {
		return 0, false
	}
	return total, ok
}

func DirSize(path string) uint64 {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0
	}
	if !fi.IsDir() {
		return uint64(fi.Size())
	}
	n, _ := walkDirSize(path)
	return n
}

func Remove(root *os.File, name string) bool {
	staged, ok := TakeAside(root, name)
	if !ok {
		return false
	}
	if err := os.RemoveAll(filepath.Join(root.Name(), staged)); err != nil {
		slog.Warn("could not remove a bots-trash entry that was set aside", "dir", name, "error", err)
	}
	return true
}

func TakeAside(root *os.File, name string) (string, bool) {
	staged := name + "." + strconv.FormatUint(NowMS(), 10) + "." + deletingSuffix
	if err := os.Rename(filepath.Join(root.Name(), name), filepath.Join(root.Name(), staged)); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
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
		if err := os.RemoveAll(filepath.Join(root.Name(), e.name)); err != nil {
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
