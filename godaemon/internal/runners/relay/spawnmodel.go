package relay

import (
	"fmt"
	"slices"
	"strings"
)

var codexModelFamilies = [4]string{"astra", "sol", "terra", "luna"}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func asciiEqFold(a, b string) bool {
	return len(a) == len(b) && asciiLower(a) == asciiLower(b)
}

func isASCIIAlnum(c rune) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func spawnModelFamily(label string) string {
	for _, part := range strings.FieldsFunc(label, func(r rune) bool { return !isASCIIAlnum(r) }) {
		for _, f := range codexModelFamilies {
			if asciiEqFold(part, f) {
				return f
			}
		}
	}
	return ""
}

func spawnModelVersion(label string) []uint32 {
	rest, ok := strings.CutPrefix(asciiLower(label), "gpt-")
	if !ok {
		return nil
	}
	head := rest
	if i := strings.IndexAny(rest, "- "); i >= 0 {
		head = rest[:i]
	}
	var out []uint32
	for _, n := range strings.Split(head, ".") {
		v, ok := parseRustUint(n, 32)
		if !ok {
			return nil
		}
		out = append(out, uint32(v))
	}
	return out
}

func jsonStr(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func ResolveSpawnModel(snapshot any, requested string) (*string, error) {
	root, _ := snapshot.(map[string]any)
	raw, ok := root["models"].([]any)
	if !ok {
		return nil, nil
	}
	var models []map[string]any
	for _, m := range raw {
		if mm, ok := m.(map[string]any); ok {
			models = append(models, mm)
		} else {
			models = append(models, map[string]any{})
		}
	}
	alias := ""
	for _, f := range codexModelFamilies {
		if asciiEqFold(requested, f) {
			alias = f
			break
		}
	}
	previous := func(m map[string]any) bool {
		return strings.Contains(asciiLower(jsonStr(m, "description")), "previous generation")
	}
	familyOf := func(m map[string]any) string {
		if f := spawnModelFamily(jsonStr(m, "id")); f != "" {
			return f
		}
		return spawnModelFamily(jsonStr(m, "display_name"))
	}
	versionOf := func(m map[string]any) []uint32 {
		if v := spawnModelVersion(jsonStr(m, "id")); len(v) > 0 {
			return v
		}
		return spawnModelVersion(jsonStr(m, "display_name"))
	}
	var old map[string]any
	for _, m := range models {
		if id, ok := m["id"].(string); ok && id == requested && previous(m) {
			old = m
			break
		}
	}
	family := alias
	if family == "" && old != nil {
		family = familyOf(old)
	}
	if family == "" {
		return nil, nil
	}
	var oldVersion []uint32
	if old != nil {
		oldVersion = versionOf(old)
	}
	var best map[string]any
	var bestV []uint32
	bestDefault := false
	for _, m := range models {
		id, ok := m["id"].(string)
		if previous(m) || familyOf(m) != family || !ok || id == "" {
			continue
		}
		v := versionOf(m)
		if !(len(oldVersion) == 0 || len(v) == 0 || slices.Compare(v, oldVersion) > 0) {
			continue
		}
		def, _ := m["is_default"].(bool)
		c := slices.Compare(v, bestV)
		if best == nil || c > 0 || (c == 0 && (def || !bestDefault)) {
			best, bestV, bestDefault = m, v, def
		}
	}
	if best == nil {
		return nil, nil
	}
	latest := jsonStr(best, "id")
	switch {
	case alias != "":
		return &latest, nil
	case latest != requested:
		return nil, fmt.Errorf("模型 %s 是上一代，請改用現行模型 %s 或簡稱 %s。", requested, latest, family)
	}
	return nil, nil
}
