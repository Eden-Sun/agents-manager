package screen

import (
	"strings"
	"unicode"
)

func GrokLimitHitLine(line string) (string, bool) {
	s := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "┃│▌|"))
	low := strings.Map(lowerASCII, s)
	if isGrokLimitTitle(low) || isGrokBalanceLine(low) {
		return s, true
	}
	return "", false
}

func isGrokBalanceLine(low string) bool {
	return strings.HasPrefix(low, "turn failed:") && strings.Contains(low, "request failed (402)") &&
		(strings.Contains(low, "usage balance exhausted") || strings.Contains(low, "grok"))
}

func isGrokLimitTitle(low string) bool {
	rest, ok := strings.CutPrefix(low, "you hit your ")
	if !ok {
		rest, ok = strings.CutPrefix(low, "you've hit your ")
	}
	if !ok {
		return false
	}
	what, after, ok := strings.Cut(rest, " limit")
	if !ok {
		return false
	}
	words := len(strings.Fields(what))
	if words < 1 || words > 3 {
		return false
	}
	for _, r := range strings.TrimLeftFunc(after, unicode.IsSpace) {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}
	return true
}
