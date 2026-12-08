package screen

import (
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudemode"
)

func IsCodexIdlePrompt(s string) bool {
	t := strings.TrimLeftFunc(s, unicode.IsSpace)
	body := strings.TrimSpace(strings.TrimPrefix(t, "› "))
	return strings.HasPrefix(strings.Map(lowerASCII, body), "ask codex to do")
}

func lowerASCII(r rune) rune {
	if 'A' <= r && r <= 'Z' {
		return r + ('a' - 'A')
	}
	return r
}

func IsNoise(s string) bool {
	return claudemode.IsModeRow(s) || claude.IsNoise(s) || isCodexStatusRow(s)
}

func isCodexStatusRow(s string) bool {
	s = strings.TrimSpace(s)
	warning := func(row string) bool {
		rest, ok := strings.CutPrefix(row, "⚠ ")
		if !ok {
			return false
		}
		count, tail, ok := strings.Cut(rest, " ")
		if !ok || count == "" || strings.IndexFunc(count, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return false
		}
		return tail == "warning · f2 to view" || tail == "warnings · f2 to view"
	}
	if warning(s) {
		return true
	}
	shortcutRow := func(row string) bool {
		r := strings.TrimSpace(row)
		if rest, ok := strings.CutPrefix(r, "? for shortcuts"); ok {
			return rest == "" || (startsWithSpace(rest) && warning(strings.TrimSpace(rest)))
		}
		if rest, ok := strings.CutPrefix(r, "← for agents"); ok {
			rest = strings.TrimSpace(rest)
			if rest == "" {
				return true
			}
			if after, ok := strings.CutPrefix(rest, "·"); ok {
				after = strings.TrimSpace(after)
				if rem, ok := strings.CutPrefix(after, "? for shortcuts"); ok {
					return rem == "" || (startsWithSpace(rem) && warning(strings.TrimSpace(rem)))
				}
			}
			return warning(rest)
		}
		return false
	}
	if shortcutRow(s) {
		return true
	}
	head, rest, ok := strings.Cut(s, "·")
	if !ok {
		return false
	}
	model := ""
	if f := strings.Fields(head); len(f) > 0 {
		model = f[0]
	}
	if !strings.Contains(model, "-") || !isASCIIAlnum(rune(model[0])) {
		return false
	}
	rest = strings.TrimSpace(rest)
	return strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "~") || strings.Contains(rest, "Context") || strings.Contains(rest, "% left")
}

func startsWithSpace(s string) bool {
	r := []rune(s)
	return len(r) > 0 && unicode.IsSpace(r[0])
}

func isASCIIAlnum(r rune) bool {
	return ('0' <= r && r <= '9') || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z')
}
