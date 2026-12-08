package classify

import (
	"strings"
	"unicode"
)

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func isASCIIDigit(r rune) bool {
	return '0' <= r && r <= '9'
}

func isASCIIAlnum(r rune) bool {
	return isASCIIDigit(r) || isASCIIAlpha(r)
}

func isASCIIAlpha(r rune) bool {
	return ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z')
}

func lines(s string) []string {
	out := strings.Split(s, "\n")
	if n := len(out); n > 0 && out[n-1] == "" {
		out = out[:n-1]
	}
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out
}

func stripWarning(s string) string {
	return strings.TrimLeftFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '⚠' })
}

func isTokenCount(s string) bool {
	head, ok := strings.CutSuffix(s, " tokens")
	if !ok {
		head, ok = strings.CutSuffix(s, " token")
	}
	if !ok || head == "" {
		return false
	}
	for _, c := range head {
		if !(isASCIIDigit(c) || c == ',' || c == '.' || c == 'k' || c == 'K') {
			return false
		}
	}
	return true
}
