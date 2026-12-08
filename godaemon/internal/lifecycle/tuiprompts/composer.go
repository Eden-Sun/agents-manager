package tuiprompts

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudemode"
)

func stripComposerDecor(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsSpace(c) || strings.ContainsRune("│┃╭╮╰╯─━▔", c) {
			return -1
		}
		return c
	}, s)
}

func ComposerIsIdle(lines []string) bool {
	for _, l := range lines {
		rest := stripComposerDecor(l)
		r, size := utf8.DecodeRuneInString(rest)
		if (r == '❯' || r == '›') && size > 0 && size == len(rest) {
			return true
		}
	}
	return false
}

func isComposerRule(line string) bool {
	if r, _ := utf8.DecodeRuneInString(line); line != "" && unicode.IsSpace(r) {
		return false
	}
	t := strings.TrimSpace(line)
	if utf8.RuneCountInString(t) < 10 {
		return false
	}
	for _, c := range t {
		if !strings.ContainsRune("─━╭╮╰╯", c) {
			return false
		}
	}
	return true
}

func cursorText(line string) (string, bool) {
	body := strings.Map(func(c rune) rune {
		if c == '│' || c == '┃' {
			return -1
		}
		return c
	}, line)
	body = strings.TrimLeftFunc(body, unicode.IsSpace)
	r, size := utf8.DecodeRuneInString(body)
	if body == "" || (r != '❯' && r != '›') {
		return "", false
	}
	return strings.TrimSpace(body[size:]), true
}

func ComposerRegion(lines []string) (lo, hi int, ok bool) {
	var rules []int
	for i, l := range lines {
		if isComposerRule(l) {
			rules = append(rules, i)
		}
	}
	for p := len(rules) - 2; p >= 0; p-- {
		top, bottom := rules[p], rules[p+1]
		if bottom <= top+1 {
			continue
		}
		first, isCursor := cursorText(lines[top+1])
		if !isCursor {
			continue
		}
		if _, _, isRow := menuRow(lines[top+1]); isRow && first != "" && isASCIIDigit(rune(first[0])) {
			continue
		}
		return top + 1, bottom, true
	}
	return 0, 0, false
}

func DialogView(screen string) string {
	lines := splitLines(screen)
	lo, hi, ok := ComposerRegion(lines)
	if !ok {
		return screen
	}
	filled := false
	for i, l := range lines[lo:hi] {
		if i == 0 {
			if t, _ := cursorText(l); t != "" {
				filled = true
			}
		} else if strings.TrimSpace(l) != "" {
			filled = true
		}
	}
	if !filled {
		return screen
	}
	var b strings.Builder
	for i, l := range lines {
		if i >= lo && i < hi {
			b.WriteString("·")
		} else {
			b.WriteString(l)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func isOptionRow(line string) bool {
	found := false
	for _, p := range surveyOptions(line) {
		found = found || p
	}
	if !found {
		return false
	}
	rest := flatten(line)
	for n, label := range surveyLabels {
		for _, sep := range []string{" ", ""} {
			rest = strings.ReplaceAll(rest, strconv.Itoa(n)+":"+sep+label, " ")
		}
	}
	return utf8.RuneCountInString(strings.Join(strings.Fields(rest), "")) <= 8
}

func composerRowBelow(below []string) (string, bool) {
	for _, l := range below {
		if claudemode.IsModeRow(l) {
			continue
		}
		if rest := stripComposerDecor(l); rest != "" {
			return rest, true
		}
	}
	return "", false
}

func sitsOnEmptyComposer(below []string) bool {
	rest, ok := composerRowBelow(below)
	return ok && (rest == "❯" || rest == "›" || rest == ">")
}
