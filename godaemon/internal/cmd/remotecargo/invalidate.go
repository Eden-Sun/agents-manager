package remotecargo

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

type invalidationAction int

const (
	invalidationUnchanged invalidationAction = iota
	invalidationFiles
	invalidationWorkspace
)

type invalidationReport struct {
	action        invalidationAction
	safeFileCount int
	touchPaths    map[string]struct{}
	fallback      map[string]int
	targeted      map[string]int
}

func (r *invalidationReport) recordFallback(cause string) { r.fallback[cause]++ }

func (r *invalidationReport) recordTargeted(cause string) { r.targeted[cause]++ }

func (r *invalidationReport) touch(paths ...string) {
	for _, p := range paths {
		r.touchPaths[p] = struct{}{}
	}
}

func (r *invalidationReport) files() []string {
	return slices.Sorted(maps.Keys(r.touchPaths))
}

func (r *invalidationReport) diagnostic() string {
	switch r.action {
	case invalidationUnchanged:
		return ""
	case invalidationFiles:
		categories := []string{fmt.Sprintf("safe regular-file changes (%d)", r.safeFileCount)}
		for _, cause := range slices.Sorted(maps.Keys(r.targeted)) {
			categories = append(categories, fmt.Sprintf("%s (%d)", cause, r.targeted[cause]))
		}
		return fmt.Sprintf("agents-manager: source manifest: targeted touch (%d paths; %s)", len(r.touchPaths), strings.Join(categories, "; "))
	case invalidationWorkspace:
		var reasons []string
		for _, cause := range slices.Sorted(maps.Keys(r.fallback)) {
			reasons = append(reasons, fmt.Sprintf("%s (%d)", cause, r.fallback[cause]))
		}
		var targeted []string
		for _, cause := range slices.Sorted(maps.Keys(r.targeted)) {
			targeted = append(targeted, fmt.Sprintf("%s (%d)", cause, r.targeted[cause]))
		}
		note := ""
		if len(targeted) > 0 {
			note = "; targeted categories: " + strings.Join(targeted, "; ")
		}
		return fmt.Sprintf("agents-manager: source manifest: full-workspace touch fallback: %s (%d safe regular-file changes)%s", strings.Join(reasons, "; "), r.safeFileCount, note)
	}
	return ""
}

const (
	webDistRoot        = "web/dist"
	webDistPrefix      = "web/dist/"
	webDistEmbedAnchor = "crates/am-base/src/assets.rs"
	webDistEmbedUse1   = "use axum::http::{header, StatusCode, Uri};"
	webDistEmbedUse2   = "use axum::response::{IntoResponse, Response};"
	embedCfgLine       = `#[cfg(feature = "embed-ui")]`
	embedDeriveLine    = "#[derive(rust_embed::Embed)]"
	embedFolderLine    = `#[folder = "../../web/dist"]`
	embedAllowMissing  = "#[allow_missing = true]"
	embedStructLine    = "struct WebAssets;"
)

var webDistEmbedDeclaration = []string{embedCfgLine, embedDeriveLine, embedFolderLine, embedAllowMissing, embedStructLine}

func sourceInvalidationReport(root string, previous *sourceManifest, current sourceManifest) invalidationReport {
	r := invalidationReport{
		action:     invalidationUnchanged,
		touchPaths: map[string]struct{}{},
		fallback:   map[string]int{},
		targeted:   map[string]int{},
	}
	if previous == nil {
		r.recordFallback("missing successful baseline")
		r.action = invalidationWorkspace
		return r
	}
	if previous.equal(current) {
		return r
	}
	embedAnchor, hasAnchor := verifiedWebDistEmbedAnchor(root)
	nonWebRegularRemovals := 0

	for _, key := range current.sortedKeys() {
		now := current.Entries[key]
		if now.Kind != 'L' {
			continue
		}
		target, err := filepath.EvalSymlinks(filepath.Join(root, key))
		if err != nil {
			r.recordFallback("unresolved symlink")
			continue
		}
		if !isWithin(target, root) {
			r.recordFallback("symlink target outside workspace")
		} else if info, err := os.Stat(target); err == nil && info.IsDir() {
			r.recordFallback("directory symlink")
		}
	}

	for _, key := range current.sortedKeys() {
		now := current.Entries[key]
		before, existed := previous.Entries[key]
		if !existed {
			r.addedEntry(key, now, current, embedAnchor, hasAnchor)
			continue
		}
		if before.Kind == now.Kind && before.Mode == now.Mode && slices.Equal(before.Value, now.Value) {
			continue
		}
		if before.Kind != now.Kind {
			r.recordFallback("file type changed")
			continue
		}
		if before.Kind != 'F' || now.Kind != 'F' {
			r.recordFallback("non-file entry changed")
			continue
		}
		if isCargoControlPath(key) {
			r.recordFallback("Cargo control input changed")
			continue
		}
		if !safeSourcePath(key) {
			r.recordFallback("unsafe file path")
			continue
		}
		r.safeFileCount++
		r.touch(key)
	}

	for _, key := range previous.sortedKeys() {
		if _, still := current.Entries[key]; still {
			continue
		}
		before := previous.Entries[key]
		if isCargoControlPath(key) {
			r.recordFallback("Cargo control input removed")
			continue
		}
		if isWebDistStructuralEntry(key, before.Kind) {
			if hasAnchor {
				r.recordTargeted("embedded UI entry removed")
				r.touch(webDistEmbedAnchor)
			} else {
				r.recordFallback("unverified web/dist structural entry removed")
			}
			continue
		}
		if before.Kind == 'F' && safeSourcePath(key) {
			parent := sourceParent(key)
			if parentDirExistsInManifest(current, parent) {
				nonWebRegularRemovals++
				r.safeFileCount++
				r.touch(parent)
				continue
			}
		}
		cause := map[byte]string{'D': "removed directory", 'L': "symlink removed", 'F': "removed path"}[before.Kind]
		if cause == "" {
			cause = "removed non-file path"
		}
		r.recordFallback(cause)
	}

	if nonWebRegularRemovals > 0 && (r.targeted["embedded UI entry added"] > 0 || r.targeted["embedded UI entry removed"] > 0) {
		r.recordFallback("non-web regular files removed with embedded UI structure change")
	}

	if len(r.fallback) == 0 && len(r.touchPaths) == 0 && len(r.targeted) == 0 {
		r.recordFallback("unclassified manifest difference")
	}
	switch {
	case len(r.fallback) > 0:
		r.action = invalidationWorkspace
	case len(r.touchPaths) > 0:
		r.action = invalidationFiles
	default:
		r.action = invalidationUnchanged
	}
	return r
}

