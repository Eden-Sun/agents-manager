package runaux

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	lastKnownDir      = "models-last"
	maxLastKnownBytes = 16 << 20
)

func safePart(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r < 0x80 && (r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '.' || r == '-') {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	clean := b.String()
	if clean == raw && clean != "" && clean != "." && clean != ".." {
		return clean
	}
	h := uint64(0xcbf29ce484222325)
	for i := 0; i < len(raw); i++ {
		h = (h ^ uint64(raw[i])) * 0x100000001b3
	}
	return fmt.Sprintf("%s~%016x", strings.TrimLeft(clean, "."), h)
}

func lastKnownIdentityPart(kind string, identity *string) string {
	switch {
	case identity != nil && !tools.IsBuiltinDefaultIdentity(kind, *identity):
		return safePart(*identity)
	case kind == "agy":
		return tools.AgyDefaultIdentity
	default:
		return safePart("")
	}
}

func lastKnownPath(dataDir, host, kind string, identity *string) string {
	name := safePart(host) + "-" + safePart(kind) + "-" + lastKnownIdentityPart(kind, identity) + ".json"
	return filepath.Join(dataDir, lastKnownDir, name)
}

func (m *Models) migrateAgyDefaultLastKnown(ctx context.Context) {
	dir := filepath.Join(m.DataDir, lastKnownDir)
	entries, err := m.Files.ReadDir(ctx, dir)
	if err != nil {
		return
	}
	legacy := "-agy-" + safePart("") + ".json"
	for _, e := range entries {
		head, ok := strings.CutSuffix(e.Name(), legacy)
		if !ok {
			continue
		}
		from := filepath.Join(dir, e.Name())
		target := filepath.Join(dir, head+"-agy-"+tools.AgyDefaultIdentity+".json")
		if _, err := m.Files.Stat(ctx, target); err == nil {
			_ = m.Files.Remove(ctx, from)
			continue
		}
		_ = m.Files.Rename(ctx, from, target)
	}
}

func (m *Models) saveLastKnown(ctx context.Context, host, kind string, identity *string, v map[string]any) {
	if kind == "agy" {
		m.migrateAgyDefaultLastKnown(ctx)
	}
	path := lastKnownPath(m.DataDir, host, kind, identity)
	if err := m.Files.MkdirAll(ctx, filepath.Dir(path), 0o777); err != nil {
		return
	}
	text, err := encodeJSON(v)
	if err != nil {
		return
	}
	_ = m.Files.WriteFileAtomic(ctx, path, []byte(text), fs.FileMode(0o600))
}

func (m *Models) readLastKnownFile(ctx context.Context, path string) (map[string]any, bool) {
	data, err := m.Files.ReadFile(ctx, path, maxLastKnownBytes)
	if err != nil {
		return nil, false
	}
	v, ok := decodeJSON(string(data))
	if !ok {
		return nil, false
	}
	vm, ok := asMap(v)
	return vm, ok
}

func hasModels(v map[string]any) bool {
	list, ok := v["models"].([]any)
	return ok && len(list) > 0
}

func (m *Models) loadLastKnown(ctx context.Context, host, kind string, identity *string) (map[string]any, bool) {
	v, ok := m.readLastKnownFile(ctx, lastKnownPath(m.DataDir, host, kind, identity))
	if !ok || !hasModels(v) {
		return nil, false
	}
	v["stale"] = true
	return v, true
}

func (m *Models) loadAgySibling(ctx context.Context, host string, identity *string) (map[string]any, bool) {
	dir := filepath.Join(m.DataDir, lastKnownDir)
	entries, err := m.Files.ReadDir(ctx, dir)
	if err != nil {
		return nil, false
	}
	suffix := "-agy-" + lastKnownIdentityPart("agy", identity) + ".json"
	var best map[string]any
	bestAt := ""
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), suffix) {
			continue
		}
		v, ok := m.readLastKnownFile(ctx, filepath.Join(dir, e.Name()))
		if !ok {
			continue
		}
		other, _ := v["host"].(string)
		if kindOf(v) != "agy" || other == "" || other == host || !hasModels(v) {
			continue
		}
		at, _ := v["fetched_at"].(string)
		if best == nil || at > bestAt {
			best, bestAt = v, at
		}
	}
	if best == nil {
		return nil, false
	}
	best["source_host"] = best["host"]
	best["host"] = host
	best["source"] = "other-host"
	best["stale"] = true
	return best, true
}

func kindOf(v map[string]any) string {
	s, _ := v["kind"].(string)
	return s
}

func (m *Models) fallbackLastKnown(ctx context.Context, host, kind string, identity *string) (map[string]any, bool) {
	if kind == "agy" {
		m.migrateAgyDefaultLastKnown(ctx)
	}
	if v, ok := m.loadLastKnown(ctx, host, kind, identity); ok {
		return v, true
	}
	if kind == "agy" {
		return m.loadAgySibling(ctx, host, identity)
	}
	return nil, false
}
