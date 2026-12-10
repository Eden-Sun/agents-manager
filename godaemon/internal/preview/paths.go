package preview

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func joinPath(dir, name string) string {
	if strings.HasPrefix(name, "/") {
		return name
	}
	if dir == "" {
		return name
	}
	if strings.HasSuffix(dir, "/") {
		return dir + name
	}
	return dir + "/" + name
}

func components(p string) (bool, []string) {
	abs := strings.HasPrefix(p, "/")
	var out []string
	for i, c := range strings.Split(p, "/") {
		if c == "" || (c == "." && (i > 0 || abs)) {
			continue
		}
		out = append(out, c)
	}
	return abs, out
}

func pathEq(a, b string) bool {
	return comparePath(a, b) == 0
}

func comparePath(a, b string) int {
	aa, ac := components(a)
	ba, bc := components(b)
	if aa != ba {
		if aa {
			return -1
		}
		return 1
	}
	for i := 0; i < len(ac) && i < len(bc); i++ {
		if c := strings.Compare(ac[i], bc[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(ac) < len(bc):
		return -1
	case len(ac) > len(bc):
		return 1
	}
	return 0
}

func fileName(p string) (string, bool) {
	_, cs := components(p)
	if len(cs) == 0 {
		return "", false
	}
	last := cs[len(cs)-1]
	if last == ".." || last == "." {
		return "", false
	}
	return last, true
}

func parentPath(p string) (string, bool) {
	abs, cs := components(p)
	if len(cs) == 0 {
		return "", false
	}
	rest := strings.Join(cs[:len(cs)-1], "/")
	if abs {
		return "/" + rest, true
	}
	return rest, true
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	for i, l := range parts {
		parts[i] = strings.TrimSuffix(l, "\r")
	}
	return parts
}

func parseUint(s string, bits int) (uint64, bool) {
	s = strings.TrimPrefix(s, "+")
	if s == "" || s[0] == '+' || s[0] == '-' {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, bits)
	return v, err == nil
}

func parseU16(s string) (uint16, bool) {
	v, ok := parseUint(s, 16)
	return uint16(v), ok
}

func parseI32(s string) (int32, bool) {
	v, err := strconv.ParseInt(s, 10, 32)
	return int32(v), err == nil
}

func isRustWhitespace(r rune) bool {
	return unicode.IsSpace(r)
}

func firstRune(s string) (rune, int) {
	if s == "" {
		return 0, 0
	}
	return utf8.DecodeRuneInString(s)
}

func utf8Valid(b []byte) bool {
	return utf8.Valid(b)
}
