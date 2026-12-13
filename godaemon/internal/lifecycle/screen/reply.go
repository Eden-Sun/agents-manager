package screen

import (
	"errors"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func replyStart(kind string, lines []string) int {
	echo := AfterLastPromptEcho(kind, lines)
	if kind != "codex" {
		return echo
	}
	tools := codexToolCellMask(kind, lines)
	start := echo
	fenced := false
	for i := echo; i < len(lines); i++ {
		if tools[i] {
			continue
		}
		body := strings.TrimLeftFunc(lines[i], unicode.IsSpace)
		body = strings.TrimPrefix(body, "• ")
		if strings.HasPrefix(body, "```") || strings.HasPrefix(body, "~~~") {
			fenced = !fenced
		}
		if fenced || !IsCodexCompletionLine(lines[i]) {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) == "" {
				continue
			}
			if strings.HasPrefix(lines[j], "• ") && !tools[j] {
				start = j
			}
			break
		}
	}
	return start
}

func CodexCompactionTail(text string) (string, bool) {
	lines := composer.Lines(text)
	tools := codexToolCellMask("codex", lines)
	echo := AfterLastPromptEcho("codex", lines)
	fenced := false
	offset := 0
	tail, found := "", false
	for i, raw := range splitInclusive(text) {
		offset += len(raw)
		if i < echo || (i < len(tools) && tools[i]) {
			continue
		}
		line := strings.TrimRight(raw, "\n\r")
		body := strings.TrimPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "• ")
		if strings.HasPrefix(body, "```") || strings.HasPrefix(body, "~~~") {
			fenced = !fenced
		}
		if d, ok := strings.CutPrefix(line, "• Context compacted · "); ok && !fenced && IsCodexDuration(strings.TrimSpace(d)) {
			tail, found = text[offset:], true
		}
	}
	return tail, found
}

func splitInclusive(s string) []string {
	var out []string
	for len(s) > 0 {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:i+1])
		s = s[i+1:]
	}
	return out
}

func CodexCompactionDuration(text string) (string, bool) {
	lines := composer.Lines(text)
	for i := len(lines) - 1; i >= 0; i-- {
		d, ok := strings.CutPrefix(lines[i], "• Context compacted · ")
		if !ok {
			continue
		}
		d = strings.TrimSpace(d)
		if IsCodexDuration(d) {
			return d, true
		}
	}
	return "", false
}

func CleanScreen(kind, text string) (string, bool) {
	if kind == "muse" {
		return "", false
	}
	if (kind == "claude" || kind == kinds.MuseClaude) {
		if _, ok := tuiprompts.ColdResumeChoice(text); ok {
			return "", false
		}
	}
	if kind == "codex" {
		text = composer.CodexMainConversation(text)
	}
	if (kind == "claude" || kind == kinds.MuseClaude) {
		text = withoutFeedbackSurvey(text)
	}
	lines := composer.Lines(text)
	start := replyStart(kind, lines)
	toolRows := codexToolCellMask(kind, lines)
	bannerAt := -1
	if kind == "codex" {
		if lo, _, ok := codexInlineBanner(lines); ok {
			bannerAt = lo
		}
	}
	var out []string
	grok := kind == "grok"
	agy := kind == "agy"
	agyEnd := len(lines)
	if agy {
		top := agyComposerTop(lines)
		if end, ok := agyscreen.StatusBlockStart(lines, top); ok {
			agyEnd = end
		} else {
			agyEnd = top
		}
	}
	inThought, inBanner := false, false
	for i := start; i < len(lines); i++ {
		line := lines[i]
		if agy {
			if i >= agyEnd {
				break
			}
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "▸") {
				inThought = true
				continue
			}
			if inThought {
				if t == "" {
					inThought = false
				}
				continue
			}
			if isAgyChrome(t) || isAgyToolRow(t) {
				continue
			}
		}
		if i == bannerAt {
			break
		}
		if i < len(toolRows) && toolRows[i] {
			continue
		}
		s := strings.TrimSpace(line)
		if grok {
			s = strings.TrimSpace(composer.StripGrokDecor(line))
			if strings.HasPrefix(s, "Help improve Grok") {
				inBanner = true
			}
			if inBanner {
				if strings.HasPrefix(s, "Read Terms and Privacy") {
					inBanner = false
				}
				continue
			}
		}
		var atPrompt bool
		if (kind == "claude" || kind == kinds.MuseClaude) {
			atPrompt = strings.HasPrefix(line, "❯")
		} else {
			atPrompt = s == "❯" || s == "›" || strings.HasPrefix(s, "❯ ") || strings.HasPrefix(s, "› ")
		}
		if atPrompt || ((kind == "claude" || kind == kinds.MuseClaude) && (s == "›" || strings.HasPrefix(s, "› "))) {
			break
		}
		if IsNoise(s) || capture.IsActivityShape(s) || (grok && isGrokNoise(s)) {
			continue
		}
		if kind == "codex" && codexNonReplyRow(s) {
			break
		}
		s = trimLeadingGutter(s)
		if s == "" {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			continue
		}
		out = append(out, s)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	if kind == "codex" {
		out = dropCodexCompletionTail(out)
		if allCodexChrome(out) {
			return "", false
		}
	}
	joined := strings.TrimSpace(strings.Join(out, "\n"))
	return joined, joined != ""
}

