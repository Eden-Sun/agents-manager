package misc

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

const dirListLimit = 2000

type dirEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Git  bool   `json:"git"`
}

type rawDirEntry struct {
	display   string
	raw       string
	isSymlink bool
}

func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return "/"
	}
	return h
}

func badRequest(msg string) *apierr.Error {
	return &apierr.Error{Status: 400, Body: map[string]any{"error": "bad_request", "message": msg}}
}

func expandDirPath(raw *string, home string) (string, *apierr.Error) {
	if raw == nil {
		return home, nil
	}
	p := strings.TrimSpace(*raw)
	if p == "" || p == "~" {
		return home, nil
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if rest == "" {
			return home, nil
		}
		if home == "/" {
			return "/" + rest, nil
		}
		return strings.TrimRight(home, "/") + "/" + rest, nil
	}
	if filepath.IsAbs(p) {
		return p, nil
	}
	return "", badRequest("path must be absolute (or `~` / start with `~/`)")
}

func cantResolveFilename(err error) bool {
	var errno syscall.Errno
	return runtime.GOOS == "windows" && errors.As(err, &errno) && errno == 1921
}

func canonicalize(path string) (string, error) {
	if strings.ContainsRune(path, '\x00') {
		return "", errors.New("file name contained an unexpected NUL byte")
	}
	real, err := localfs.ResolvePath(path)
	if err != nil {
		if err.Error() == "EvalSymlinks: too many links" || cantResolveFilename(err) {
			return "", symlinkLoopErr()
		}
		var pe *os.PathError
		if errors.As(err, &pe) && pe.Err != nil {
			return "", pe.Err
		}
		return "", err
	}
	return filepath.Clean(real), nil
}

func pathHasPrefix(path, base string) bool {
	cp := filepath.Clean(path)
	cb := filepath.Clean(base)
	if cb == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		rel, err := filepath.Rel(cb, cp)
		return err == nil && filepath.IsLocal(rel)
	}
	if cb == "/" {
		return strings.HasPrefix(cp, "/")
	}
	return cp == cb || strings.HasPrefix(cp, cb+"/")
}

func fsDirDenied(path, home, dataDir string) bool {
	cp := filepath.Clean(path)
	if dataDir != "" && pathHasPrefix(cp, dataDir) {
		return true
	}
	underHome := []string{
		".ssh", ".gnupg", ".aws", ".kube", ".config/agents-manager",
		".claude", ".codex", ".grok", ".gemini",
	}
	for _, d := range underHome {
		root := filepath.Join(home, d)
		if pathHasPrefix(cp, root) {
			return true
		}
		if canon, err := canonicalize(root); err == nil && pathHasPrefix(cp, canon) {
			return true
		}
	}
	if entries, err := os.ReadDir(home); err == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".claude-") {
				root := filepath.Join(home, entry.Name())
				if pathHasPrefix(cp, root) {
					return true
				}
				if canon, err := canonicalize(root); err == nil && pathHasPrefix(cp, canon) {
					return true
				}
			}
		}
	}
	ch := filepath.Clean(home)
	if pathHasPrefix(cp, ch) && cp != ch {
		rel := strings.TrimPrefix(cp, ch)
		if runtime.GOOS == "windows" {
			rel = strings.TrimPrefix(strings.ToLower(cp), strings.ToLower(ch))
		}
		first, _, _ := strings.Cut(strings.TrimPrefix(filepath.ToSlash(rel), "/"), "/")
		if strings.HasPrefix(first, ".claude-") {
			return true
		}
	}
	return false
}

func isInvisibleFormatChar(c rune) bool {
	return c == '\u061c' ||
		(c >= '\u200b' && c <= '\u200f') ||
		(c >= '\u202a' && c <= '\u202e') ||
		(c >= '\u2060' && c <= '\u2064') ||
		(c >= '\u2066' && c <= '\u2069') ||
		c == '\ufeff'
}

