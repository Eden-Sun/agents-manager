package claude

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudemode"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const activityMax = 120

const replyMarker = "⏺ "

type Parser struct{}

var _ ports.CaptureParser = Parser{}

func NewParser() ports.CaptureParser { return Parser{} }

func (Parser) PortMode() ports.Mode { return ports.ModeLive }

func (Parser) StillBusy(screen string) bool {
	lines := rustLines(screen)
	if cut, ok := composerTop(lines); ok {
		zone := statusZoneStart(lines, cut)
		for _, l := range lines[zone:cut] {
			if isZoneBusy(strings.TrimSpace(l)) {
				return true
			}
		}
		return false
	}
	for _, l := range lines {
		s := strings.TrimSpace(l)
		if isLiveSpinner(s) || isLegacySpinner(s) {
			return true
		}
	}
	return false
}

func (Parser) AwaitsInput(screen string) bool {
	lines := rustLines(screen)
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-12; i-- {
		var first rune
		n := 0
		for _, c := range lines[i] {
			if unicode.IsSpace(c) || strings.ContainsRune("│┃╭╮╰╯─━", c) {
				continue
			}
			if n == 0 {
				first = c
			}
			n++
		}
		if n == 1 && first == '❯' {
			return true
		}
	}
	return false
}

func (Parser) ExtractReply(text string) (string, bool) {
	lines := rustLines(dotMarkerAsRecord(text))
	afterEcho := afterLastPromptEcho(lines)
	lastMarker := -1
	for i := len(lines) - 1; i >= afterEcho; i-- {
		if hasReplyMarker(lines[i]) {
			lastMarker = i
			break
		}
	}
	if lastMarker < 0 {
		return "", false
	}
	lastText := -1
	for i := lastMarker; i >= afterEcho; i-- {
		if hasReplyMarker(lines[i]) && !isToolCallRow(lines, i) {
			lastText = i
			break
		}
	}
	start := lastMarker
	if lastText >= 0 {
		start = lastText
	}
	foundCut, hasCut := composerTop(lines)
	hasCut = hasCut && foundCut > start
	cut := len(lines)
	if hasCut {
		cut = max(suggestionListTop(lines, foundCut), start+1)
	}
	keepUntil := statusZoneStart(lines, cut)
	var out []string
	for i := start; i < keepUntil; i++ {
		t := strings.TrimRightFunc(lines[i], unicode.IsSpace)
		s := strings.TrimLeftFunc(t, unicode.IsSpace)
		if !hasCut && (strings.HasPrefix(s, "╭") || strings.HasPrefix(s, "╰") || strings.HasPrefix(s, "▔")) {
			break
		}
		if lastText >= 0 && strings.HasPrefix(s, replyMarker) && isToolCallRow(lines, i) {
			break
		}
		if isUpdateBanner(s) || isAgentsMdNotice(s) || isFastModeCreditNotice(s) {
			continue
		}
		if rest, ok := strings.CutPrefix(s, replyMarker); ok {
			out = append(out, rest)
		} else {
			out = append(out, t)
		}
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	joined := strings.TrimSpace(strings.Join(out, "\n"))
	return joined, joined != ""
}

func (Parser) NoiseLine(line string) bool {
	return IsNoise(line)
}

func (Parser) Activity(text string) (string, bool) {
	lines := rustLines(text)
	start := afterLastPromptEcho(lines)
	found, ok := "", false
	for _, line := range lines[start:] {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		first, size := utf8.DecodeRuneInString(s)
		var rest string
		switch {
		case spinnerLed(s) && (first != '·' || strings.ContainsRune(s, '…')):
			rest = strings.TrimSpace(s[size:])
		case capture.IsActivityShape(s):
			if isAlphabetic(first) || unicode.IsNumber(first) {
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
	if utf8.RuneCountInString(found) <= activityMax {
		return found, true
	}
	cut := strings.TrimRightFunc(string([]rune(found)[:activityMax]), unicode.IsSpace)
	return cut + "…", true
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	n := len(parts)
	tail := parts[n-1] == ""
	if tail {
		parts = parts[:n-1]
		n--
	}
	for i := 0; i < n; i++ {
		if tail || i < n-1 {
			parts[i] = strings.TrimSuffix(parts[i], "\r")
		}
	}
	return parts
}

func hasReplyMarker(line string) bool {
	return strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), replyMarker)
}

func dotMarkerAsRecord(text string) string {
	marked := false
	for _, l := range rustLines(text) {
		if strings.HasPrefix(l, "● ") {
			marked = true
			break
		}
	}
	if !marked {
		return text
	}
	parts := strings.Split(text, "\n")
	for i, line := range parts {
		if rest, ok := strings.CutPrefix(line, "● "); ok {
			parts[i] = replyMarker + rest
		}
	}
	return strings.Join(parts, "\n")
}

func isToolCallRow(lines []string, i int) bool {
	s := strings.TrimSpace(lines[i])
	body := strings.TrimLeftFunc(strings.TrimPrefix(s, "⏺"), unicode.IsSpace)
	opensCall := false
	if name, _, ok := strings.Cut(body, "("); ok {
		opensCall = isCallName(name)
	}
	if opensCall && strings.HasSuffix(body, ")") {
		return true
	}
	if opensCall {
		for _, l := range lines[i+1:] {
			t := strings.TrimSpace(l)
			if strings.HasPrefix(t, "⏺") {
				break
			}
			if strings.HasPrefix(t, "⎿") {
				return true
			}
		}
		return false
	}
	for _, l := range lines[i+1:] {
		if t := strings.TrimSpace(l); t != "" {
			return strings.HasPrefix(t, "⎿")
		}
	}
	return false
}

func isCallName(name string) bool {
	if name == "" {
		return false
	}
	if c := name[0]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_') {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("_.:-", c) >= 0) {
			return false
		}
	}
	return true
}

