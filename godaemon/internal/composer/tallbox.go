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
	want := dropSpace(sent)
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
	tail := ""
	for i := bottom - 1; i >= 0 && i >= bottom-1-TypedTail(sent); i-- {
		row := strings.TrimSpace(lines[i])
		boxStart := strings.HasPrefix(row, "❯")
		candidate := dropSpace(strings.TrimPrefix(row, "❯")) + tail
		if !strings.HasSuffix(want, candidate) {
			break
		}
		tail = candidate
		if boxStart {
			break
		}
	}
	return utf8.RuneCountInString(tail) >= tallBoxMinChars
}

func dropSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}
