package screen

import (
	"regexp"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const headsUpMaxRows = 6

var codexHeadsUpRe = regexp.MustCompile(`^⚠ Heads up, you have less than \d+% of your (\S+(?: \S+)?) limit left\. Run /status for a breakdown\.$`)

func codexHeadsUp(lines []string, i int) (string, int, bool) {
	first := composer.StripANSI(lines[i])
	if !strings.HasPrefix(first, "⚠") {
		return "", 0, false
	}
	words := strings.Fields(first)
	for j := i + 1; ; j++ {
		if joined := strings.Join(words, " "); codexHeadsUpRe.MatchString(joined) {
			return joined, j, true
		}
		if j >= len(lines) || j-i >= headsUpMaxRows {
			return "", 0, false
		}
		row := composer.StripANSI(lines[j])
		if !strings.HasPrefix(row, "  ") || strings.TrimSpace(row) == "" {
			return "", 0, false
		}
		words = append(words, strings.Fields(row)...)
	}
}

func CodexHeadsUpRows(text string) []string {
	var out []string
	lines := composer.Lines(text)
	for i := 0; i < len(lines); {
		if notice, next, ok := codexHeadsUp(lines, i); ok {
			out = append(out, notice)
			i = next
			continue
		}
		i++
	}
	return out
}

func CodexHeadsUpWindow(notice string) (string, bool) {
	m := codexHeadsUpRe.FindStringSubmatch(notice)
	if m == nil {
		return "", false
	}
	return m[1], true
}
