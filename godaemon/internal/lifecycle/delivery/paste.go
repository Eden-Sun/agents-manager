package delivery

import (
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rewind"
)

const (
	pasteHead    = 12
	pasteHeadMin = 4
)

func ClaudeBoxMaxRows(viewportRows uint32) int {
	return max(int(viewportRows/2)-5, 0)
}

type LostHead struct {
	Agy        bool
	Rows       int
	TailOfSent bool
	Windowed   bool
	Lines      int
	Expected   int
}

func (l LostHead) Truncated(viewportRows *uint32) bool {
	if l.Agy {
		return !l.Windowed || l.Lines < l.Expected
	}
	clipped := viewportRows != nil && l.Rows >= ClaudeBoxMaxRows(*viewportRows)
	return !(l.TailOfSent && clipped)
}

func squash(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsSpace(c) {
			return -1
		}
		return c
	}, s)
}

func head(s string) string {
	r := []rune(s)
	return string(r[:min(len(r), pasteHead)])
}

func AgyComposerIsOurs(screen, sent string) bool {
	c := rewind.AgyComposerOf(composer.StripANSI(screen))
	if c == nil {
		return false
	}
	text := squash(c.Text)
	return text != "" && strings.Contains(squash(sent), text)
}

func PasteDoubled(kind, screen, sent string, tail int) bool {
	one := squash(sent)
	if one == "" {
		return false
	}
	if kind == "agy" {
		c := rewind.AgyComposerOf(composer.StripANSI(screen))
		return c != nil && squash(c.Text) == one+one
	}
	if kinds.Harness(kind) != "claude" {
		return false
	}
	rows := boxRows(kind, screen, tail)
	if rows == nil {
		return false
	}
	boxText := strings.Join(rows, "\n")
	if !strings.Contains(sent, "[Pasted text") && strings.Count(boxText, "[Pasted text") == 2 {
		return true
	}
	return squash(boxText) == one+one
}

func agyLostHead(screen, sent string) *LostHead {
	c := rewind.AgyComposerOf(composer.StripANSI(screen))
	if c == nil || strings.Contains(c.Text, "[Pasted text") || strings.Contains(c.Text, "[Image") {
		return nil
	}
	for _, l := range rustLines(sent) {
		if strings.Count(l, "─") >= 8 {
			return nil
		}
	}
	expected := len(rustLines(strings.TrimSpace(sent)))
	inBox, needle := squash(c.Text), head(squash(sent))
	if len([]rune(needle)) < pasteHeadMin || strings.Contains(inBox, needle) {
		return nil
	}
	return &LostHead{Agy: true, Windowed: c.Windowed, Lines: c.Lines, Expected: expected}
}

func FindLostHead(kind, screen, sent string, tail int) *LostHead {
	if kind == "agy" {
		return agyLostHead(screen, sent)
	}
	if kinds.Harness(kind) != "claude" {
		return nil
	}
	rows := boxRows(kind, screen, tail)
	if rows == nil {
		return nil
	}
	boxText := strings.Join(rows, "\n")
	if strings.Contains(boxText, "[Pasted text") {
		return nil
	}
	inBox, all := squash(boxText), squash(sent)
	needle := head(all)
	if len([]rune(needle)) < pasteHeadMin || strings.Contains(inBox, needle) {
		return nil
	}
	return &LostHead{Rows: len(rows), TailOfSent: inBox != "" && strings.HasSuffix(all, inBox)}
}

func boxRows(kind, screen string, tail int) []string {
	prefix, ok := composer.PromptEchoPrefix(kind)
	if !ok {
		return nil
	}
	marker := strings.TrimRightFunc(prefix, unicode.IsSpace)
	lines := rustLines(composer.PlainWithoutHints(kind, screen))
	idx := -1
	for i := len(lines) - 1; i >= max(len(lines)-tail, 0); i-- {
		if strings.HasPrefix(lines[i], marker) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	var rows []string
	for n, line := range lines[idx:] {
		row := composer.UndecorateRow(line)
		if n > 0 && composer.IsRuleRowFor(kind, row) {
			break
		}
		if n == 0 {
			row = strings.TrimSpace(strings.TrimPrefix(row, marker))
		}
		rows = append(rows, row)
	}
	for len(rows) > 0 && rows[len(rows)-1] == "" {
		rows = rows[:len(rows)-1]
	}
	return rows
}
