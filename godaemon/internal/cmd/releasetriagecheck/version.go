package releasetriagecheck

import (
	"strconv"
	"strings"
)

type ver struct {
	parts []uint64
	ok    bool
}

func parseVer(s string) ver {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ver{}
	}
	tok := strings.TrimLeft(fields[0], "[")
	tok = strings.TrimRight(tok, "]")
	tok = strings.TrimLeft(tok, "v")
	raw := strings.Split(tok, ".")
	parts := make([]uint64, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimPrefix(p, "+")
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return ver{}
		}
		parts = append(parts, n)
	}
	return ver{parts: parts, ok: true}
}

func cmpVer(a, b ver) int {
	switch {
	case !a.ok && !b.ok:
		return 0
	case !a.ok:
		return -1
	case !b.ok:
		return 1
	}
	for i := 0; i < len(a.parts) && i < len(b.parts); i++ {
		if a.parts[i] != b.parts[i] {
			if a.parts[i] < b.parts[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(a.parts) < len(b.parts):
		return -1
	case len(a.parts) > len(b.parts):
		return 1
	}
	return 0
}

func versionString(s string) (string, bool) {
	v := parseVer(s)
	if !v.ok {
		return "", false
	}
	out := make([]string, len(v.parts))
	for i, n := range v.parts {
		out[i] = strconv.FormatUint(n, 10)
	}
	return strings.Join(out, "."), true
}

func cliVersionString(line string) (string, bool) {
	for _, t := range strings.Fields(line) {
		if !strings.Contains(t, ".") {
			continue
		}
		if v, ok := versionString(t); ok {
			return v, true
		}
	}
	return "", false
}
