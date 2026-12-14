package poller

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	ActivityMax        = 120
	SquashMin          = 8
	ComposerHead       = 12
	ComposerHeadMin    = 4
	MaxPromptResends   = 1
	ResendScanLines    = 400
	statusRowEllipsis  = "…"
	statusRowEllipsis3 = "..."
)

var retryTokens = []string{"retry", "retrying", "attempt", "reconnect", "重試", "retries"}

func squash(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

func withoutEllipsis(s string) (string, bool) {
	for _, e := range []string{statusRowEllipsis, statusRowEllipsis3} {
		if rest, ok := strings.CutSuffix(s, e); ok {
			return strings.TrimRightFunc(rest, unicode.IsSpace), true
		}
	}
	return "", false
}

func capActivity(s string) string {
	if utf8.RuneCountInString(s) <= ActivityMax {
		return s
	}
	cut := []rune(s)[:ActivityMax]
	return strings.TrimRightFunc(string(cut), unicode.IsSpace) + "…"
}

func LiveReply(kind, text string) (string, bool) {
	if kind == "muse" {
		return composer.MuseExtractReply(text)
	}
	cleaned, ok := screen.CleanScreen(kind, text)
	if !ok {
		return "", false
	}
	var out []string
	for _, l := range composer.Lines(cleaned) {
		if t := strings.TrimSpace(l); t == "⏺" || t == "•" {
			continue
		}
		t := strings.TrimLeftFunc(l, unicode.IsSpace)
		if rest, ok := strings.CutPrefix(t, "⏺ "); ok {
			out = append(out, rest)
		} else if rest, ok := strings.CutPrefix(t, "• "); ok {
			out = append(out, rest)
		} else {
			out = append(out, l)
		}
	}
	joined := strings.TrimSpace(strings.Join(out, "\n"))
	return joined, joined != ""
}

func ScreenReply(parser ports.CaptureParser, kind, text string, sent []string) (string, bool) {
	raw, ok, err := screen.ExtractReply(kind, text, parser)
	if err != nil || !ok {
		raw, ok = screen.CleanScreen(kind, text)
		if !ok {
			return "", false
		}
	}
	for _, p := range sent {
		raw = StripEchoedPrompt(raw, p)
	}
	raw = strings.TrimSpace(raw)
	return raw, raw != ""
}

func CodexPartialReply(parser ports.CaptureParser, text string, sent []string) (string, bool) {
	echo, ok := screen.LastPromptEchoText("codex", text)
	if !ok {
		return "", false
	}
	found := false
	for _, p := range sent {
		if strings.TrimSpace(p) == strings.TrimSpace(echo) {
			found = true
			break
		}
	}
	if !found {
		return "", false
	}
	return ScreenReply(parser, "codex", text, sent)
}

func IsClippedEcho(line string, rest []string) bool {
	body, ok := withoutEllipsis(strings.TrimSpace(line))
	if !ok {
		return false
	}
	body = squash(body)
	if utf8.RuneCountInString(body) < SquashMin {
		return false
	}
	return strings.HasPrefix(squash(strings.Join(rest, "")), body)
}

func StripEchoedPrompt(text, prompt string) string {
	var want []string
	for _, l := range composer.Lines(prompt) {
		if l = strings.TrimSpace(l); l != "" {
			want = append(want, l)
		}
	}
	if len(want) < 2 {
		return squashedOr(text, prompt)
	}
	lines := composer.Lines(text)
	i, w := 0, 1
	for i < len(lines) && w < len(want) {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			i++
			continue
		}
		if l != want[w] {
			if IsClippedEcho(l, want[w:]) {
				i++
				w = len(want)
			}
			break
		}
		i++
		w++
	}
	if w < len(want) {
		return squashedOr(text, prompt)
	}
	return strings.TrimSpace(strings.Join(lines[i:], "\n"))
}

func squashedOr(text, prompt string) string {
	if out, ok := stripEchoedPromptSquashed(text, prompt); ok {
		return out
	}
	return text
}

func stripEchoedPromptSquashed(text, prompt string) (string, bool) {
	ps := []rune(squash(prompt))
	ts := []rune(squash(text))
	if len(ps) < SquashMin || len(ts) == 0 {
		return "", false
	}
	matched := 0
	for k := range ps {
		suf := ps[k:]
		if len(suf) < SquashMin {
			break
		}
		if len(ts) >= len(suf) {
			if string(ts[:len(suf)]) == string(suf) {
				matched = len(suf)
				break
			}
		} else if string(suf[:len(ts)]) == string(ts) {
			return "", true
		}
	}
	if matched == 0 {
		return "", false
	}
	n := 0
	cut := len(text)
	found := false
	for i, c := range text {
		if n == matched {
			cut, found = i, true
			break
		}
		if !unicode.IsSpace(c) {
			n++
		}
	}
	if !found && n < matched {
		return "", true
	}
	return strings.TrimSpace(text[cut:]), true
}

func IsShredded(text string) bool { return capture.IsShredded(text) }

