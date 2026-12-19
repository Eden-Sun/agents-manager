package agyscreen

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const (
	feedbackQuestion   = "how's the cli experience so far?"
	feedbackOptionRows = 3
	feedbackFooter     = "? for shortcuts"
)

func feedbackNorm(line string) string {
	cleaned := composer.StripANSI(line)
	t := strings.Map(func(r rune) rune {
		if strings.ContainsRune("│┃╭╮╰╯─━", r) {
			return -1
		}
		return r
	}, cleaned)
	return strings.ToLower(strings.TrimSpace(t))
}

func feedbackWords(line string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(feedbackNorm(line), "’", "'")), " ")
}

type feedbackRow struct {
	n int
	w string
}

func FeedbackSurveySpan(screen string) (top, bottom int, ok bool) {
	var rows []feedbackRow
	for n, l := range strings.Split(screen, "\n") {
		if w := feedbackWords(l); w != "" {
			rows = append(rows, feedbackRow{n: n, w: w})
		}
	}
	for k := range rows {
		if !strings.Contains(rows[k].w, feedbackQuestion) {
			continue
		}
		var options strings.Builder
		last := -1
		for j := k + 1; j < min(len(rows), k+1+feedbackOptionRows); j++ {
			w := rows[j].w
			if strings.Contains(w, "[0]") || strings.Contains(w, "[1]") || strings.Contains(w, "[2]") || strings.Contains(w, "[3]") {
				options.WriteString(w)
				options.WriteByte(' ')
				last = j
			}
		}
		if last < 0 {
			continue
		}
		opts := options.String()
		others := 0
		for _, label := range []string{"[1] good", "[2] fine", "[3] bad"} {
			if strings.Contains(opts, label) {
				others++
			}
		}
		if !strings.Contains(opts, "[0] skip") || others < 2 {
			continue
		}
		footerOnly := true
		for _, r := range rows[last+1:] {
			if !strings.Contains(r.w, feedbackFooter) {
				footerOnly = false
				break
			}
		}
		if footerOnly {
			return rows[k].n, rows[last].n, true
		}
	}
	return 0, 0, false
}

const shortcutsTailLines = 24

func FeedbackSurveyOpen(screen string) bool {
	_, _, ok := FeedbackSurveySpan(screen)
	return ok
}

func ShortcutsHelpOpen(screen string) bool {
	return escCloseOverlayOpen(screen, func(n string) bool { return n == "keyboard shortcuts" })
}

var quotaMenuTitles = []string{"quota limit reached", "out of ai credits", "upgrade to keep going"}

func QuotaMenuOpen(screen string) bool {
	return escCloseOverlayOpen(screen, func(n string) bool {
		if QuotaMenuHeader(n) {
			return true
		}
		n = strings.Join(strings.Fields(n), " ")
		for _, t := range quotaMenuTitles {
			if n == t || strings.HasPrefix(n, t+" (") {
				return true
			}
		}
		return false
	})
}

func QuotaMenuHeader(line string) bool {
	n := strings.Join(strings.Fields(feedbackNorm(line)), " ")
	for _, t := range quotaMenuTitles {
		if n == "antigravity cli "+t {
			return true
		}
	}
	return false
}

func escCloseOverlayOpen(screen string, title func(string) bool) bool {
	var lines []string
	for _, l := range composer.Lines(screen) {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	footer := false
	for _, l := range lines[max(len(lines)-3, 0):] {
		if n := feedbackNorm(l); strings.HasPrefix(n, "keyboard:") && strings.Contains(n, "esc close") {
			footer = true
		}
	}
	if !footer {
		return false
	}
	for _, l := range lines[max(len(lines)-shortcutsTailLines, 0):] {
		if title(feedbackNorm(l)) {
			return true
		}
	}
	return false
}

func StrayZeroAfter(screen, typed string) bool {
	c, ok := composer.ComposerTextWhole("agy", screen)
	return ok && c == typed+"0"
}
