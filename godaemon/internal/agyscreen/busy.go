package agyscreen

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

func isTaskRunningRow(line string) bool {
	rest, ok := strings.CutPrefix(strings.TrimSpace(stripANSI(line)), "●")
	if !ok {
		return false
	}
	rest, ok = strings.CutPrefix(strings.TrimSpace(rest), "[")
	if !ok {
		return false
	}
	clock, tail, ok := strings.Cut(rest, "]")
	if !ok || len(clock) != 8 {
		return false
	}
	for i := range 8 {
		if i == 2 || i == 5 {
			if clock[i] != ':' {
				return false
			}
		} else if clock[i] < '0' || clock[i] > '9' {
			return false
		}
	}
	return strings.HasSuffix(strings.TrimSpace(tail), "running")
}

func mentions(line, needle string) bool {
	return strings.Contains(strings.ToLower(stripANSI(line)), needle)
}

func foregroundIndicator(lines []string, top int, below []string) bool {
	for _, l := range below {
		if mentions(l, "esc to cancel") {
			return true
		}
	}
	start, ok := StatusBlockStart(lines, top)
	if !ok {
		return false
	}
	for _, l := range append(append([]string{}, lines[start:top]...), below...) {
		if mentions(l, "interrupted") {
			return false
		}
	}
	return true
}

func IsBusy(screen string) bool {
	lines := composer.Lines(screen)
	var rules []int
	for i, l := range lines {
		if isRule(l) {
			rules = append(rules, i)
		}
	}
	if len(rules) < 2 {
		return false
	}
	top, bottom := rules[len(rules)-2], rules[len(rules)-1]
	below := lines[bottom+1:]
	for _, l := range below {
		if isTaskRunningRow(l) {
			return true
		}
	}
	return foregroundIndicator(lines, top, below)
}