func composerTop(lines []string) (int, bool) {
	promptAt := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimLeftFunc(lines[i], unicode.IsSpace), "❯") {
			promptAt = i
			break
		}
	}
	if promptAt < 0 {
		return 0, false
	}
	for _, l := range lines[promptAt+1:] {
		s := strings.TrimSpace(l)
		if !(s == "" || isFullRule(s) || isStatusChrome(s)) {
			return 0, false
		}
	}
	i := promptAt
	for i > 0 && strings.TrimSpace(lines[i-1]) == "" {
		i--
	}
	if i > 0 && isFullRule(lines[i-1]) {
		return i - 1, true
	}
	return promptAt, true
}

func isFullRule(s string) bool {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) < 3 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("─━-=_", c) {
			return false
		}
	}
	return true
}

func statusZoneStart(lines []string, cut int) int {
	return statusZoneStartBy(lines, cut, func(line string) bool {
		row := strings.TrimSpace(line)
		return isStatusChrome(row) || isZoneBusy(row)
	})
}

func statusZoneStartBy(lines []string, cut int, statusRow func(string) bool) int {
	zone := cut
	spacerUsed := false
	for zone > 0 {
		if strings.TrimSpace(lines[zone-1]) == "" {
			if spacerUsed {
				break
			}
			firstBlank := zone - 1
			for firstBlank > 0 && strings.TrimSpace(lines[firstBlank-1]) == "" {
				firstBlank--
			}
			if firstBlank == 0 || !statusRow(lines[firstBlank-1]) {
				break
			}
			spacerUsed = true
			zone = firstBlank
			continue
		}
		if !statusRow(lines[zone-1]) {
			break
		}
		zone--
	}
	return zone
}

func suggestionListTop(lines []string, cut int) int {
	entry := func(rest string) bool {
		if !strings.HasPrefix(rest, "/") {
			return false
		}
		cmd, desc, ok := strings.Cut(rest, "  ")
		return ok && !strings.Contains(cmd, " ") && strings.TrimSpace(desc) != ""
	}
	selected := func(l string) bool {
		rest, ok := strings.CutPrefix(l, "  ❯ ")
		return ok && entry(rest)
	}
	other := func(l string) bool {
		rest, ok := strings.CutPrefix(l, "    ")
		return ok && (entry(rest) || (strings.HasPrefix(rest, "  ") && strings.TrimSpace(rest) != ""))
	}
	top := cut
	for top > 0 && (selected(lines[top-1]) || other(lines[top-1])) {
		top--
	}
	for _, l := range lines[top:cut] {
		if selected(l) {
			return top
		}
	}
	return cut
}

func isStatusChrome(s string) bool {
	if s == "" {
		return false
	}
	return capture.IsActivityShape(s) ||
		isDoneRow(s) ||
		isUpdateBanner(s) ||
		isFastModeCreditNotice(s) ||
		claudemode.IsModeRow(s) ||
		strings.HasPrefix(s, "Queued") ||
		strings.HasPrefix(s, "queued") ||
		strings.HasPrefix(s, "Tip:") ||
		strings.HasPrefix(s, "⎿") ||
		strings.HasPrefix(s, string(NoticeMark)) ||
		strings.Contains(s, "Auto-update failed") ||
		isUserStatusline(s) ||
		(strings.Contains(s, " · ") && strings.Contains(s, "% left"))
}

func isDoneRow(s string) bool {
	if s == "" {
		return false
	}
	c, _ := utf8.DecodeRuneInString(s)
	return IsSpinnerGlyph(c) && (strings.Contains(s, "· done") || strings.Contains(s, " for "))
}

func isZoneBusy(s string) bool {
	return isLiveSpinner(s) || isLegacySpinner(s)
}

func isLiveSpinner(s string) bool {
	return capture.IsActivityShape(s)
}

func isLegacySpinner(s string) bool {
	if s == "" {
		return false
	}
	first, size := utf8.DecodeRuneInString(s)
	if first == '·' || first == '*' || first == '∗' || !IsSpinnerGlyph(first) {
		return false
	}
	rest := strings.TrimLeftFunc(s[size:], unicode.IsSpace)
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return false
	}
	return strings.HasSuffix(fields[0], "…") && !strings.Contains(rest, "· done") && !strings.Contains(rest, " for ")
}

func afterLastPromptEcho(lines []string) int {
	if i, ok := PromptEchoRow(lines); ok {
		return i + 1
	}
	return 0
}
