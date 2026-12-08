package claudemode

import "strings"

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

func IsModeRow(s string) bool {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "⏵⏵") {
		return true
	}
	low := asciiLower(s)
	rest := strings.TrimPrefix(low, "⏸")
	seg := strings.TrimSpace(strings.Split(rest, " · ")[0])
	if strings.HasSuffix(seg, "(shift+tab to cycle)") {
		return true
	}
	switch seg {
	case "manual mode on", "plan mode on", "accept edits on", "bypass permissions on":
		return true
	}
	return false
}