func IsToolProgress(reply string) bool {
	var lines []string
	for _, l := range composer.Lines(reply) {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return false
	}
	running := func(l string) bool { return strings.HasPrefix(l, "Running ") && strings.HasSuffix(l, "…") }
	anyRunning := false
	for _, l := range lines {
		if running(l) {
			anyRunning = true
		} else if !strings.HasPrefix(l, "Tip: ") && !strings.Contains(l, "esc to interrupt") {
			return false
		}
	}
	return anyRunning
}

func LiveActivity(parser ports.CaptureParser, kind, text string) (string, bool) {
	if kinds.Harness(kind) == "claude" {
		if parser == nil {
			return "", false
		}
		return parser.Activity(text)
	}
	lines := composer.Lines(text)
	start := screen.AfterLastPromptEcho(kind, lines)
	if kind == "agy" {
		s, ok := agyActivity(lines[start:])
		if !ok {
			return "", false
		}
		return capActivity(s), true
	}
	grok := kind == "grok"
	glyphs := "✻✽✶✳✢·"
	if grok {
		glyphs = "◆"
	}
	found, ok := "", false
	for _, line := range lines[start:] {
		s := strings.TrimSpace(line)
		if grok {
			s = strings.TrimSpace(composer.StripGrokDecor(line))
		}
		first, size := utf8.DecodeRuneInString(s)
		if s == "" {
			continue
		}
		var rest string
		switch {
		case strings.ContainsRune(glyphs, first):
			rest = strings.TrimSpace(s[size:])
		case capture.IsActivityShape(s):
			if unicode.IsLetter(first) || unicode.IsNumber(first) {
				rest = s
			} else {
				rest = strings.TrimSpace(s[size:])
			}
		default:
			continue
		}
		if rest == "" {
			continue
		}
		found, ok = rest, true
	}
	if !ok {
		return "", false
	}
	return capActivity(found), true
}

func parseRustU32(s string) (uint32, bool) {
	s = strings.TrimPrefix(s, "+")
	if s == "" || len(s) > 10 {
		return 0, false
	}
	var n uint64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + uint64(c-'0')
	}
	return uint32(n), n <= 1<<32-1
}

func agyActivity(rows []string) (string, bool) {
	spinner, running := "", ""
	var tasks uint32
	for _, line := range rows {
		s := strings.TrimSpace(line)
		first, size := utf8.DecodeRuneInString(s)
		if s == "" {
			continue
		}
		if first >= 0x2800 && first <= 0x28FF {
			if rest := strings.TrimSpace(s[size:]); rest != "" {
				spinner = rest
			}
			continue
		}
		body := s
		if t, ok := strings.CutSuffix(s, " (ctrl+o to expand)"); ok {
			body = t
		}
		if rest, ok := strings.CutPrefix(body, "● Running ("); ok {
			cmd := rest
			if i := strings.LastIndex(rest, ")"); i >= 0 {
				cmd = rest[:i]
			}
			if cmd = strings.TrimSpace(cmd); cmd != "" {
				running = "Running " + cmd
			}
			continue
		}
		for _, part := range strings.Split(s, "·") {
			if n, ok := strings.CutSuffix(strings.TrimSpace(part), " task(s)"); ok {
				if v, ok := parseRustU32(strings.TrimSpace(n)); ok {
					tasks = v
				}
			}
		}
	}
	main := spinner
	if main == "" {
		main = running
	}
	if main == "" {
		return "", false
	}
	if tasks > 0 {
		return main + " · " + utoa(tasks) + " 個背景工作", true
	}
	return main, true
}

func utoa(n uint32) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func hasWord(s, word string) bool {
	isWord := func(c rune) bool {
		return c < 128 && (unicode.IsLetter(c) || unicode.IsDigit(c) || c == '_')
	}
	for from := 0; from <= len(s); {
		i := strings.Index(s[from:], word)
		if i < 0 {
			return false
		}
		at := from + i
		before, _ := utf8.DecodeLastRuneInString(s[:at])
		after, _ := utf8.DecodeRuneInString(s[at+len(word):])
		beforeWord := at > 0 && isWord(before)
		afterWord := at+len(word) < len(s) && isWord(after)
		if !beforeWord && !afterWord {
			return true
		}
		from = at + len(word)
	}
	return false
}

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

func LiveRetry(kind, text string) (classify.UpstreamRetry, bool) {
	if kinds.Harness(kind) != "claude" {
		return classify.UpstreamRetry{}, false
	}
	lines := composer.Lines(text)
	found, ok := classify.UpstreamRetry{}, false
	for _, line := range lines[screen.AfterLastPromptEcho(kind, lines):] {
		if retry, hit := classify.ParseUpstreamRetry(line); hit {
			found, ok = retry, true
		}
	}
	return found, ok
}

