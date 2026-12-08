package tools

import (
	"errors"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func normalizeRoot(root string) (string, error) {
	r := strings.TrimSpace(root)
	if r == "" || strings.ContainsRune(r, 0) {
		return "", errors.New("invalid project directory")
	}
	if !(strings.HasPrefix(r, "/") || r == "~" || strings.HasPrefix(r, "~/")) {
		return "", errors.New("project directory must be absolute")
	}
	trimmed := strings.TrimRight(r, "/")
	if trimmed == "" {
		return "/", nil
	}
	return trimmed, nil
}

func components(path string) []string {
	var out []string
	for _, c := range strings.Split(path, "/") {
		if c != "" && c != "." {
			out = append(out, c)
		}
	}
	return out
}

func hasPrefixParts(parts, prefix []string) bool {
	if len(prefix) > len(parts) {
		return false
	}
	for i, p := range prefix {
		if parts[i] != p {
			return false
		}
	}
	return true
}

func resolvePath(root, given string) (string, error) {
	if given == "" || strings.ContainsRune(given, 0) {
		return "", errors.New("invalid path")
	}
	parts := components(given)
	for _, p := range parts {
		if p == ".." {
			return "", errors.New("invalid path traversal")
		}
	}
	slashAbs := strings.HasPrefix(given, "/")
	absolute := slashAbs || given == "~" || strings.HasPrefix(given, "~/")
	if !absolute {
		return strings.Join(parts, "/"), nil
	}
	rootParts := components(root)
	switch {
	case hasPrefixParts(parts, rootParts):
		return strings.Join(parts[len(rootParts):], "/"), nil
	case slashAbs && len(parts) > 0 && parts[0] == workspaceAlias:
		return strings.Join(parts[1:], "/"), nil
	default:
		return "", errors.New("path outside project")
	}
}

func shellPath(path string) string {
	if path == "~" {
		return `"$HOME"`
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return `"$HOME"` + hosts.SHQuote("/"+rest)
	}
	return hosts.SHQuote(path)
}

func joinRoot(root, rel string) string {
	switch {
	case rel == "":
		return root
	case root == "/":
		return "/" + rel
	default:
		return root + "/" + rel
	}
}
