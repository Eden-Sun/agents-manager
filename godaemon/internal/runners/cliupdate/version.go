package cliupdate

import (
	"slices"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func versionString(s string) (string, bool) {
	parts, ok := rstime.ParseVersion(s)
	if !ok {
		return "", false
	}
	out := make([]string, len(parts))
	for i, n := range parts {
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

func normalized(raw string) (string, bool) {
	if v, ok := cliVersionString(raw); ok {
		return v, true
	}
	return versionString(strings.TrimSpace(raw))
}

func compareVersions(a, b string) int {
	av, aok := rstime.ParseVersion(a)
	bv, bok := rstime.ParseVersion(b)
	switch {
	case !aok && !bok:
		return 0
	case !aok:
		return -1
	case !bok:
		return 1
	}
	return slices.Compare(av, bv)
}

func parses(s string) bool {
	_, ok := rstime.ParseVersion(s)
	return ok
}

func atLeast(a, b string) bool {
	return parses(a) && parses(b) && compareVersions(a, b) >= 0
}

func noticeVersions(notice string) []string {
	var out []string
	for _, t := range strings.FieldsFunc(notice, func(c rune) bool { return (c < '0' || c > '9') && c != '.' }) {
		if v, ok := versionString(t); ok {
			out = append(out, v)
		}
	}
	return out
}