func LiveAlert(kind, text string) (string, bool) {
	if kind == "codex" {
		for _, n := range screen.CodexUsageNoticeLines(text) {
			if _, hit := screen.CodexLimitHitLine(n); hit {
				return capActivity(n), true
			}
		}
	}
	lines := composer.Lines(text)
	start := screen.AfterLastPromptEcho(kind, lines)
	found, ok := "", false
	for _, line := range lines[start:] {
		if retry, hit := classify.RetryStatusRow(line); hit {
			found, ok = retry, true
			continue
		}
		s := strings.TrimSpace(line)
		if kind == "grok" {
			s = strings.TrimSpace(composer.StripGrokDecor(line))
		}
		if strings.HasPrefix(s, "⎿") {
			continue
		}
		if c, size := utf8.DecodeRuneInString(s); s != "" && !(unicode.IsLetter(c) || unicode.IsNumber(c)) {
			s = strings.TrimSpace(s[size:])
		}
		if s == "" || utf8.RuneCountInString(s) > ActivityMax*2 {
			continue
		}
		low := asciiLower(s)
		if !(hasWord(low, "error") || strings.Contains(low, "錯誤") || hasWord(low, "overloaded")) {
			continue
		}
		if strings.ContainsAny(s, "{}") || strings.Count(s, "|") >= 2 {
			continue
		}
		if !strings.HasPrefix(low, "api error") && !strings.HasPrefix(low, "stream error") {
			continue
		}
		retrying := false
		for _, t := range retryTokens {
			if t[0] < 128 && hasWord(low, t) || t[0] >= 128 && strings.Contains(low, t) {
				retrying = true
				break
			}
		}
		if !retrying && !strings.HasPrefix(low, "api error:") {
			continue
		}
		found, ok = s, true
	}
	if !ok {
		return "", false
	}
	return capActivity(found), true
}

func ComposerHoldsPrompt(kind, screenText, sent string) bool {
	return composer.HoldsPrompt(kind, screenText, sent)
}

func PromptNeverReachedScreen(kind, screenText string, sent []string) bool {
	if !composer.PaneAwaitsInput(kind, screenText) {
		return false
	}
	hay := squash(screenText)
	anyNeedle := false
	for _, p := range sent {
		needle := []rune(squash(p))
		if len(needle) > ComposerHead {
			needle = needle[:ComposerHead]
		}
		if len(needle) < ComposerHeadMin {
			continue
		}
		anyNeedle = true
		if strings.Contains(hay, string(needle)) {
			return false
		}
	}
	return anyNeedle
}

func isCodexWorkingLine(s string) bool {
	t := strings.TrimSpace(s)
	rest, ok := strings.CutPrefix(t, "•")
	if !ok {
		rest, ok = strings.CutPrefix(t, "◦")
	}
	if !ok {
		return false
	}
	for from := 0; from < len(rest); {
		i := strings.Index(rest[from:], " (")
		if i < 0 {
			return false
		}
		at := from + i
		from = at + 2
		elapsed, tail, ok := strings.Cut(rest[from:], " • ")
		if !ok || !screen.IsCodexDuration(elapsed) {
			continue
		}
		if hint, _, ok := strings.Cut(tail, ")"); ok && strings.HasSuffix(hint, " to interrupt") {
			return true
		}
	}
	return false
}

func PaneStillBusy(parser ports.CaptureParser, screenText string) bool {
	if busy, present := screen.OSC7501Busy(screenText); present {
		return busy
	}
	s := composer.CodexMainConversation(screenText)
	if parser != nil && parser.StillBusy(s) {
		return true
	}
	for _, l := range composer.Lines(s) {
		if isCodexWorkingLine(l) {
			return true
		}
	}
	return composer.MuseStillBusy(s)
}

func IsScreenBusy(parser ports.CaptureParser, screenText string) bool {
	if busy, present := screen.OSC7501Busy(screenText); present {
		return busy
	}
	s := composer.CodexMainConversation(screenText)
	if PaneStillBusy(parser, s) {
		return true
	}
	for _, l := range composer.Lines(s) {
		if capture.IsActivityShape(strings.TrimSpace(l)) {
			return true
		}
	}
	return false
}

type Screens struct{ Parser ports.CaptureParser }

func (s Screens) LiveReply(kind, text string) string {
	out, _ := LiveReply(kind, text)
	return out
}

func (s Screens) LiveActivity(kind, text string) string {
	out, _ := LiveActivity(s.Parser, kind, text)
	return out
}

func (s Screens) LiveAlert(kind, text string) string {
	out, _ := LiveAlert(kind, text)
	return out
}

func (s Screens) LiveRetry(kind, text string) (classify.UpstreamRetry, bool) {
	return LiveRetry(kind, text)
}

func (s Screens) StripEchoedPrompt(text, prompt string) string {
	return StripEchoedPrompt(text, prompt)
}

func (s Screens) AwaitsInput(kind, text string) bool {
	if kinds.Harness(kind) == "claude" {
		if awaits, present := screen.OSC7501AwaitsInput(text); present {
			return awaits
		}
	}
	return composer.PaneAwaitsInput(kind, text)
}

func (s Screens) NeedsStyledRead(kind, text string) bool {
	return kind == "muse" && composer.BoxStateFor(kind, text) == composer.BoxNonEmpty && !PaneStillBusy(s.Parser, text)
}

func (s Screens) HasGrokLimitNotice(text string) bool {
	return len(screen.GrokLimitNoticeLines(text)) > 0
}
