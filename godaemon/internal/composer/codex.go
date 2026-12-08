package composer

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type visibleChar struct {
	ch     rune
	at     int
	column int
}

type span struct{ lo, hi uint32 }

var zeroWidthSpans = []span{
	{0x0300, 0x036F}, {0x1AB0, 0x1AFF}, {0x1DC0, 0x1DFF}, {0x20D0, 0x20FF},
	{0xFE00, 0xFE0F}, {0xFE20, 0xFE2F}, {0xE0100, 0xE01EF},
}

var wideSpans = []span{
	{0x1100, 0x115F}, {0x2329, 0x232A}, {0x2E80, 0xA4CF}, {0xAC00, 0xD7A3},
	{0xF900, 0xFAFF}, {0xFE10, 0xFE19}, {0xFE30, 0xFE6F}, {0xFF00, 0xFF60},
	{0xFFE0, 0xFFE6}, {0x1F300, 0x1FAFF}, {0x20000, 0x3FFFD},
}

func inSpans(c uint32, spans []span) bool {
	for _, s := range spans {
		if c >= s.lo && c <= s.hi {
			return true
		}
	}
	return false
}

func terminalCellWidth(ch rune) int {
	c := uint32(ch)
	switch {
	case inSpans(c, zeroWidthSpans):
		return 0
	case inSpans(c, wideSpans):
		return 2
	}
	return 1
}

func visibleCharsWithColumns(row string) []visibleChar {
	var out []visibleChar
	at, column := 0, 0
	for at < len(row) {
		ch, size := utf8.DecodeRuneInString(row[at:])
		if ch == '\x1b' {
			next := at + size
			if strings.HasPrefix(row[next:], "[") {
				at = next + 1
				for at < len(row) {
					control, cs := utf8.DecodeRuneInString(row[at:])
					at += cs
					if control >= '@' && control <= '~' {
						break
					}
				}
			} else {
				at = next
				if at < len(row) {
					_, cs := utf8.DecodeRuneInString(row[at:])
					at += cs
				}
			}
			continue
		}
		width := terminalCellWidth(ch)
		if ch != '\r' {
			out = append(out, visibleChar{ch: ch, at: at, column: column})
		}
		column += width
		at += size
	}
	return out
}

func absDiff(a, b int) int {
	if a > b {
		return a - b
	}
	return b - a
}

func CodexMainConversation(screen string) string {
	rows := make([][]visibleChar, 0)
	for _, l := range Lines(screen) {
		rows = append(rows, visibleCharsWithColumns(l))
	}
	counts := map[int]int{}
	for _, row := range rows {
		for _, v := range row {
			if v.ch == '│' && v.column >= 24 {
				counts[v.column]++
			}
		}
	}
	divider, count, found := 0, 0, false
	for col, n := range counts {
		if !found || n > count || (n == count && col < divider) {
			divider, count, found = col, n, true
		}
	}
	if !found || count < max(8, len(rows)/4) {
		return screen
	}
	header := false
	for _, row := range rows[:min(5, len(rows))] {
		for i, v := range row {
			if v.ch != '│' || absDiff(v.column, divider) > 12 {
				continue
			}
			hasPlus, hasText := false, false
			for _, r := range row[i+1:] {
				hasPlus = hasPlus || r.ch == '+'
				hasText = hasText || !unicode.IsSpace(r.ch)
			}
			header = header || (hasPlus && hasText)
		}
	}
	if !header {
		return screen
	}
	var b strings.Builder
	for i, l := range strings.Split(screen, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		cut, best := -1, -1
		for _, v := range visibleCharsWithColumns(l) {
			d := absDiff(v.column, divider)
			if v.ch != '│' || d > 12 {
				continue
			}
			if best < 0 || d < best {
				best, cut = d, v.at
			}
		}
		if cut >= 0 {
			b.WriteString(l[:cut])
		} else {
			b.WriteString(l)
		}
	}
	return b.String()
}

func looksLikeCodexFooter(row string) bool {
	t := strings.TrimSpace(row)
	return strings.Contains(t, " · ") || (strings.Contains(t, "Context") && strings.Contains(t, "% used"))
}

func CodexBoundary(lines []string, composer int) int {
	for i := composer + 1; i < len(lines); i++ {
		row := StripANSI(lines[i])
		if looksLikeCodexFooter(row) {
			if p := i - 1; p > composer && strings.TrimSpace(StripANSI(lines[p])) == "" {
				return p
			}
			return i
		}
		if strings.TrimSpace(row) != "" && !strings.HasPrefix(row, "  ") {
			return i
		}
	}
	return len(lines)
}

func CodexComposerRow(lines []string) (int, bool) {
	n := len(lines)
	for idx := n - 1; idx >= max(n-windowRowsMax, 0); idx-- {
		if !strings.HasPrefix(StripANSI(lines[idx]), "›") {
			continue
		}
		if boundary := CodexBoundary(lines, idx); boundary < n && strings.HasPrefix(StripANSI(lines[boundary]), "•") {
			continue
		}
		return idx, true
	}
	return 0, false
}
