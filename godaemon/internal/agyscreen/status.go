package agyscreen

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

func stripANSI(s string) string { return composer.StripANSI(s) }

func isRule(line string) bool {
	t := strings.TrimSpace(stripANSI(line))
	if len([]rune(t)) < 20 {
		return false
	}
	if composer.IsAgyUsageRule(t) {
		return true
	}
	for _, c := range t {
		if c != '─' && c != '━' {
			return false
		}
	}
	return true
}

func isSpinner(c rune) bool {
	return '⠀' <= c && c <= '⣿'
}

func isTimerRow(t string) bool {
	t = strings.TrimLeftFunc(t, isSpinner)
	t = strings.TrimLeftFunc(t, unicode.IsSpace)
	label, rest, ok := strings.Cut(t, "...")
	if !ok {
		return false
	}
	labelOK := label != "" && 'A' <= label[0] && label[0] <= 'Z'
	for _, c := range label {
		if !(('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || c == ' ') {
			labelOK = false
		}
	}
	durations := strings.Fields(rest)
	if !labelOK || len(durations) == 0 {
		return false
	}
	for _, w := range durations {
		if !isDuration(w) {
			return false
		}
	}
	return true
}

func isDuration(w string) bool {
	n := w
	for _, suf := range []string{"ms", "h", "m", "s"} {
		if strings.HasSuffix(w, suf) {
			n = strings.TrimSuffix(w, suf)
			break
		}
	}
	if n == w || n == "" {
		return false
	}
	for _, c := range n {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func stepsProgress(t string) (done, total uint32, ok bool) {
	t = strings.TrimLeftFunc(t, func(c rune) bool {
		return unicode.IsSpace(c) || isSpinner(c) || strings.ContainsRune("●○└…⋮✓✗⊘•▸▶", c)
	})
	doneText, rest, found := strings.Cut(t, "/")
	if !found {
		return 0, 0, false
	}
	totalText := rest[:len(rest)-len(strings.TrimLeft(rest, "0123456789"))]
	after, hasSteps := strings.CutPrefix(rest[len(totalText):], " steps")
	if !hasSteps || (after != "" && !strings.HasPrefix(after, " ")) {
		return 0, 0, false
	}
	d, err := strconv.ParseUint(doneText, 10, 32)
	if err != nil {
		return 0, 0, false
	}
	tot, err := strconv.ParseUint(totalText, 10, 32)
	if err != nil {
		return 0, 0, false
	}
	return uint32(d), uint32(tot), true
}

func IsProgressLine(line string) bool {
	t := strings.TrimSpace(stripANSI(line))
	if isTimerRow(t) {
		return true
	}
	if _, _, ok := stepsProgress(t); ok {
		return true
	}
	return strings.HasPrefix(t, "⋮") && (strings.HasSuffix(t, " earlier") || strings.HasSuffix(t, " more"))
}

func isNumberedStep(t string) bool {
	t = strings.TrimLeftFunc(t, func(c rune) bool {
		return unicode.IsSpace(c) || strings.ContainsRune(">❯›", c)
	})
	digits := len(t) - len(strings.TrimLeft(t, "0123456789"))
	if digits < 1 || digits > 2 {
		return false
	}
	rest := t[digits:]
	if !strings.HasPrefix(rest, ".") && !strings.HasPrefix(rest, ")") {
		return false
	}
	return strings.HasPrefix(rest[1:], " ")
}

func isStatusRow(line string) bool {
	t := strings.TrimSpace(stripANSI(line))
	if IsProgressLine(t) || isNumberedStep(t) {
		return true
	}
	first, _ := utf8.DecodeRuneInString(t)
	switch {
	case strings.ContainsRune("●○└…✓✗⊘•▸▶", first), isSpinner(first):
		return true
	}
	return strings.HasPrefix(t, "[x]") || strings.HasPrefix(t, "[X]") || strings.HasPrefix(t, "[ ]")
}

func isBusyMarker(line string) bool {
	t := strings.TrimSpace(stripANSI(line))
	if isTimerRow(t) || strings.HasPrefix(t, "○ Running (") {
		return true
	}
	done, total, ok := stepsProgress(t)
	return ok && done < total
}

func StatusBlockStart(lines []string, top int) (int, bool) {
	start := -1
	marker := false
	for i := top - 1; i >= 0; i-- {
		if strings.TrimSpace(stripANSI(lines[i])) == "" {
			continue
		}
		if !isStatusRow(lines[i]) {
			break
		}
		marker = marker || isBusyMarker(lines[i])
		start = i
	}
	return start, marker && start >= 0
}

func StatusBlockRange(screen string) (start, end int, ok bool) {
	lines := composer.Lines(screen)
	var rules []int
	for i, l := range lines {
		if isRule(l) {
			rules = append(rules, i)
		}
	}
	if len(rules) < 2 {
		return 0, 0, false
	}
	top := rules[len(rules)-2]
	s, found := StatusBlockStart(lines, top)
	if !found {
		return 0, 0, false
	}
	return s, top, true
}
