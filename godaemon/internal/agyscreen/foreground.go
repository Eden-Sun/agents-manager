package agyscreen

import (
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

func isComposerRow(line string) bool {
	cleaned := stripANSI(line)
	t := strings.TrimSpace(cleaned)
	if rest, ok := strings.CutPrefix(t, ">"); ok {
		after := strings.TrimSpace(rest)
		return after == "" || composer.IsAgyPlaceholder(after)
	}
	n := 0
	var first rune
	for _, c := range cleaned {
		if unicode.IsSpace(c) || strings.ContainsRune("│┃╭╮╰╯─━▔", c) {
			continue
		}
		n++
		if n > 1 {
			return false
		}
		first = c
	}
	return n == 1 && first == '>'
}

func ForegroundBusy(screen string) bool {
	lines := composer.Lines(screen)
	row := -1
	for i, l := range lines {
		if isComposerRow(l) {
			row = i
		}
	}
	if row < 0 {
		return false
	}
	top := -1
	for i := range row {
		if isRule(lines[i]) {
			top = i
		}
	}
	if top < 0 {
		return false
	}
	return foregroundIndicator(lines, top, lines[row+1:])
}
