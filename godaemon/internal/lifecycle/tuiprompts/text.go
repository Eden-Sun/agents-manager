package tuiprompts

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

func lowerASCII(r rune) rune {
	if 'A' <= r && r <= 'Z' {
		return r + ('a' - 'A')
	}
	return r
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if lowerASCII(rune(a[i])) != lowerASCII(rune(b[i])) {
			return false
		}
	}
	return true
}

func isASCIIAlnum(r rune) bool {
	return ('0' <= r && r <= '9') || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z')
}

func isASCIIAlpha(r rune) bool {
	return ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z')
}

func isASCIIDigit(r rune) bool {
	return '0' <= r && r <= '9'
}

func byteIndexAfterRunes(s string, n int) int {
	i := 0
	for range n {
		if i >= len(s) {
			return len(s)
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return i
}

func splitLines(s string) []string {
	return composer.Lines(s)
}

func nonBlankLines(screen string) []string {
	var out []string
	for _, l := range splitLines(screen) {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

func tailOf[T any](xs []T, n int) []T {
	return xs[max(len(xs)-n, 0):]
}

func flatten(screen string) string {
	var b strings.Builder
	for _, c := range screen {
		if unicode.IsSpace(c) || strings.ContainsRune("│┌┐└┘─├┤┬┴┼▎▔", c) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(lowerASCII(c))
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func normLine(line string) string {
	var b strings.Builder
	for _, c := range line {
		if unicode.IsSpace(c) || strings.ContainsRune("│┌┐└┘─├┤┬┴┼╭╮╯╰▎▔", c) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(lowerASCII(c))
		}
	}
	joined := strings.Join(strings.Fields(b.String()), " ")
	joined = strings.TrimLeftFunc(joined, func(c rune) bool {
		return c == claude.NoticeMark || strings.ContainsRune("❯›»>*●•⏺⎿✻-— ✘⚠✔", c)
	})
	return strings.TrimSpace(joined)
}

func lineStartsWith(lines []string, prefix string) bool {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

func isSolidRule(line string) bool {
	t := strings.TrimSpace(line)
	if utf8.RuneCountInString(t) < 10 {
		return false
	}
	for _, c := range t {
		if c != '─' {
			return false
		}
	}
	return true
}

func isAgentOutputLine(line string) bool {
	t := strings.TrimLeftFunc(line, unicode.IsSpace)
	r, _ := utf8.DecodeRuneInString(t)
	return t != "" && (strings.ContainsRune("⏺●⎿✻", r) || r == claude.NoticeMark)
}

func menuRow(line string) (n int, cursor bool, ok bool) {
	body := strings.TrimLeftFunc(strings.TrimSpace(line), func(c rune) bool { return c == '│' || c == '┃' || c == '▎' })
	body = strings.TrimLeftFunc(body, unicode.IsSpace)
	if r, size := utf8.DecodeRuneInString(body); body != "" && (r == '❯' || r == '›' || r == '>') {
		cursor = true
		body = strings.TrimLeftFunc(body[size:], unicode.IsSpace)
	}
	digits := body[:len(body)-len(strings.TrimLeft(body, "0123456789"))]
	if digits == "" || len(digits) > 2 {
		return 0, false, false
	}
	rest := body[len(digits):]
	var label string
	switch {
	case strings.HasPrefix(rest, "."):
		label = rest[1:]
	case strings.HasPrefix(rest, ")"):
		label = rest[1:]
	default:
		return 0, false, false
	}
	if !strings.HasPrefix(label, " ") || strings.TrimSpace(label) == "" {
		return 0, false, false
	}
	v := 0
	for _, c := range digits {
		v = v*10 + int(c-'0')
	}
	return v, cursor, true
}
