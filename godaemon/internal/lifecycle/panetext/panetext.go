package panetext

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func ClaudeStrips(c rune) bool {
	e := uint32(c)
	if e < 160 {
		return (e < 32 && e != 9 && e != 10) || e >= 127
	}
	if e < 8192 {
		switch e {
		case 173, 847, 1564, 4447, 4448, 6068, 6069:
			return true
		}
		return e >= 6155 && e <= 6159
	}
	if e < 65536 {
		return (e >= 8203 && e <= 8207) ||
			(e >= 8232 && e <= 8238) ||
			(e >= 8288 && e <= 8303) ||
			e == 12644 ||
			(e >= 65024 && e <= 65039) ||
			e == 65279 ||
			e == 65440 ||
			(e >= 65520 && e <= 65531)
	}
	return e == 69759 ||
		(e >= 78896 && e <= 78911) ||
		e == 94180 ||
		(e >= 113824 && e <= 113827) ||
		(e >= 119155 && e <= 119162) ||
		(e >= 917504 && e <= 921599)
}

func lineBreak(c rune) bool {
	switch c {
	case '\u000b', '\u000c', '\r', '\u0085', ' ', ' ':
		return true
	}
	return false
}

func ForPane(kind, text string) string {
	if kinds.Harness(kind) == "claude" {
		return cleanForClaude(text)
	}
	return text
}

func NothingLeft(original, cleaned string) bool {
	return strings.TrimSpace(original) != "" && strings.TrimSpace(cleaned) == ""
}

func InvisibleReviewNotice(screen string) bool {
	for _, l := range strings.Split(screen, "\n") {
		if l = strings.ToLower(l); strings.Contains(l, "invisible character") && strings.Contains(l, "review and press enter to send") {
			return true
		}
	}
	return false
}

func cleanForClaude(text string) string {
	rs := []rune(text)
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(rs); {
		c := rs[i]
		i++
		switch {
		case c == 0x1b:
			i = skipEscape(rs, i)
		case c == 0x9b:
			i = skipCSI(rs, i)
		case c == 0x9d:
			i = skipString(rs, i)
		case c == '\r' && i < len(rs) && rs[i] == '\n':
		case lineBreak(c):
			b.WriteByte('\n')
		case ClaudeStrips(c):
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

func skipEscape(rs []rune, i int) int {
	if i >= len(rs) {
		return i
	}
	c := rs[i]
	i++
	switch c {
	case '[':
		return skipCSI(rs, i)
	case ']', 'P', 'X', '^', '_':
		return skipString(rs, i)
	}
	return i
}

func skipCSI(rs []rune, i int) int {
	for i < len(rs) {
		c := rs[i]
		i++
		if c >= 0x40 && c <= 0x7e {
			break
		}
	}
	return i
}

func skipString(rs []rune, i int) int {
	for i < len(rs) {
		c := rs[i]
		i++
		switch c {
		case 0x07, 0x9c:
			return i
		case 0x1b:
			if i < len(rs) && rs[i] == '\\' {
				i++
			}
			return i
		}
	}
	return i
}
