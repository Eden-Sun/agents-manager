package delivery

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const (
	agyTailLines          = 24
	agyFeedbackQuestion   = "how's the cli experience so far?"
	agyFeedbackOptionRows = 3
	agyFeedbackFooter     = "? for shortcuts"
)

func agyNorm(line string) string {
	t := strings.Map(func(c rune) rune {
		if strings.ContainsRune("│┃╭╮╰╯─━", c) {
			return -1
		}
		return c
	}, composer.StripANSI(line))
	return strings.ToLower(strings.TrimSpace(t))
}

func AgyShortcutsHelpOpen(screen string) bool {
	var lines []string
	for _, l := range rustLines(screen) {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	footer := false
	for _, l := range lines[max(len(lines)-3, 0):] {
		if n := agyNorm(l); strings.HasPrefix(n, "keyboard:") && strings.Contains(n, "esc close") {
			footer = true
		}
	}
	if !footer {
		return false
	}
	for _, l := range lines[max(len(lines)-agyTailLines, 0):] {
		if agyNorm(l) == "keyboard shortcuts" {
			return true
		}
	}
	return false
}

func AgyFeedbackSurveyOpen(screen string) bool {
	var rows []string
	for _, l := range rustLines(screen) {
		if w := strings.Join(strings.Fields(strings.ReplaceAll(agyNorm(l), "’", "'")), " "); w != "" {
			rows = append(rows, w)
		}
	}
	for k := range rows {
		if !strings.Contains(rows[k], agyFeedbackQuestion) {
			continue
		}
		options, last := "", -1
		for j := k + 1; j < min(len(rows), k+1+agyFeedbackOptionRows); j++ {
			w := rows[j]
			if strings.Contains(w, "[0]") || strings.Contains(w, "[1]") || strings.Contains(w, "[2]") || strings.Contains(w, "[3]") {
				options += w + " "
				last = j
			}
		}
		if last < 0 {
			continue
		}
		others := 0
		for _, label := range []string{"[1] good", "[2] fine", "[3] bad"} {
			if strings.Contains(options, label) {
				others++
			}
		}
		if !strings.Contains(options, "[0] skip") || others < 2 {
			continue
		}
		footerOnly := true
		for _, w := range rows[last+1:] {
			if !strings.Contains(w, agyFeedbackFooter) {
				footerOnly = false
				break
			}
		}
		if footerOnly {
			return true
		}
	}
	return false
}

func AgyStrayZeroAfter(screen, typed string) bool {
	c, ok := composer.ComposerTextWhole("agy", screen)
	return ok && c == typed+"0"
}
