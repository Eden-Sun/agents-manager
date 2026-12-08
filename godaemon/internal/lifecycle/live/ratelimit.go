package live

import (
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

func normalizePickerLine(line string) string {
	var b strings.Builder
	for _, c := range line {
		if unicode.IsSpace(c) || strings.ContainsRune("│┌┐└┘─├┤┬┴┼╭╮╯╰▎▔", c) {
			b.WriteByte(' ')
		} else if 'A' <= c && c <= 'Z' {
			b.WriteRune(c + ('a' - 'A'))
		} else {
			b.WriteRune(c)
		}
	}
	joined := strings.Join(strings.Fields(b.String()), " ")
	return strings.TrimSpace(strings.TrimLeftFunc(joined, func(c rune) bool {
		return strings.ContainsRune("❯›»>*●•⏺⎿✻-— ", c)
	}))
}

func rateLimitFooterOpen(lines []string) bool {
	if len(lines) == 0 {
		return false
	}
	last := lines[len(lines)-1]
	if strings.HasPrefix(last, "enter select") && strings.Contains(last, "esc back") {
		return true
	}
	prev := lines[max(len(lines)-2, 0)]
	return strings.HasPrefix(prev, "enter select") && !strings.Contains(prev, "esc back") && last == "esc back"
}

func RateLimitSwitchPromptOpen(screen string) bool {
	const tailLines = 20
	var raw []string
	for _, l := range composer.Lines(screen) {
		if strings.TrimSpace(l) != "" {
			raw = append(raw, l)
		}
	}
	tail := raw[max(len(raw)-tailLines, 0):]
	lines := make([]string, 0, len(tail))
	for _, l := range tail {
		lines = append(lines, normalizePickerLine(l))
	}
	has := func(prefix string) bool {
		for _, l := range lines {
			if strings.HasPrefix(l, prefix) {
				return true
			}
		}
		return false
	}
	hasSwitch := false
	for _, l := range lines {
		if strings.HasPrefix(l, "switch to ") && strings.Contains(l, "for lower credit usage?") {
			hasSwitch = true
			break
		}
	}
	return has("approaching rate limits") &&
		hasSwitch &&
		has("1. switch to ") &&
		has("2. keep current model") &&
		has("3. keep current model (never show again)") &&
		rateLimitFooterOpen(lines)
}
