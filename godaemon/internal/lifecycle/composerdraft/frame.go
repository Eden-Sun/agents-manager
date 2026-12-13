package composerdraft

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

type composerFrame struct {
	top, marker, column, bottom int
	upperEdge, lowerEdge        string
	rows                        []string
	draft                       string
}

func (a composerFrame) equal(b composerFrame) bool {
	return a.top == b.top && a.marker == b.marker && a.column == b.column && a.bottom == b.bottom &&
		a.upperEdge == b.upperEdge && a.lowerEdge == b.lowerEdge && a.draft == b.draft && slices.Equal(a.rows, b.rows)
}

func SameSnapshot(kind string, before, after Read) bool {
	if before.PaneID != after.PaneID || before.Source != after.Source || before.Format != after.Format {
		return false
	}
	a, ok := frameOf(kind, before.Text)
	if !ok {
		return false
	}
	b, ok := frameOf(kind, after.Text)
	return ok && a.equal(b)
}

func isRule(kind, line string) bool {
	t := strings.TrimFunc(line, unicode.IsSpace)
	if t == "" {
		return false
	}
	if kind == "agy" && composer.IsAgyUsageRule(t) {
		return true
	}
	for _, c := range t {
		if c != '─' && c != '━' {
			return false
		}
	}
	return true
}

func runeIndex(line string, want rune) int {
	i := 0
	for _, c := range line {
		if c == want {
			return i
		}
		i++
	}
	return -1
}

func runeLastIndex(line string, want rune) int {
	last, i := -1, 0
	for _, c := range line {
		if c == want {
			last = i
		}
		i++
	}
	return last
}

func edge(line string, left, right rune) (string, bool) {
	l, r := runeIndex(line, left), runeLastIndex(line, right)
	if l < 0 || r < 0 {
		return "", false
	}
	return strconv.Itoa(l) + ":" + strconv.Itoa(r), true
}

func frameOf(kind, text string) (composerFrame, bool) {
	lines := composer.Lines(text)
	marker, ok := composer.ComposerRowIdx(kind, lines)
	if !ok {
		return composerFrame{}, false
	}
	plain := make([]string, len(lines))
	for i, l := range lines {
		plain[i] = composer.StripANSI(l)
	}
	var top, bottom int
	var upper, lower string
	trimmed := func(i int) string { return strings.TrimFunc(plain[i], unicode.IsSpace) }
	switch {
	case strings.HasPrefix(strings.TrimLeftFunc(plain[marker], unicode.IsSpace), "│"):
		top = -1
		for i := marker - 1; i >= 0; i-- {
			if t := trimmed(i); strings.HasPrefix(t, "╭") && strings.HasSuffix(t, "╮") {
				top = i
				break
			}
		}
		bottom = -1
		for i := marker + 1; i < len(lines); i++ {
			if composer.IsBoxBottom(plain[i]) {
				bottom = i
				break
			}
		}
		if top < 0 || bottom < 0 {
			return composerFrame{}, false
		}
		var ok1, ok2 bool
		upper, ok1 = edge(plain[top], '╭', '╮')
		lower, ok2 = edge(plain[bottom], '╰', '╯')
		if !ok1 || !ok2 {
			return composerFrame{}, false
		}
	case kinds.Harness(kind) == "claude" || kind == "agy":
		top, bottom = -1, -1
		for i := marker - 1; i >= 0; i-- {
			if isRule(kind, plain[i]) {
				top = i
				break
			}
		}
		for i := marker + 1; i < len(lines); i++ {
			if isRule(kind, plain[i]) {
				bottom = i
				break
			}
		}
		if top < 0 || bottom < 0 {
			return composerFrame{}, false
		}
		upper, lower = plain[top], plain[bottom]
	default:
		top = marker
		bottom = -1
		if kind == "codex" {
			bottom = len(lines)
			for i := marker + 1; i < len(lines); i++ {
				if strings.TrimFunc(plain[i], unicode.IsSpace) != "" && !strings.HasPrefix(plain[i], "  ") {
					bottom = i
					break
				}
			}
		} else {
			for i := marker + 1; i < len(lines); i++ {
				if strings.TrimFunc(plain[i], unicode.IsSpace) == "" {
					bottom = i
					break
				}
			}
			if bottom < 0 {
				return composerFrame{}, false
			}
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
		return composerFrame{}, false
	}
	column := runeIndex(plain[marker], glyph)
	if column < 0 {
		return composerFrame{}, false
	}
	draft, ok := composer.ComposerTextWhole(kind, text)
	if !ok {
		return composerFrame{}, false
	}
	start := top
	if top != marker {
		start++
	}
	return composerFrame{
		top: top, marker: marker, column: column, bottom: bottom, upperEdge: upper, lowerEdge: lower,
		rows: slices.Clone(lines[start:bottom]), draft: draft,
	}, true
}
