package agyscreen

import (
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

type EscResult int

const (
	EscUnreadable EscResult = iota
	EscInterrupted
	EscIdle
	EscStillRunning
)

func isTaskList(rows []string) bool {
	seen := false
	for _, l := range rows {
		t := strings.TrimSpace(stripANSI(l))
		if t == "" {
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(t, ">")), "●") {
			return false
		}
		seen = true
	}
	return seen
}

func AfterEsc(screen string) EscResult {
	lines := composer.Lines(screen)
	var rules []int
	for i, l := range lines {
		if isRule(l) {
			rules = append(rules, i)
		}
	}
	n := len(rules)
	if n < 2 {
		return EscUnreadable
	}
	top := rules[n-2]
	if n >= 3 && isTaskList(lines[rules[n-2]+1:rules[n-1]]) {
		top = rules[n-3]
	}
	seen := 0
	for i := top - 1; i >= 0 && seen < 3; i-- {
		t := strings.TrimSpace(stripANSI(lines[i]))
		if t == "" {
			continue
		}
		seen++
		if seen == 1 && strings.HasPrefix(t, "⎿") && strings.Contains(t, "Interrupted") {
			return EscInterrupted
		}
		if first, _ := utf8.DecodeRuneInString(t); isSpinner(first) {
			return EscStillRunning
		}
	}
	for _, l := range lines[rules[n-1]+1:] {
		if mentions(l, "esc to cancel") {
			return EscStillRunning
		}
	}
	return EscIdle
}
