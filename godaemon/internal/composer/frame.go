package composer

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type frame struct {
	top, marker, column, bottom int
	upperEdge, lowerEdge        string
	rows                        []string
	draft                       string
}

func SameFrame(kind, before, after string) bool {
	a, ok := composerFrame(kind, before)
	if !ok {
		return false
	}
	b, ok := composerFrame(kind, after)
	return ok && a.top == b.top && a.marker == b.marker && a.column == b.column && a.bottom == b.bottom &&
		a.upperEdge == b.upperEdge && a.lowerEdge == b.lowerEdge && a.draft == b.draft && slices.Equal(a.rows, b.rows)
}

func composerFrame(kind, text string) (frame, bool) {
	var f frame
	lines := Lines(text)
	marker, ok := ComposerRowIdx(kind, lines)
	if !ok {
		return f, false
	}
	plain := make([]string, len(lines))
	for i, l := range lines {
		plain[i] = StripANSI(l)
	}
	rule := func(line string) bool {
		t := strings.TrimSpace(line)
		return t != "" && strings.Trim(t, "─━") == "" || kind == "agy" && IsAgyUsageRule(t)
	}
	above := func(pred func(string) bool) (int, bool) {
		for i := marker - 1; i >= 0; i-- {
			if pred(plain[i]) {
				return i, true
			}
		}
		return 0, false
	}
	below := func(pred func(string) bool) (int, bool) {
		for i := marker + 1; i < len(lines); i++ {
			if pred(plain[i]) {
				return i, true
			}
		}
		return len(lines), false
	}
	f.marker = marker
	switch {
	case strings.HasPrefix(strings.TrimLeftFunc(plain[marker], unicode.IsSpace), "│"):
		top, ok1 := above(func(l string) bool {
			t := strings.TrimSpace(l)
			return strings.HasPrefix(t, "╭") && strings.HasSuffix(t, "╮")
		})
		bottom, ok2 := below(IsBoxBottom)
		if !ok1 || !ok2 {
			return f, false
		}
		upper, ok1 := edge(plain[top], '╭', '╮')
		lower, ok2 := edge(plain[bottom], '╰', '╯')
		if !ok1 || !ok2 {
			return f, false
		}
		f.top, f.bottom, f.upperEdge, f.lowerEdge = top, bottom, upper, lower
	case kinds.Harness(kind) == "claude" || kind == "agy":
		top, ok1 := above(rule)
		bottom, ok2 := below(rule)
		if !ok1 || !ok2 {
			return f, false
		}
		f.top, f.bottom, f.upperEdge, f.lowerEdge = top, bottom, plain[top], plain[bottom]
	default:
		f.top = marker
		if kind == "codex" {
			f.bottom, _ = below(func(l string) bool { return strings.TrimSpace(l) != "" && !strings.HasPrefix(l, "  ") })
		} else {
			bottom, ok := below(func(l string) bool { return strings.TrimSpace(l) == "" })
			if !ok {
				return f, false
			}
			f.bottom = bottom
		}
	}
	var glyph rune
	switch kinds.Harness(kind) {
	case "codex":
		glyph = '›'
	case "agy":
		glyph = '>'
	case "claude", "grok":
		glyph = '❯'
	default:
		return f, false
	}
	f.column = slices.Index([]rune(plain[marker]), glyph)
	if f.column < 0 {
		return f, false
	}
	start := f.top
	if f.top != f.marker {
		start++
	}
	f.rows = lines[start:f.bottom]
	f.draft, ok = ComposerTextWhole(kind, text)
	return f, ok
}

func edge(line string, left, right rune) (string, bool) {
	chars := []rune(line)
	l := slices.Index(chars, left)
	r := -1
	for i, c := range chars {
		if c == right {
			r = i
		}
	}
	if l < 0 || r < 0 {
		return "", false
	}
	return strconv.Itoa(l) + ":" + strconv.Itoa(r), true
}
