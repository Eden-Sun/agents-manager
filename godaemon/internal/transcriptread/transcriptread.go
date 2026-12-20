package transcriptread

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const MaxSinceBytes int64 = 32 * 1024 * 1024

const PreservedComponent = `(?s)^.+\.preserved-[0-7][0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{25}$`

var preservedComponent = regexp.MustCompile(PreservedComponent)

func Preserved(path string) bool {
	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		if preservedComponent.MatchString(part) {
			return true
		}
	}
	return false
}

func open(ctx context.Context, files ports.LocalFS, path string) (ports.FileHandle, int64, error) {
	if Preserved(path) {
		return nil, 0, fmt.Errorf("preserved transcript excluded")
	}
	h, err := files.OpenRegular(ctx, path)
	if err != nil {
		return nil, 0, err
	}
	st, err := h.Stat(ctx)
	if err != nil {
		_ = h.Close()
		return nil, 0, err
	}
	return h, st.Len, nil
}

func ReadTail(ctx context.Context, files ports.LocalFS, path string, max int64) (string, bool) {
	h, size, err := open(ctx, files, path)
	if err != nil {
		return "", false
	}
	defer h.Close()
	buf, err := h.ReadAt(ctx, size-min(size, max), int(max))
	if err != nil {
		return "", false
	}
	return utf8lossy.String(buf), true
}

func ReadSince(ctx context.Context, files ports.LocalFS, path string, offset int64, what string) ([]byte, error) {
	h, size, err := open(ctx, files, path)
	if err != nil {
		return nil, err
	}
	defer h.Close()
	if size < offset {
		return nil, fmt.Errorf("%s shrank below the baseline", what)
	}
	if size-offset > MaxSinceBytes {
		return nil, fmt.Errorf("%s grew by more than %d bytes since the baseline", what, MaxSinceBytes)
	}
	return h.ReadAt(ctx, offset, int(MaxSinceBytes+1))
}

func components(p string) []string {
	return slices.DeleteFunc(strings.Split(filepath.ToSlash(p), "/"), func(c string) bool { return c == "" || c == "." })
}

func wellShaped(path string) bool {
	if Preserved(path) || !strings.HasPrefix(path, "/") || strings.ContainsFunc(path, unicode.IsControl) {
		return false
	}
	parts := components(path)
	if len(parts) == 0 || slices.Contains(parts, "..") {
		return false
	}
	name := parts[len(parts)-1]
	dot := strings.LastIndexByte(name, '.')
	return dot > 0 && name[dot+1:] == "jsonl"
}

func under(path, root string) bool {
	if filepath.IsAbs(path) != filepath.IsAbs(root) {
		return false
	}
	p, r := components(path), components(root)
	return len(p) >= len(r) && slices.EqualFunc(p[:len(r)], r, sameComponent)
}

func sameComponent(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func join(base, name string) string {
	if base == "" {
		return name
	}
	return strings.TrimRight(base, "/") + "/" + name
}

func canonicalRoot(ctx context.Context, files ports.LocalFS, root string) (string, bool) {
	info, err := files.Lstat(ctx, root)
	if err != nil || !info.IsDir() {
		return "", false
	}
	volume := filepath.VolumeName(root)
	parts := components(root[len(volume):])
	if len(parts) == 0 {
		return "", false
	}
	parent, err := files.Canonicalize(ctx, volume+"/"+strings.Join(parts[:len(parts)-1], "/"))
	if err != nil {
		return "", false
	}
	resolved, err := files.Canonicalize(ctx, root)
	if err != nil || filepath.ToSlash(resolved) != join(filepath.ToSlash(parent), parts[len(parts)-1]) {
		return "", false
	}
	return resolved, true
}

func PathWithinRoots(ctx context.Context, files ports.LocalFS, path string, roots []string) bool {
	volume := filepath.VolumeName(path)
	local := filepath.ToSlash(path[len(volume):])
	if runtime.GOOS == "windows" && (!filepath.IsAbs(path) || len(volume) != 2 || strings.Contains(local, ":")) {
		return false
	}
	if !wellShaped(local) || !slices.ContainsFunc(roots, func(r string) bool { return under(path, r) }) {
		return false
	}
	parts := components(local)
	for i := len(parts); i >= 0; i-- {
		resolved, err := files.Canonicalize(ctx, volume+"/"+strings.Join(parts[:i], "/"))
		if err != nil {
			continue
		}
		return slices.ContainsFunc(roots, func(r string) bool {
			real, ok := canonicalRoot(ctx, files, r)
			return ok && !Preserved(resolved) && under(resolved, real)
		})
	}
	return false
}

type Roots interface {
	Kind() string
	IsLocal(ctx context.Context) (local, known bool)
	ClaudeConfigDir(ctx context.Context) (string, bool)
	CodexHome(ctx context.Context) (string, bool)
	AgyHome(ctx context.Context) (string, bool)
}

func AgyHomeFrom(hostHome, identityHome, botHome *string) (string, bool) {
	if hostHome == nil {
		return "", false
	}
	for _, v := range []*string{botHome, identityHome} {
		if v != nil && strings.TrimSpace(*v) != "" {
			return config.ExpandHome(strings.TrimSpace(*v), *hostHome), true
		}
	}
	return *hostHome, true
}

func TrustedRootsFor(ctx context.Context, src Roots) []string {
	one := func(dir string, ok bool, tail string) []string {
		if !ok {
			return nil
		}
		return []string{join(dir, tail)}
	}
	switch kinds.Harness(src.Kind()) {
	case "claude":
		dir, ok := src.ClaudeConfigDir(ctx)
		return one(dir, ok, "projects")
	case "codex":
		dir, ok := src.CodexHome(ctx)
		return one(dir, ok, "sessions")
	case "agy":
		dir, ok := src.AgyHome(ctx)
		return one(dir, ok, ".gemini/antigravity-cli/brain")
	}
	return nil
}

func AllowedFor(ctx context.Context, files ports.LocalFS, src Roots, path string) bool {
	local, known := src.IsLocal(ctx)
	switch {
	case !known:
		return false
	case !local:
		return wellShaped(path)
	}
	return PathWithinRoots(ctx, files, path, TrustedRootsFor(ctx, src))
}

func LocalAllowedFor(ctx context.Context, files ports.LocalFS, src Roots, path string) bool {
	local, known := src.IsLocal(ctx)
	return known && local && PathWithinRoots(ctx, files, path, TrustedRootsFor(ctx, src))
}
