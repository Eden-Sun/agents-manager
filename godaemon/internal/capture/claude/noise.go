package claude

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudemode"
)

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

func IsSpinnerGlyph(c rune) bool {
	return strings.ContainsRune("✻✽✶✳✢✣✤✥✦✧✩✪✫✬✭✮✯✰✱✲✴✵✷✸✹✺✻✼✾❋·∗*", c) || ('⠀' <= c && c <= '⣿')
}

func spinnerLed(s string) bool {
	t := strings.TrimLeftFunc(s, unicode.IsSpace)
	if t == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(t)
	if !IsSpinnerGlyph(r) {
		return false
	}
	return r != '*' || strings.ContainsRune(s, '…')
}

func isUpdateBanner(s string) bool {
	s = strings.TrimSpace(s)
	if rest, ok := strings.CutPrefix(s, "current: "); ok {
		cur, after, ok := strings.Cut(rest, " · latest: ")
		if !ok {
			return false
		}
		latest := ""
		if f := strings.Fields(after); len(f) > 0 {
			latest = f[0]
		}
		tail := strings.TrimSpace(after[len(latest):])
		isVer := func(v string) bool {
			return v != "" && strings.IndexFunc(v, func(r rune) bool {
				return !(('0' <= r && r <= '9') || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') || strings.ContainsRune(".-+", r))
			}) < 0
		}
		return isVer(cur) && isVer(latest) && (tail == "" || strings.HasPrefix(tail, "✔"))
	}
	return strings.HasPrefix(s, "✔ Update installed")
}

func isUserStatusline(s string) bool {
	if !strings.Contains(s, " | ") {
		return false
	}
	for _, k := range []string{"5h:", "7d:", "5h left", "7d left"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

func isCodexIdlePrompt(s string) bool {
	t := strings.TrimLeftFunc(s, unicode.IsSpace)
	body := strings.TrimSpace(strings.TrimPrefix(t, "› "))
	return strings.HasPrefix(asciiLower(body), "ask codex to do")
}

func CodexUsageNoticeLine(line string) (string, bool) {
	body := strings.TrimSpace(line)
	if rest, ok := strings.CutPrefix(body, "•"); ok {
		body = strings.TrimLeftFunc(rest, unicode.IsSpace)
	} else if rest, ok := strings.CutPrefix(body, "■"); ok {
		body = strings.TrimLeftFunc(rest, unicode.IsSpace)
	}
	lower := asciiLower(body)
	if strings.HasPrefix(lower, "you have ") && strings.Contains(lower, "usage limit reset") &&
		strings.Contains(lower, "available") && strings.Contains(lower, "run /usage") {
		return body, true
	}
	return "", false
}

func isAgentsMdNotice(s string) bool {
	t := strings.TrimLeftFunc(s, unicode.IsSpace)
	t = strings.TrimLeftFunc(strings.TrimPrefix(t, "⏺ "), unicode.IsSpace)
	return strings.HasPrefix(t, "agents-md: no CLAUDE.md found; AGENTS.md loaded:") ||
		strings.HasPrefix(t, "no CLAUDE.md found; AGENTS.md loaded:") ||
		strings.HasPrefix(t, "This project has AGENTS.md but no CLAUDE.md")
}

func isFastModeCreditNotice(s string) bool {
	t := strings.TrimSpace(s)
	return strings.HasPrefix(t, "Fast mode is on and draws from usage credits") ||
		strings.HasPrefix(t, "Fast mode draws from usage credits") ||
		strings.Contains(t, " · Fast mode is on and draws from usage credits") ||
		strings.Contains(t, " · Fast mode draws from usage credits")
}

func IsNoise(s string) bool {
	if s == "" {
		return false
	}
	first, _ := utf8.DecodeRuneInString(s)
	if strings.ContainsRune("▐▝▛▜█╭╮╰╯│▔⏵⚠✗✘", first) {
		return true
	}
	if spinnerLed(s) {
		return true
	}
	if strings.Contains(s, "Auto-update failed") {
		return true
	}
	if isUpdateBanner(s) || claudemode.IsModeRow(s) || isFastModeCreditNotice(s) {
		return true
	}
	ruleOnly := true
	for _, c := range s {
		if !strings.ContainsRune("─━-=_ ", c) {
			ruleOnly = false
			break
		}
	}
	if ruleOnly {
		return true
	}
	if isUserStatusline(s) || (strings.Contains(s, " · ") && strings.Contains(s, "% left")) {
		return true
	}
	if _, ok := CodexUsageNoticeLine(s); ok {
		return true
	}
	return strings.HasPrefix(s, "Claude Code v") ||
		strings.HasPrefix(s, "Tip:") ||
		strings.HasPrefix(s, "Ask Codex") ||
		strings.Contains(s, "OpenAI Codex (v") ||
		strings.HasPrefix(s, ">_ OpenAI Codex") ||
		strings.Contains(s, "Ask Codex to do") ||
		strings.Contains(s, "autocompletes slash commands") ||
		strings.Contains(s, "/model to change") ||
		strings.HasPrefix(s, "directory:") ||
		strings.HasPrefix(s, "permissions: YOLO") ||
		(strings.Contains(s, "Context ") && strings.Contains(s, "% used")) ||
		isCodexIdlePrompt(s) ||
		isAgentsMdNotice(s)
}
