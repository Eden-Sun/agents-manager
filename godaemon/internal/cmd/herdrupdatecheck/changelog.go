package herdrupdatecheck

import (
	"sort"
	"strconv"
	"strings"
	"unicode"
)

type section struct {
	version string
	body    string
}

func parseVersion(s string) ([]uint64, bool) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return nil, false
	}
	tok := strings.TrimLeft(fields[0], "[")
	tok = strings.TrimRight(tok, "]")
	tok = strings.TrimLeft(tok, "v")
	parts := strings.Split(tok, ".")
	out := make([]uint64, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.ParseUint(strings.TrimPrefix(p, "+"), 10, 64)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

func versionString(s string) (string, bool) {
	parts, ok := parseVersion(s)
	if !ok {
		return "", false
	}
	strs := make([]string, len(parts))
	for i, n := range parts {
		strs[i] = strconv.FormatUint(n, 10)
	}
	return strings.Join(strs, "."), true
}

func compareVersions(a, b []uint64) int {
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

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if strings.HasSuffix(s, "\n") {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func headingRest(line string) (string, bool) {
	if rest, ok := strings.CutPrefix(line, "## "); ok {
		return rest, true
	}
	rest, ok := strings.CutPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "## ")
	if !ok {
		return "", false
	}
	if _, ok := versionString(strings.TrimSpace(rest)); !ok {
		return "", false
	}
	return rest, true
}

func parseChangelog(md string) []section {
	var out []section
	var version string
	var body []string
	active := false
	flush := func() {
		if active {
			out = append(out, section{version: version, body: strings.TrimSpace(strings.Join(body, "\n"))})
		}
	}
	for _, line := range splitLines(md) {
		if rest, ok := headingRest(line); ok {
			flush()
			body = nil
			version, active = versionString(strings.TrimSpace(rest))
			continue
		}
		if active {
			body = append(body, line)
		}
	}
	flush()
	return out
}

func pickSections(all []section, from, to []uint64) []section {
	found := false
	for _, s := range all {
		if v, ok := parseVersion(s.version); ok && compareVersions(v, to) == 0 && strings.TrimSpace(s.body) != "" {
			found = true
			break
		}
	}
	if !found {
		return nil
	}
	var picked []section
	for _, s := range all {
		v, ok := parseVersion(s.version)
		if !ok || compareVersions(v, to) > 0 || compareVersions(v, from) <= 0 {
			continue
		}
		picked = append(picked, s)
	}
	sort.SliceStable(picked, func(i, j int) bool {
		vi, _ := parseVersion(picked[i].version)
		vj, _ := parseVersion(picked[j].version)
		return compareVersions(vi, vj) > 0
	})
	return picked
}
