package screen

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const (
	callStarted = "Started a call with Claude."
	tuiMarks    = "❯>●⏺∷✻✽✶✳✢·⎿─━╭│╰⏵⏸✔…◯"
)

var callFooter = regexp.MustCompile(`^\S{1,2} Call( muted)? · `)

func withoutCallTalk(text string) string {
	if !strings.Contains(text, callStarted) && !strings.Contains(text, " (voice):") && !strings.Contains(text, " Call · ") && !strings.Contains(text, " Call muted · ") {
		return text
	}
	lines := composer.Lines(text)
	kept := make([]string, 0, len(lines))
	talk := false
	for _, l := range lines {
		t := strings.TrimSpace(strings.ReplaceAll(l, "\u00a0", " "))
		if strings.TrimSpace(strings.TrimPrefix(t, "⎿")) == callStarted || callFooter.MatchString(t) {
			talk = false
			continue
		}
		if strings.HasPrefix(t, "User (voice):") || strings.HasPrefix(t, "Claude (voice):") {
			talk = true
			continue
		}
		if talk && t != "" {
			first, _ := utf8.DecodeRuneInString(t)
			talk = !strings.ContainsRune(tuiMarks, first)
		}
		if !talk {
			kept = append(kept, l)
		}
	}
	return strings.Join(kept, "\n")
}
