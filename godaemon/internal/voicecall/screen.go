package voicecall

import (
	"regexp"
	"strings"
)

const (
	StateConnecting = "connecting"
	StateSwitching  = "switching"
	StateListening  = "listening"
	StateThinking   = "thinking"
	StateSpeaking   = "speaking"
	StateUnknown    = "unknown"

	startCommand = "/voice call"
	startedText  = "Started a call with Claude."
	footerLines  = 4
	endedLines   = 10
)

const (
	ModeManual = "manual"
	ModeAuto   = "auto"
	ModeEdits  = "acceptEdits"
	ModePlan   = "plan"
	ModeBypass = "bypassPermissions"
	modeOther  = "other"
)

var modeRe = regexp.MustCompile(`^[⏸⏵]{1,2} (\S.{0,40}?) on(?: |$)`)

var modeNames = map[string]string{
	"manual mode": ModeManual, "auto mode": ModeAuto, "accept edits": ModeEdits, "plan mode": ModePlan,
	"bypass permissions": ModeBypass, "don't ask": "dontAsk", "don’t ask": "dontAsk",
}

var endedRe = regexp.MustCompile(`(Call ended( after| because|\.)|Claude's safeguards ended the call\.).*`)

var callLineRe = regexp.MustCompile(`^\S{1,2} Call( muted)? · (.+)$`)

type screenCall struct {
	shown bool
	muted bool
	state string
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
		return screenCall{shown: true, muted: m[1] != "", state: word}
	}
	return screenCall{}
}

func readMode(screen string) string {
	lines := screenLines(screen)
	for i := len(lines) - 1; i >= max(0, len(lines)-footerLines); i-- {
		if m := modeRe.FindStringSubmatch(strings.ReplaceAll(lines[i], "\ufe0f", "")); m != nil {
			if mode, ok := modeNames[m[1]]; ok {
				return mode
			}
			return modeOther
		}
	}
	return ""
}

func OwnMode(screen string) (string, bool) {
	mode := readMode(screen)
	return mode, mode != "" && mode != modeOther
}

func composerHoldsStart(screen string) bool {
	lines := screenLines(screen)
	for i := len(lines) - 1; i >= 0; i-- {
		if rest, ok := strings.CutPrefix(lines[i], "❯"); ok {
			return strings.TrimSpace(rest) == startCommand
		}
	}
	return false
}

func startAnswer(screen string) string {
	lines := screenLines(screen)
	for i := len(lines) - 1; i >= 0; i-- {
		rest, ok := strings.CutPrefix(lines[i], "❯")
		if !ok || strings.TrimSpace(rest) != startCommand {
			continue
		}
		if i+1 < len(lines) {
			if text, ok := strings.CutPrefix(lines[i+1], "⎿"); ok {
				return clip(strings.TrimSpace(text))
			}
		}
		return ""
	}
	return ""
}

func endedText(screen string) string {
	lines := screenLines(screen)
	for i := len(lines) - 1; i >= max(0, len(lines)-endedLines); i-- {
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
