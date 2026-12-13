package delivery

import (
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

type Recognizers struct {
	AgyBlockingDialog func(screen string) bool
}

func isRuleRow(s string) bool {
	return s != "" && strings.Trim(s, "─━") == ""
}

func ClaudeOpenChoiceMenu(screen string) bool {
	plain := composer.StripANSI(screen)
	lines := rustLines(plain)
	marker := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimLeftFunc(lines[i], unicode.IsSpace), "❯") {
			marker = i
			break
		}
	}
	if marker >= 0 {
		framed := marker > 0 && isRuleRow(strings.TrimSpace(lines[marker-1]))
		if framed {
			framed = false
			for _, l := range lines[marker+1:] {
				if isRuleRow(strings.TrimSpace(l)) {
					framed = true
					break
				}
			}
		}
		if framed {
			return false
		}
	}
	return tuiprompts.AwaitsMenuChoice(plain)
}

func (r Recognizers) unready(kind, screen string) bool {
	if (kind == "claude" || kind == kinds.MuseClaude) {
		if _, ok := tuiprompts.ColdResumeChoice(screen); ok || ClaudeOpenChoiceMenu(screen) {
			return true
		}
	}
	if kind == "agy" {
		return r.AgyBlockingDialog == nil || r.AgyBlockingDialog(screen)
	}
	return false
}

func (r Recognizers) BoxState(kind, screen string) composer.BoxState {
	if r.unready(kind, screen) {
		return composer.BoxUnready
	}
	return composer.BoxStateFor(kind, screen)
}

func (r Recognizers) BoxStateWithin(kind, screen string, tail int) composer.BoxState {
	if r.unready(kind, screen) {
		return composer.BoxUnready
	}
	return composer.BoxStateWithin(kind, screen, tail)
}
