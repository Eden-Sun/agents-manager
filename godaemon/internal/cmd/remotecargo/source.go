package remotecargo

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

var baseRsyncExcludes = []string{".git", "/target"}

var implicitRsyncExcludes = []string{"/.claude"}

var rsyncCacheFlags = []string{"--checksum", "--no-times"}

const (
	sourceManifestMagic    = "AMRCM1\x00"
	maxSourceManifestBytes = 256 * 1024 * 1024
)

type sourceEntry struct {
	Kind  byte
	Mode  uint32
	Value []byte
}

type sourceManifest struct {
	Entries map[string]sourceEntry
}

func (m sourceManifest) equal(o sourceManifest) bool {
	if len(m.Entries) != len(o.Entries) {
		return false
	}
	for k, v := range m.Entries {
		w, ok := o.Entries[k]
		if !ok || v.Kind != w.Kind || v.Mode != w.Mode || !slices.Equal(v.Value, w.Value) {
			return false
		}
	}
	return true
}

func (m sourceManifest) sortedKeys() []string {
	return slices.Sorted(maps.Keys(m.Entries))
}

func (m sourceManifest) encode() []byte {
	out := []byte(sourceManifestMagic)
	out = binary.BigEndian.AppendUint64(out, uint64(len(m.Entries)))
	for _, path := range m.sortedKeys() {
		e := m.Entries[path]
		out = binary.BigEndian.AppendUint64(out, uint64(len(path)))
		out = append(out, path...)
		out = append(out, e.Kind)
		out = binary.BigEndian.AppendUint32(out, e.Mode)
		out = binary.BigEndian.AppendUint64(out, uint64(len(e.Value)))
		out = append(out, e.Value...)
	}
	return out
}

func decodeSourceManifest(b []byte) (sourceManifest, bool) {
	if len(b) > maxSourceManifestBytes || !strings.HasPrefix(string(b), sourceManifestMagic) {
		return sourceManifest{}, false
	}
	r := manifestReader{b: b, at: len(sourceManifestMagic)}
	count, ok := r.u64()
	if !ok || count > uint64(len(b)) {
		return sourceManifest{}, false
	}
	entries := make(map[string]sourceEntry, count)
	for range count {
		pl, ok := r.u64()
		if !ok {
			return sourceManifest{}, false
		}
		path, ok := r.take(pl)
		if !ok {
			return sourceManifest{}, false
		}
		kind, ok := r.take(1)
		if !ok {
			return sourceManifest{}, false
		}
		mode, ok := r.take(4)
		if !ok {
			return sourceManifest{}, false
		}
		vl, ok := r.u64()
		if !ok {
			return sourceManifest{}, false
		}
		value, ok := r.take(vl)
		if !ok {
			return sourceManifest{}, false
		}
		p := string(path)
		if p == "" || !plainRelativePath(p) {
			return sourceManifest{}, false
		}
		if _, dup := entries[p]; dup {
			return sourceManifest{}, false
		}
		entries[p] = sourceEntry{Kind: kind[0], Mode: binary.BigEndian.Uint32(mode), Value: slices.Clone(value)}
	}
	if r.at != len(b) {
		return sourceManifest{}, false
	}
	return sourceManifest{Entries: entries}, true
}

type manifestReader struct {
	b  []byte
	at int
}

func (r *manifestReader) take(n uint64) ([]byte, bool) {
	rest := uint64(len(r.b) - r.at)
	if n > rest {
		return nil, false
	}
	out := r.b[r.at : r.at+int(n)]
	r.at += int(n)
	return out, true
}

func (r *manifestReader) u64() (uint64, bool) {
	raw, ok := r.take(8)
	if !ok {
		return 0, false
	}
	return binary.BigEndian.Uint64(raw), true
}

func plainRelativePath(p string) bool {
	if strings.HasPrefix(p, "/") || strings.IndexByte(p, 0) >= 0 || !utf8.ValidString(p) {
		return false
	}
	return !slices.Contains(strings.Split(p, "/"), "..")
}

func rsyncExclusions(root string) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "Cargo.toml"))
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if _, err := toml.Decode(string(raw), &doc); err != nil {
		return nil, err
	}
	exclusions := slices.Clone(baseRsyncExcludes)
	configured, found := navigate(doc, "workspace", "metadata", "agents-manager", "remote-cargo", "exclude")
	if found {
		values, ok := configured.([]any)
		if !ok {
			return nil, errors.New("workspace.metadata.agents-manager.remote-cargo.exclude must be an array of paths")
		}
		for _, v := range values {
			path, ok := v.(string)
			if !ok {
				return nil, errors.New("remote-cargo exclude entries must be strings")
			}
			rel, ok := strings.CutPrefix(path, "/")
			if !ok {
				return nil, fmt.Errorf("remote-cargo exclude paths must start with `/`: %q", path)
			}
			if rel == "" || slices.ContainsFunc(strings.Split(rel, "/"), func(p string) bool { return p == "" || p == "." || p == ".." }) ||
				!allBytes(path, isExcludeByte) || slices.Contains(exclusions, path) {
				return nil, fmt.Errorf("invalid remote-cargo exclude path: %q", path)
			}
			exclusions = append(exclusions, path)
		}
	}
	return append(exclusions, implicitRsyncExcludes...), nil
}

func navigate(doc map[string]any, keys ...string) (any, bool) {
	var cur any = doc
	for _, k := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[k]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func isExcludeByte(c byte) bool {
	return isAlnum(c) || c == '/' || c == '_' || c == '-' || c == '.'
}

func isExcludedSourcePath(rel string, exclusions []string) bool {
	if slices.Contains(strings.Split(rel, "/"), ".git") {
		return true
	}
	if rel == "target" || strings.HasPrefix(rel, "target/") {
		return true
	}
	for _, entry := range exclusions[len(baseRsyncExcludes):] {
		prefix := strings.TrimLeft(entry, "/")
		if rel == prefix || strings.HasPrefix(rel, prefix+"/") {
			return true
		}
	}
	return false
}

func isImplicitSourceExclusion(rel string) bool {
	for _, entry := range implicitRsyncExcludes {
		p := strings.TrimLeft(entry, "/")
		if rel == p || strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}

func unixMode(m fs.FileMode) uint32 {
	mode := uint32(m.Perm())
	if m&os.ModeSetuid != 0 {
		mode |= 0o4000
	}
	if m&os.ModeSetgid != 0 {
		mode |= 0o2000
	}
	if m&os.ModeSticky != 0 {
		mode |= 0o1000
	}
	return mode
}

func scanSourceManifest(root string, exclusions []string) (sourceManifest, error) {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return sourceManifest{}, err
	}
	entries := map[string]sourceEntry{".": {Kind: 'D', Mode: unixMode(rootInfo.Mode())}}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if isExcludedSourcePath(rel, exclusions) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		e := sourceEntry{Mode: unixMode(info.Mode())}
		switch mode := info.Mode(); {
		case mode&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			e.Kind, e.Value = 'L', []byte(target)
		case mode.IsDir():
			e.Kind = 'D'
		case mode.IsRegular():
			sum, err := fileDigest(path)
			if err != nil {
				return err
			}
			e.Kind, e.Value = 'F', sum
		default:
			e.Kind = 'O'
		}
		entries[rel] = e
		return nil
	})
	if err != nil {
		return sourceManifest{}, err
	}
	return sourceManifest{Entries: entries}, nil
}

func fileDigest(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}
