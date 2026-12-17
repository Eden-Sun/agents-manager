package composer

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	composerHeadMin    = 4
	typedTailMaxRows   = 300
	foldedClaudePrefix = "[Pasted text #"
	foldedCodexPrefix  = "[Pasted Content "
)

func TypedTail(text string) int {
	return ComposerTailRows + min(strings.Count(text, "\n")+1, typedTailMaxRows)
}

func RowsSpellText(shown, text string) bool {
	rest := strings.TrimSpace(text)
	blankRows := 0
	for _, row := range strings.Split(shown, "\n") {
		body := strings.TrimLeftFunc(row, unicode.IsSpace)
		if body == "" {
			blankRows++
			continue
		}
		afterSeam := strings.TrimLeftFunc(rest, unicode.IsSpace)
		seam := rest[:len(rest)-len(afterSeam)]
		newlines := strings.Count(seam, "\n")
		var linesOK bool
		if blankRows > 0 {
			linesOK = newlines == blankRows+1
		} else {
			linesOK = newlines <= 1
		}
		if !linesOK || (seam == "" && len(body) < len(row)) {
			return false
		}
		afterRow, ok := strings.CutPrefix(afterSeam, body)
		if !ok {
			return false
		}
		rest = afterRow
		blankRows = 0
	}
	return rest == ""
}

func parseRustUsize(s string) (int, bool) {
	s = strings.TrimPrefix(s, "+")
	if s == "" {
		return 0, false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(s, 10, 63)
	return int(n), err == nil
}

func allASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func foldedClaudeLines(box string) (int, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(box), foldedClaudePrefix)
	if !ok {
		return 0, false
	}
	rest, ok = strings.CutSuffix(rest, " lines]")
	if !ok {
		return 0, false
	}
	id, lines, ok := strings.Cut(rest, " +")
	if !ok || !allASCIIDigits(id) {
		return 0, false
	}
	return parseRustUsize(lines)
}

func foldedCodexChars(box string) (int, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(box), foldedCodexPrefix)
	if !ok {
		return 0, false
	}
	digits, ok := strings.CutSuffix(rest, " chars]")
	if !ok || !allASCIIDigits(digits) {
		return 0, false
	}
	return parseRustUsize(digits)
}

func IsOurFoldedPaste(kind, box, sent string) bool {
	var n int
	var ok bool
	switch kinds.Harness(kind) {
	case "claude":
		n, ok = foldedClaudeLines(box)
		ok = ok && n == strings.Count(strings.TrimRightFunc(sent, unicode.IsSpace), "\n")
	case "codex":
		n, ok = foldedCodexChars(box)
		ok = ok && n == utf8.RuneCountInString(sent)
	}
	return ok && n > 0
}

func BoxShowsOurFoldedPaste(kind, screen, sent string) bool {
	box, ok := ComposerTextWholeWithin(kind, screen, TypedTail(sent))
	return ok && IsOurFoldedPaste(kind, box, sent)
}

func stripImageChip(row string) string {
	rest, ok := strings.CutPrefix(row, "[Image #")
	if !ok {
		return row
	}
	n, after, ok := strings.Cut(rest, "]")
	if !ok || !allASCIIDigits(n) {
		return row
	}
	return strings.TrimLeftFunc(after, unicode.IsSpace)
}

func nonSpaceCount(s string) int {
	n := 0
	for _, c := range s {
		if !unicode.IsSpace(c) {
			n++
		}
	}
	return n
}

func rowsWithin(shown, sent string) bool {
	var rows []string
	for _, r := range strings.Split(shown, "\n") {
		if r = strings.TrimSpace(r); r != "" {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return false
	}
	rows[0] = stripImageChip(rows[0])
	kept := rows[:0]
	for _, r := range rows {
		if r != "" {
			kept = append(kept, r)
		}
	}
	rows = kept
	if len(rows) == 0 {
		return false
	}
	total := 0
	for _, r := range rows {
		total += nonSpaceCount(r)
	}
	if total < composerHeadMin {
		return false
	}
	head, tail := rows[0], rows[1:]
	for from := 0; from <= len(sent); {
		i := strings.Index(sent[from:], head)
		if i < 0 {
			return false
		}
		at := from + i
		rest := sent[at+len(head):]
		all := true
		for _, row := range tail {
			after, ok := strings.CutPrefix(strings.TrimLeftFunc(rest, unicode.IsSpace), row)
			if !ok {
				all = false
				break
			}
			rest = after
		}
		if all {
			return true
		}
		from = at + len(head)
	}
	return false
}

func HoldsPrompt(kind, screen, sent string) bool {
	box, ok := ComposerTextWholeWithin(kind, screen, TypedTail(sent))
	if !ok {
		return TallBoxHoldsTail(kind, screen, sent)
	}
	if IsOurFoldedPaste(kind, box, sent) {
		return true
	}
	if kind == "codex" {
		return RowsSpellText(box, sent)
	}
	return rowsWithin(box, sent)
}
