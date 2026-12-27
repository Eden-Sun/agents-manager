package voicecall

import (
	"regexp"
	"strings"
)

const (
	StateConnecting = "connecting"
	StateListening  = "listening"
	StateThinking   = "thinking"
	StateSpeaking   = "speaking"
	StateUnknown    = "unknown"

	startCommand = "/voice call"
	startedText  = "Started a call with Claude."
	footerLines  = 4
	endedLines   = 10
)

var endedRe = regexp.MustCompile(`(Call ended( after| because|\.)|Claude's safeguards ended the call\.|No \w+ found\. Connect one).*`)

var callLineRe = regexp.MustCompile(`^\S{1,2} Call( muted)? · (.+)$`)

type screenCall struct {
	shown bool
	muted bool
	state string
	text  string
}

func screenLines(screen string) []string {
	var out []string
	for _, l := range strings.Split(screen, "\n") {
		if l = strings.TrimSpace(strings.ReplaceAll(l, "\u00a0", " ")); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func readCall(screen string) screenCall {
	lines := screenLines(screen)
	for i := len(lines) - 1; i >= max(0, len(lines)-footerLines); i-- {
		m := callLineRe.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		word, _, _ := strings.Cut(m[2], " · ")
		word = strings.TrimSuffix(strings.TrimSpace(word), "…")
		switch word {
		case StateConnecting, StateListening, StateThinking, StateSpeaking:
		default:
			word = StateUnknown
		}
		text, _, _ := strings.Cut(lines[i], " · ctrl+")
		return screenCall{shown: true, muted: m[1] != "", state: word, text: clip(text)}
	}
	return screenCall{}
}

func CallShown(screen string) bool { return readCall(screen).shown }

func composerHoldsStart(screen string) bool {
	lines := screenLines(screen)
	for i := len(lines) - 1; i >= 0; i-- {
		if rest, ok := strings.CutPrefix(lines[i], "❯"); ok {
			return strings.TrimSpace(rest) == startCommand
		}
	}
	return false
}

type startEcho struct {
	count  int
	answer string
}

func startsCall(lines []string, i int) bool {
	rest, ok := strings.CutPrefix(lines[i], "❯")
	return ok && strings.TrimSpace(rest) == startCommand && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "⎿")
}

func startAnswer(screen string) startEcho {
	lines := screenLines(screen)
	var out startEcho
	for i := range lines {
		if startsCall(lines, i) {
			out.count++
			out.answer = clip(strings.TrimSpace(strings.TrimPrefix(lines[i+1], "⎿")))
		}
	}
	return out
}

func endedText(screen string) string {
	lines := screenLines(screen)
	for i := len(lines) - 1; i >= max(0, len(lines)-endedLines) && !startsCall(lines, i); i-- {
		if text := endedRe.FindString(lines[i]); text != "" {
			return clip(text)
		}
	}
	return ""
}

func clip(s string) string {
	const limit = 300
	if r := []rune(s); len(r) > limit {
		return string(r[:limit])
	}
	return s
}
