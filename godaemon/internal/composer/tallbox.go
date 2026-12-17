package composer

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

const tallBoxMinChars = 40

func TallBoxHoldsTail(kind, screen, sent string) bool {
	if kinds.Harness(kind) != "claude" || sent == "" {
		return false
	}
	lines := Lines(StripANSI(screen))
	bottom := -1
	for i := len(lines) - 1; i >= max(len(lines)-ComposerTailRows, 0); i-- {
		if IsRuleRow(strings.TrimSpace(lines[i])) {
			bottom = i
			break
		}
	}
	if bottom < 1 {
		return false
	}
	var visible strings.Builder
	for _, l := range lines[:bottom] {
		t := strings.TrimSpace(l)
		if IsRuleRow(t) || strings.HasPrefix(t, "❯") {
			return false
		}
		visible.WriteString(t)
	}
	tail := dropSpace(visible.String())
	return utf8.RuneCountInString(tail) >= tallBoxMinChars && strings.HasSuffix(dropSpace(sent), tail)
}

func dropSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}