func checkNewDirName(raw string) (string, *apierr.Error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", badRequest("folder name must not be empty")
	}
	if name == "." || name == ".." {
		return "", badRequest("folder name must not be `.` or `..`")
	}
	if strings.ContainsRune(name, '/') {
		return "", badRequest("folder name must not contain `/` (one folder at a time)")
	}
	if runtime.GOOS == "windows" && (strings.ContainsAny(name, "\\:*?\"<>|") || strings.HasSuffix(name, ".")) {
		return "", badRequest("folder name contains characters Windows does not allow")
	}
	if strings.IndexFunc(name, func(c rune) bool {
		return c == 0 || unicode.IsControl(c) || isInvisibleFormatChar(c)
	}) >= 0 {
		return "", badRequest("folder name must not contain control or invisible characters")
	}
	if len(name) > 255 {
		return "", badRequest("folder name is too long (max 255 bytes)")
	}
	return name, nil
}

func safeRelativeComponents(rel string) ([]string, bool) {
	if rel == "" || strings.HasPrefix(rel, "/") {
		return nil, false
	}
	var out []string
	for _, part := range strings.Split(rel, "/") {
		if part == "" {
			continue
		}
		if part == "." || part == ".." {
			return nil, false
		}
		out = append(out, part)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func openLocalDir(absPath string) (*os.File, error) {
	base := "/"
	if runtime.GOOS == "windows" {
		if !filepath.IsAbs(absPath) {
			return nil, errors.New("directory path is not absolute")
		}
		resolved, err := canonicalize(absPath)
		if err != nil {
			return nil, err
		}
		if !strings.EqualFold(resolved, absPath) {
			return nil, errors.New("directory path changed after authorization")
		}
		volume := filepath.VolumeName(absPath)
		base = volume + string(filepath.Separator)
		absPath = filepath.ToSlash(absPath[len(volume):])
	}
	if absPath == "/" {
		return openBoundDir(base, nil)
	}
	rel, ok := strings.CutPrefix(absPath, "/")
	if !ok {
		return nil, errors.New("directory path is not absolute")
	}
	comps, ok := safeRelativeComponents(rel)
	if !ok {
		return nil, errors.New("unsafe directory path")
	}
	return openBoundDir(base, comps)
}

func localDirEntries(path string, hidden bool) ([]dirEntry, bool, error) {
	dir, err := openLocalDir(path)
	if err != nil {
		return nil, false, err
	}
	defer dir.Close()

	var items []rawDirEntry
	completed, err := readDirBoundWhile(dir, func(entry boundEntry) bool {
		display := strings.ToValidUTF8(entry.name, "\uFFFD")
		if strings.IndexFunc(display, unicode.IsControl) >= 0 || (strings.HasPrefix(display, ".") && !hidden) {
			return true
		}
		followsToDir := entry.isSymlink && entryFollowsToDir(dir, entry.name)
		if !entry.isDir && !followsToDir {
			return true
		}
		if len(items) >= dirListLimit*10 {
			return false
		}
		items = append(items, rawDirEntry{
			display:   display,
			raw:       entry.name,
			isSymlink: entry.isSymlink,
		})
		return true
	})
	if err != nil {
		return nil, false, err
	}
	truncated := !completed
	slices.SortStableFunc(items, func(a, b rawDirEntry) int {
		return strings.Compare(strings.ToLower(a.display), strings.ToLower(b.display))
	})
	if len(items) > dirListLimit {
		items = items[:dirListLimit]
		truncated = true
	}
	out := make([]dirEntry, 0, len(items))
	for _, item := range items {
		hasGit := !item.isSymlink && hasGitEntry(dir, item.raw)
		full := "/" + item.display
		if path != "/" {
			full = path + "/" + item.display
		}
		if runtime.GOOS == "windows" {
			full = filepath.Join(path, item.display)
		}
		out = append(out, dirEntry{Name: item.display, Path: full, Git: hasGit})
	}
	return out, truncated, nil
}

func localMakeDir(parent, name string) error {
	dir, err := openLocalDir(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	return makeNewDirIn(dir, name)
}
