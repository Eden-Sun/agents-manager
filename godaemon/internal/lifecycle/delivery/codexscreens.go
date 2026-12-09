package delivery

import (
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
)

const (
	CodexBannerReason     = "codex_security_banner"
	CodexHookReviewReason = "codex_hook_review_pending"
	CodexCwdPromptReason  = "codex_cwd_prompt_pending"
)

func BannerBlocksTyping(screenText string) bool {
	lines := rustLines(composer.BlankCodexParticles(screenText))
	lo, hi, ok := screen.CodexInlineBanner(lines)
	if !ok {
		return false
	}
	for _, l := range lines[lo:hi] {
		if strings.HasPrefix(strings.TrimLeftFunc(l, isSpace), "Press a number to choose") {
			return true
		}
	}
	return false
}

func isSpace(r rune) bool {
	return strings.ContainsRune(" \t\n\v\f\r\u0085      　", r) || (r >= 0x2000 && r <= 0x200a)
}

func normChoiceRow(line string) string {
	t := strings.TrimFunc(composer.StripANSI(line), isSpace)
	return strings.TrimFunc(strings.TrimLeft(t, "›"), isSpace)
}

func normRows(screenText string) []string {
	lines := rustLines(screenText)
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = normChoiceRow(l)
	}
	return out
}

func posIn(rows []string, pred func(string) bool) int {
	return slices.IndexFunc(rows, pred)
}

func ReviewOpen(screenText string) bool {
	lines := normRows(screenText)
	for heading, line := range lines {
		if line != "Hooks need review" {
			continue
		}
		window := lines[heading+1 : min(len(lines), heading+12)]
		one := posIn(window, func(l string) bool { return strings.HasPrefix(l, "1. Review hooks") })
		two := posIn(window, func(l string) bool { return l == "2. Trust all and continue" })
		three := posIn(window, func(l string) bool { return strings.HasPrefix(l, "3. Continue without trusting") })
		if one < 0 || two < 0 || three < 0 {
			continue
		}
		footer := posIn(window, func(l string) bool { return strings.Contains(l, "enter confirm") && strings.Contains(l, "esc skip") })
		if footer < 0 || !(one < two && two < three && footer > three && footer-three <= 4) {
			continue
		}
		if allBlank(lines[heading+1+footer+1:], false) {
			return true
		}
	}
	return false
}

func allBlank(rows []string, allowQuit bool) bool {
	for _, l := range rows {
		if l == "" || (allowQuit && (l == "⌃c quit" || l == "quit")) {
			continue
		}
		return false
	}
	return true
}

func CwdPromptOpen(screenText string) bool {
	lines := normRows(screenText)
	for heading, line := range lines {
		if line != "Working directory · fork" && line != "Working directory · resume" {
			continue
		}
		window := lines[heading+1 : min(len(lines), heading+24)]
		session := posIn(window, func(l string) bool { return strings.HasPrefix(l, "Session = latest cwd recorded in the") })
		if session < 0 {
			continue
		}
		footer := posIn(window, func(l string) bool {
			return strings.HasPrefix(l, "enter continue") && strings.Contains(l, "esc use session")
		})
		if footer < 0 || session >= footer {
			continue
		}
		if allBlank(lines[heading+1+footer+1:], true) {
			return true
		}
	}
	return false
}

func CodexHasQueuedFollowup(screenText string) bool {
	lines := rustLines(screenText)
	idx, ok := composer.ComposerRowIdx("codex", lines)
	if !ok {
		return false
	}
	start := max(idx-12, 0)
	rows := make([]string, 0, idx-start)
	for _, r := range lines[start:idx] {
		rows = append(rows, composer.StripANSI(r))
	}
	header := -1
	for i := len(rows) - 1; i >= 0; i-- {
		t := strings.TrimFunc(strings.TrimLeft(strings.TrimFunc(rows[i], isSpace), "•"), isSpace)
		if t == "Queued follow-up inputs" {
			header = i
			break
		}
	}
	if header < 0 {
		return false
	}
	for _, r := range rows[header+1:] {
		if strings.HasPrefix(strings.TrimLeftFunc(r, isSpace), "↳") {
			return true
		}
	}
	return false
}
