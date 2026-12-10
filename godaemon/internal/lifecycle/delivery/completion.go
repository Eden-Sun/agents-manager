package delivery

import (
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/panetext"
)

func CodexCompletionOpen(screen string) bool {
	raw := composer.Lines(composer.CodexMainConversation(screen))
	rows := make([]string, len(raw))
	for i, r := range raw {
		rows[i] = composer.StripANSI(r)
	}
	idx, ok := composer.ComposerRowIdx("codex", rows)
	if !ok {
		return false
	}
	var menu []string
	for i := idx - 1; i >= 0; i-- {
		if row := strings.TrimSpace(rows[i]); row != "" {
			menu = append(menu, row)
		}
	}
	if len(menu) > 0 {
		hint, rest := menu[0], menu[1:]
		switch {
		case strings.HasPrefix(hint, "enter insert") && strings.Contains(hint, "esc close"):
			for _, row := range rest[:min(2, len(rest))] {
				if row == "no matches" || strings.Contains(row, "[Skill]") || strings.Contains(row, "[App]") || strings.Contains(row, "[Plugin]") {
					return true
				}
			}
			return false
		case strings.HasPrefix(hint, "enter/tab insert · esc close"):
			if strings.Contains(hint, "↑/↓ select") {
				return true
			}
			for _, row := range rest[:min(16, len(rest))] {
				if row == "Mentions" || row == "no matches" {
					return true
				}
			}
			return false
		}
	}
	prefix, ok := strings.CutPrefix(rows[idx], "› /")
	if !ok {
		return false
	}
	prefix = strings.TrimRightFunc(prefix, unicode.IsSpace)
	if strings.IndexFunc(prefix, unicode.IsSpace) >= 0 {
		return false
	}
	for i := idx - 1; i >= 0; i-- {
		row := rows[i]
		if !strings.HasPrefix(row, "› /") && strings.HasPrefix(row, "  /") {
			continue
		}
		option, ok := strings.CutPrefix(row, "› /")
		if !ok {
			return false
		}
		command, description, ok := strings.Cut(option, "  ")
		return ok && strings.HasPrefix(command, prefix) && strings.TrimSpace(description) != ""
	}
	return false
}

func ComposerStillHolds(kind, screen, text string) bool {
	if composer.BoxShowsOurFoldedPaste(kind, screen, text) {
		return true
	}
	shown, ok := composer.ComposerTextWholeWithin(kind, screen, composer.TypedTail(text))
	return ok && composer.RowsSpellText(shown, text)
}

func MayPressRetrySubmit(kind, screen, text string, positiveEvidence, pressedAgain bool) bool {
	return !pressedAgain &&
		!positiveEvidence &&
		composer.BoxStateWithin(kind, screen, composer.TypedTail(text)) == composer.BoxNonEmpty &&
		!panetext.InvisibleReviewNotice(screen) &&
		ComposerStillHolds(kind, screen, text)
}