func (r *invalidationReport) addedEntry(key string, now sourceEntry, current sourceManifest, embedAnchor string, hasAnchor bool) {
	if isCargoControlPath(key) {
		r.recordFallback("Cargo control input added")
		return
	}
	if hasAnchor && isWebDistStructuralEntry(key, now.Kind) {
		r.recordTargeted("embedded UI entry added")
		r.touch(embedAnchor)
		return
	}
	switch now.Kind {
	case 'F':
		if roots, ok := addedRustSourceRoots(current, key); ok {
			r.recordTargeted("Rust source added")
			r.touch(roots...)
			r.touch(key)
		} else {
			r.recordFallback("file added")
		}
	case 'D':
		if safeSourcePath(key) {
			r.recordTargeted("directory added")
		} else {
			r.recordFallback("added directory")
		}
	case 'L':
		r.recordFallback("symlink added")
	default:
		r.recordFallback("added non-file path")
	}
}

func isWithin(path, root string) bool {
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")
}

func isWebDistStructuralEntry(key string, kind byte) bool {
	return (kind == 'D' || kind == 'F') && safeSourcePath(key) && (key == webDistRoot || strings.HasPrefix(key, webDistPrefix))
}

func verifiedWebDistEmbedAnchor(root string) (string, bool) {
	anchor := filepath.Join(root, webDistEmbedAnchor)
	info, err := os.Lstat(anchor)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	raw, err := os.ReadFile(anchor)
	if err != nil {
		return "", false
	}
	lines := strings.Split(string(raw), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "//") || line == webDistEmbedUse1 || line == webDistEmbedUse2 {
			continue
		}
		if line != webDistEmbedDeclaration[0] {
			return "", false
		}
		for j, wanted := range webDistEmbedDeclaration[1:] {
			idx := i + 1 + j
			if idx >= len(lines) || strings.TrimSpace(lines[idx]) != wanted {
				return "", false
			}
		}
		return webDistEmbedAnchor, true
	}
	return "", false
}

func safeSourcePath(key string) bool {
	if key == "" || strings.IndexByte(key, 0) >= 0 || strings.HasPrefix(key, "/") || !utf8.ValidString(key) {
		return false
	}
	return !slices.Contains(strings.Split(key, "/"), "..")
}

func addedRustSourceRoots(m sourceManifest, key string) ([]string, bool) {
	if !hasRsExtension(key) {
		return nil, false
	}
	isFile := func(p string) bool {
		e, ok := m.Entries[p]
		return ok && e.Kind == 'F'
	}
	dir := parentPath(key)
	for {
		if isFile(joinPath(dir, "Cargo.toml")) {
			rel := key
			if dir != "" {
				rel = strings.TrimPrefix(key, dir+"/")
			}
			first, _, _ := strings.Cut(rel, "/")
			if !slices.Contains([]string{"src", "tests", "benches", "examples"}, first) {
				return nil, false
			}
			var roots []string
			for _, r := range []string{"src/lib.rs", "src/main.rs", "build.rs"} {
				if p := joinPath(dir, r); isFile(p) {
					roots = append(roots, p)
				}
			}
			return roots, len(roots) > 0
		}
		if dir == "" {
			return nil, false
		}
		dir = parentPath(dir)
	}
}

func hasRsExtension(key string) bool {
	base := key[strings.LastIndex(key, "/")+1:]
	dot := strings.LastIndexByte(base, '.')
	return dot > 0 && base[dot+1:] == "rs"
}

func parentPath(p string) string {
	i := strings.LastIndexByte(p, '/')
	if i < 0 {
		return ""
	}
	return p[:i]
}

func joinPath(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

func sourceParent(key string) string {
	if p := parentPath(key); p != "" {
		return p
	}
	return "."
}

func parentDirExistsInManifest(m sourceManifest, parent string) bool {
	if parent == "." {
		return true
	}
	e, ok := m.Entries[parent]
	return ok && e.Kind == 'D'
}

func isCargoControlPath(key string) bool {
	for _, c := range strings.Split(key, "/") {
		switch c {
		case "Cargo.toml", "Cargo.lock", "build.rs", ".cargo", "rust-toolchain", "rust-toolchain.toml":
			return true
		}
	}
	return false
}