func trimLeadingGutter(s string) string {
	if rest, ok := strings.CutPrefix(s, "⎿ "); ok {
		return strings.TrimSpace(rest)
	}
	if rest, ok := strings.CutPrefix(s, "⎿"); ok {
		return strings.TrimSpace(rest)
	}
	return s
}

func allCodexChrome(out []string) bool {
	for _, l := range out {
		t := strings.TrimSpace(l)
		if !(t == "" || IsCodexCompletionLine(t) || isCodexStatusRow(t) || IsNoise(t)) {
			return false
		}
	}
	return true
}

func withoutFeedbackSurvey(text string) string {
	from, to, ok := tuiprompts.FeedbackSurveySpan(text)
	if !ok {
		return text
	}
	lines := composer.Lines(text)
	kept := make([]string, 0, len(lines))
	for i, l := range lines {
		if i < from || i > to {
			kept = append(kept, l)
		}
	}
	return strings.Join(kept, "\n")
}

var ErrNoClaudeParser = errors.New("screen: claude reply extraction needs the claude capture parser")

func ExtractReply(kind, text string, parser ports.CaptureParser) (string, bool, error) {
	if (kind == "claude" || kind == kinds.MuseClaude) {
		if _, ok := tuiprompts.ColdResumeChoice(text); ok {
			return "", false, nil
		}
		if parser == nil {
			return "", false, ErrNoClaudeParser
		}
		reply, ok := parser.ExtractReply(withoutFeedbackSurvey(text))
		return reply, ok, nil
	}
	if kind == "muse" {
		reply, ok := composer.MuseExtractReply(text)
		return reply, ok, nil
	}
	reply, ok := extractCodexReply(kind, text)
	return reply, ok, nil
}

