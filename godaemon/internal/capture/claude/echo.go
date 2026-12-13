package claude

import (
	"strings"
	"unicode"
)

const menuFooterWindow = 12

func PromptEchoRow(lines []string) (int, bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		rest, ok := strings.CutPrefix(lines[i], "❯ ")
		if ok && strings.TrimSpace(rest) != "" && !menuFooterBelow(lines, i) {
			return i, true
		}
	}
	return 0, false
}

func menuFooterBelow(lines []string, i int) bool {
	end := i + 1 + menuFooterWindow
	if end > len(lines) {
		end = len(lines)
	}
	for _, l := range lines[i+1 : end] {
		if strings.HasPrefix(strings.ToLower(strings.TrimLeftFunc(l, unicode.IsSpace)), "enter to select") {
			return true
		}
	}
	return false
}
