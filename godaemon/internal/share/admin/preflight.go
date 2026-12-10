package admin

import (
	"errors"
	"strings"
)

var (
	ErrPreflightUnreachable = errors.New("share host unreachable")
	ErrManagedSettings      = errors.New("remote claude managed settings present")
	ErrManagedUnknown       = errors.New("remote claude managed settings state unknown")
)

type ClaudeTooOldError struct {
	Found string
	Why   string
}

func (e *ClaudeTooOldError) Error() string { return "remote claude too old: " + e.Found }

func ParseClaudeVersion(out string) (string, bool) {
	for _, w := range strings.FieldsFunc(out, isRustWhitespace) {
		w = strings.TrimFunc(w, func(r rune) bool { return !(r >= '0' && r <= '9') && r != '.' })
		parts := strings.Split(w, ".")
		if len(parts) < 2 {
			continue
		}
		good := true
		for _, p := range parts {
			if p == "" {
				good = false
				break
			}
			for i := 0; i < len(p); i++ {
				if p[i] < '0' || p[i] > '9' {
					good = false
				}
			}
		}
		if good {
			return w, true
		}
	}
	return "", false
}

func parseVersionParts(s string) ([]uint64, bool) {
	out := []uint64{}
	for _, p := range strings.Split(s, ".") {
		v, ok := parseU64(p)
		if !ok {
			return nil, false
		}
		out = append(out, v)
	}
	return out, true
}

func VersionAtLeast(found, min string) bool {
	f, ok1 := parseVersionParts(found)
	m, ok2 := parseVersionParts(min)
	if !ok1 || !ok2 {
		return false
	}
	n := max(len(f), len(m))
	for i := 0; i < n; i++ {
		var a, b uint64
		if i < len(f) {
			a = f[i]
		}
		if i < len(m) {
			b = m[i]
		}
		if a != b {
			return a > b
		}
	}
	return true
}

func rustLinesOf(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	last := len(lines) - 1
	if lines[last] == "" {
		lines = lines[:last]
	}
	for i := range lines {
		if i < last {
			lines[i] = strings.TrimSuffix(lines[i], "\r")
		}
	}
	return lines
}

func classifyClaudeVersion(ver string) (string, string) {
	lines := rustLinesOf(strings.TrimRight(ver, "\n"))
	switch {
	case len(lines) == 0:
		return "", "輸出是空的"
	case len(lines) == 1 && trimUnicode(lines[0]) == "NOCLAUDE":
		return "", "遠端找不到 claude"
	case len(lines) == 1:
		if v, ok := ParseClaudeVersion(lines[0]); ok {
			return v, ""
		}
		return "", "輸出不是版本號"
	}
	return "", "輸出有多行（遠端 shell 可能印了 banner 或提示，分不出哪一行是版本）"
}

func classifyManaged(out string) error {
	for _, l := range rustLinesOf(out) {
		if _, v, ok := strings.Cut(l, "AM_MS="); ok {
			switch trimUnicode(v) {
			case "NONE":
				return nil
			case "FOUND":
				return ErrManagedSettings
			}
			return ErrManagedUnknown
		}
	}
	return ErrManagedUnknown
}