func extractCodexReply(kind, text string) (string, bool) {
	if kind == "codex" {
		text = composer.CodexMainConversation(text)
	}
	if kind != "codex" {
		return "", false
	}
	const marker = "• "
	lines := composer.Lines(text)
	afterEcho := replyStart(kind, lines)
	if lo, _, ok := codexInlineBanner(lines); ok {
		lines = lines[:lo]
	}
	toolRows := codexToolCellMask(kind, lines)
	isToolRow := func(i int) bool { return i < len(toolRows) && toolRows[i] }
	isReplyStart := func(i int) bool {
		s := strings.TrimLeftFunc(lines[i], unicode.IsSpace)
		if !strings.HasPrefix(s, marker) {
			return false
		}
		if _, notice := claude.CodexUsageNoticeLine(s); notice {
			return false
		}
		return !codexNonReplyRow(s) && !isToolRow(i)
	}
	lastToolEnd := afterEcho
	for i := len(lines) - 1; i >= afterEcho; i-- {
		if isToolRow(i) {
			lastToolEnd = i + 1
			break
		}
	}
	start := -1
	for i := lastToolEnd; i < len(lines); i++ {
		if isReplyStart(i) {
			start = i
			break
		}
	}
	if start < 0 {
		for i := lastToolEnd - 1; i >= afterEcho; i-- {
			if isReplyStart(i) {
				start = i
				break
			}
		}
	}
	if start < 0 {
		return "", false
	}
	var out []string
	for i := start; i < len(lines); i++ {
		if i > start && isToolRow(i) {
			break
		}
		t := strings.TrimRightFunc(lines[i], unicode.IsSpace)
		s := strings.TrimLeftFunc(t, unicode.IsSpace)
		if strings.HasPrefix(s, "›") || strings.HasPrefix(s, "❯") {
			break
		}
		if codexNonReplyRow(s) {
			break
		}
		first, _ := firstRune(s)
		if (s != "" && claude.IsSpinnerGlyph(first)) || (IsNoise(s) && !isDiagramLine(s)) {
			continue
		}
		cleaned := t
		if i == start {
			cleaned = strings.TrimPrefix(s, marker)
			if cleaned == s {
				cleaned = t
			}
		}
		out = append(out, cleaned)
	}
	out = dropCodexCompletionTail(out)
	if allCodexChrome(out) {
		return "", false
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	joined := strings.TrimSpace(strings.Join(out, "\n"))
	return joined, joined != ""
}

func isDiagramLine(s string) bool {
	if r, _ := firstRune(s); '─' <= r && r <= '╿' {
		return true
	}
	if strings.TrimSpace(s) == "" {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("─━-=_ ", r) {
			return false
		}
	}
	return true
}

func codexNonReplyRow(line string) bool {
	s := strings.TrimLeftFunc(line, unicode.IsSpace)
	if strings.HasPrefix(s, "■ ") {
		return true
	}
	if tail, ok := strings.CutPrefix(s, "• Completed "); ok && strings.HasPrefix(tail, "`") && strings.HasSuffix(tail, "`") {
		return true
	}
	body := s
	if rest, ok := strings.CutPrefix(s, "• "); ok {
		body = rest
	} else if rest, ok := strings.CutPrefix(s, "⏺ "); ok {
		body = rest
	}
	lower := asciiLower(strings.TrimLeftFunc(body, unicode.IsSpace))
	return strings.HasPrefix(lower, "api error:") ||
		(strings.HasPrefix(lower, "api error") && (strings.Contains(lower, "retrying") || strings.Contains(lower, "attempt ") || strings.Contains(lower, "connection")))
}

func codexToolRow(lines []string, i int) bool {
	if !strings.HasPrefix(strings.TrimLeftFunc(lines[i], unicode.IsSpace), "• ") {
		return false
	}
	for _, l := range lines[i+1:] {
		if t := strings.TrimSpace(l); t != "" {
			return opensToolOutput(t)
		}
	}
	return false
}

func opensToolOutput(l string) bool {
	if l == "└" || l == "│" {
		return true
	}
	if strings.HasPrefix(l, "└ ") && !strings.HasPrefix(l, "└ ─") {
		return true
	}
	return strings.HasPrefix(l, "│ ") && !strings.HasPrefix(l, "│ ├") && !strings.HasPrefix(l, "│ └")
}

func codexToolCellEnd(lines []string, i int) int {
	end := i + 1
	j := i + 1
	for j < len(lines) {
		raw := lines[j]
		if strings.TrimSpace(raw) == "" {
			j++
		} else if strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t") {
			j++
			end = j
		} else {
			break
		}
	}
	return end
}

func codexToolCellMask(kind string, lines []string) []bool {
	if kind != "codex" {
		return nil
	}
	mask := make([]bool, len(lines))
	for i := 0; i < len(lines); {
		if codexToolRow(lines, i) {
			end := codexToolCellEnd(lines, i)
			for k := i; k < end; k++ {
				mask[k] = true
			}
			i = end
		} else {
			i++
		}
	}
	return mask
}

func isAgyToolRow(t string) bool {
	rest, ok := strings.CutPrefix(t, "● ")
	if !ok {
		return false
	}
	if strings.Contains(rest, "(ctrl+o") {
		return true
	}
	name, _, found := strings.Cut(rest, "(")
	if !found || name == "" {
		return false
	}
	for _, r := range name {
		if !(isASCIIAlnum(r) || r == '_' || r == '.' || r == '-' || r == ':') {
			return false
		}
	}
	return true
}

func dropCodexCompletionTail(out []string) []string {
	for len(out) > 0 {
		l := out[len(out)-1]
		if !isCodexTrailingRow(l) {
			return out
		}
		done := strings.TrimSpace(l) != ""
		out = out[:len(out)-1]
		if done {
			for len(out) > 0 && isCodexTrailingRow(out[len(out)-1]) {
				out = out[:len(out)-1]
			}
			return out
		}
	}
	return out
}

func isCodexTrailingRow(l string) bool {
	return strings.TrimSpace(l) == "" || IsCodexCompletionLine(l) || isCodexStatusRow(l)
}
