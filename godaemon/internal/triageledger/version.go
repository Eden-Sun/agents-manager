package triageledger

import (
	"strconv"
	"strings"
)

func ParseVersion(s string) ([]uint64, bool) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return nil, false
	}
	tok := strings.TrimLeft(strings.TrimRight(strings.TrimLeft(fields[0], "["), "]"), "v")
	parts := strings.Split(tok, ".")
	out := make([]uint64, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, len(out) > 0
}

func VersionString(s string) (string, bool) {
	parts, ok := ParseVersion(s)
	if !ok {
		return "", false
	}
	strs := make([]string, len(parts))
	for i, n := range parts {
		strs[i] = strconv.FormatUint(n, 10)
	}
	return strings.Join(strs, "."), true
}

func compareVersions(a, b []uint64, aok, bok bool) int {
	switch {
	case !aok && !bok:
		return 0
	case !aok:
		return -1
	case !bok:
		return 1
	}
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return 0
}
