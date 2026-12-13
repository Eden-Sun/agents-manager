package screen

import (
	"slices"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func AfterLastPromptEcho(kind string, lines []string) int {
	echo, ok := composer.PromptEchoPrefix(kind)
	if !ok {
		return 0
	}
	if kind == "agy" {
		return agyAfterEcho(lines)
	}
	if kinds.Harness(kind) == "claude" {
		if i, found := claude.PromptEchoRow(lines); found {
			return i + 1
		}
		return 0
	}
	if kind == "muse" {
		if i, found := composer.MusePromptEchoRow(lines); found {
			return i + 1
		}
		return 0
	}
	bannerLo, bannerHi, inBanner := 0, 0, false
	if kind == "codex" {
		bannerLo, bannerHi, inBanner = codexInlineBanner(lines)
	}
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimLeftFunc(lines[i], unicode.IsSpace)
		if !strings.HasPrefix(t, echo) || len(t) <= len(echo) || IsCodexIdlePrompt(t) {
			continue
		}
		if inBanner && bannerLo <= i && i < bannerHi {
			continue
		}
		return i + 1
	}
	return 0
}

func IsAgyScrollIndicator(s string) bool {
	t := strings.TrimSpace(composer.StripANSI(s))
	rest, ok := strings.CutPrefix(t, "↓")
	if !ok {
		return false
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return false
	}
	parts := splitOnRunes(rest, '·', '•')
	if len(parts) > 2 {
		return false
	}
	for _, part := range parts {
		words := strings.Fields(part)
		if len(words) != 2 || !isAllASCIIDigits(words[0]) {
			return false
		}
		switch words[1] {
		case "line", "lines", "turn", "turns":
		default:
			return false
		}
	}
	return true
}

func splitOnRunes(s string, seps ...rune) []string {
	var parts []string
	start := 0
	for i, r := range s {
		if slices.Contains(seps, r) {
			parts = append(parts, s[start:i])
			start = i + len(string(r))
		}
	}
	return append(parts, s[start:])
}

func isAllASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isRuleLine(l string) bool {
	t := strings.TrimSpace(l)
	if t == "" {
		return false
	}
	if composer.IsAgyUsageRule(t) {
		return true
	}
	for _, r := range t {
		if r != '─' && r != '━' {
			return false
		}
	}
	return true
}

func agyComposerTop(lines []string) int {
	top := len(lines)
	for i := len(lines) - 2; i >= 0; i-- {
		if !isRuleLine(lines[i]) {
			continue
		}
		if next, found := firstNonBlankNonScroll(lines[i+1:]); found && strings.HasPrefix(strings.TrimLeftFunc(next, unicode.IsSpace), ">") {
			top = i
			break
		}
	}
	for p := top - 1; p >= 0; p-- {
		if strings.TrimSpace(lines[p]) == "" {
			continue
		}
		if IsAgyScrollIndicator(lines[p]) {
			return p
		}
		break
	}
	return top
}

func firstNonBlankNonScroll(lines []string) (string, bool) {
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t != "" && !IsAgyScrollIndicator(t) {
			return l, true
		}
	}
	return "", false
}

func agyAfterEcho(lines []string) int {
	top := agyComposerTop(lines)
	for i := top - 1; i >= 0; i-- {
		t := strings.TrimLeftFunc(lines[i], unicode.IsSpace)
		if strings.HasPrefix(t, "> ") && len(t) > 2 {
			return i + 1
		}
	}
	for i := 0; i < top; i++ {
		if !(isAgyChrome(strings.TrimSpace(lines[i])) && strings.Contains(lines[i], "Antigravity CLI")) {
			continue
		}
		for j := i + 1; j < top; j++ {
			t := strings.TrimSpace(lines[j])
			if t != "" && !isAgyChrome(t) {
				return j
			}
		}
		return top
	}
	return 0
}

func isAgyChrome(s string) bool {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "▄") || strings.HasPrefix(s, "▀") ||
		strings.Contains(s, "Antigravity CLI") ||
		strings.Contains(s, "am-env") ||
		strings.HasPrefix(s, "agy ") ||
		s == "agy" ||
		strings.HasPrefix(s, "? for shortcuts") ||
		IsAgyScrollIndicator(s) ||
		agyscreen.IsProgressLine(s) ||
		strings.HasPrefix(strings.TrimLeftFunc(s, func(r rune) bool { return !unicode.IsLetter(r) }), "Conversation already open") {
		return true
	}
	if !strings.Contains(s, "@") {
		return false
	}
	w := strings.Fields(s)
	if len(w) == 0 {
		return false
	}
	return strings.Contains(w[0], ":") && (strings.Contains(w[0], "$") || strings.HasSuffix(w[0], "#"))
}

func LastPromptEchoText(kind, text string) (string, bool) {
	if kind == "codex" {
		text = composer.CodexMainConversation(text)
	}
	echo, ok := composer.PromptEchoPrefix(kind)
	if !ok {
		return "", false
	}
	lines := composer.Lines(text)
	idx := AfterLastPromptEcho(kind, lines)
	if idx == 0 {
		return "", false
	}
	raw := lines[idx-1]
	line := raw
	if kind == "grok" {
		line = composer.StripGrokDecor(raw)
	}
	rest, found := strings.CutPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), echo)
	if !found {
		return "", false
	}
	body := strings.TrimSpace(rest)
	if body == "" {
		return "", false
	}
	out := []string{body}
	if echoRowIsFull(raw) {
		for _, l := range lines[idx:] {
			cont, ok := echoContinuation(kind, l)
			if !ok {
				break
			}
			out = append(out, cont)
		}
	}
	return strings.Join(out, "\n"), true
}

const echoWrapMinCols = 60

func echoRowIsFull(raw string) bool {
	cols := 0
	for _, c := range strings.TrimRightFunc(raw, unicode.IsSpace) {
		if c > 0x1100 {
			cols += 2
		} else {
			cols++
		}
	}
	return cols >= echoWrapMinCols
}

var echoMarkers = [...]string{"⎿", "⏺", "●", "✻", "✳", "│", "└", "├", "╭", "╰", "∷"}

func echoContinuation(kind, line string) (string, bool) {
	rest, ok := strings.CutPrefix(line, "  ")
	if !ok {
		return "", false
	}
	t := strings.TrimSpace(rest)
	if t == "" || IsNoise(line) {
		return "", false
	}
	for _, m := range echoMarkers {
		if strings.HasPrefix(t, m) {
			return "", false
		}
	}
	if echo, found := composer.PromptEchoPrefix(kind); found && strings.HasPrefix(t, echo) {
		return "", false
	}
	return t, true
}
