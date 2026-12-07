package composer

import (
	"strings"
	"unicode"
)

const (
	claudeGlyph       = '❯'
	claudePrompt      = "❯"
	ComposerTailRows  = 24
	maxWindowRows     = 400
	failedRequestHint = "Once fixed, resend your message"
)

type composerRow struct {
	idx        int
	boxed      bool
	afterGlyph []hintCh
	marker     *Cell
}

type hintCh struct {
	ch   rune
	hint bool
}

func isRuleRow(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("─━-=_╭╮╰╯", c) {
			return false
		}
	}
	return true
}

func isBoxRule(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("─━", c) {
			return false
		}
	}
	return true
}

func isBoxBottom(row string) bool {
	t := strings.TrimSpace(row)
	return strings.HasPrefix(t, "╰") && strings.HasSuffix(t, "╯")
}

func locateComposer(lines []string, tail int) (composerRow, bool) {
	from := len(lines) - tail
	if from < 0 {
		from = 0
	}
	for idx := len(lines) - 1; idx >= from; idx-- {
		cells := StyledCells(lines[idx])
		i := -1
		for k, c := range cells {
			if !unicode.IsSpace(c.Ch) {
				i = k
				break
			}
		}
		if i < 0 {
			continue
		}
		boxed := cells[i].Ch == '│'
		end := len(cells)
		if boxed {
			i++
			for i < end && cells[i].Ch == ' ' {
				i++
			}
			for end > i && unicode.IsSpace(cells[end-1].Ch) {
				end--
			}
			if end > i && cells[end-1].Ch == '│' {
				end--
			}
		}
		var marker *Cell
		if i < len(cells) {
			m := cells[i]
			marker = &m
		}
		if i < end && cells[i].Ch == claudeGlyph {
			row := composerRow{idx: idx, boxed: boxed, marker: marker}
			for _, c := range cells[i+1 : end] {
				row.afterGlyph = append(row.afterGlyph, hintCh{ch: c.Ch, hint: isHintCell(c, marker)})
			}
			return row, true
		}
	}
	return composerRow{}, false
}

func composerTail(lines []string) int {
	if _, ok := locateComposer(lines, ComposerTailRows); ok {
		return ComposerTailRows
	}
	n := len(lines)
	rule := func(i int) bool { return isRuleRow(strings.TrimSpace(StripANSI(lines[i]))) }
	bottom := -1
	for i := n - 1; i >= 0 && i >= n-ComposerTailRows; i-- {
		if rule(i) {
			bottom = i
			break
		}
	}
	if bottom < 0 {
		return ComposerTailRows
	}
	top := -1
	for i := bottom - 1; i >= 0; i-- {
		if rule(i) {
			top = i
			break
		}
	}
	if top < 0 {
		return ComposerTailRows
	}
	marker := top + 1
	if marker < bottom && strings.HasPrefix(strings.TrimLeftFunc(StripANSI(lines[marker]), unicode.IsSpace), claudePrompt) {
		return max(n-marker, ComposerTailRows)
	}
	return ComposerTailRows
}

func markerRowContent(c composerRow) []hintCh {
	content := append([]hintCh(nil), c.afterGlyph...)
	if len(content) > 0 && (content[0].ch == ' ' || content[0].ch == ' ') {
		content = content[1:]
	}
	for len(content) > 0 && unicode.IsSpace(content[len(content)-1].ch) {
		content = content[:len(content)-1]
	}
	return content
}

func hintRows(c composerRow, content []hintCh, lines []string) (int, bool) {
	var visible []bool
	for _, h := range content {
		if !unicode.IsSpace(h.ch) {
			visible = append(visible, h.hint)
		}
	}
	if len(visible) == 0 {
		return 0, false
	}
	for _, v := range visible {
		if !v {
			return 0, false
		}
	}
	more := 0
	for _, r := range lines[c.idx+1:] {
		cells := StyledCells(r)
		row := cellsText(cells)
		if isRuleRow(row) || isBoxBottom(row) {
			break
		}
		shown := 0
		allHint := true
		for _, x := range cells {
			if unicode.IsSpace(x.Ch) || x.Ch == '│' {
				continue
			}
			shown++
			if !isHintCell(x, c.marker) {
				allHint = false
				break
			}
		}
		if shown == 0 || !allHint {
			break
		}
		more++
	}
	return more, true
}

func cellsText(cells []Cell) string {
	var b strings.Builder
	for _, c := range cells {
		b.WriteRune(c.Ch)
	}
	return b.String()
}

func plainFailedRequestHint(screen string) string {
	if !strings.Contains(screen, failedRequestHint) {
		return screen
	}
	lines := Lines(screen)
	c, ok := locateComposer(lines, composerTail(lines))
	if !ok {
		return screen
	}
	var content strings.Builder
	for _, h := range markerRowContent(c) {
		content.WriteRune(h.ch)
	}
	if strings.TrimSpace(content.String()) != failedRequestHint {
		return screen
	}
	plain := append([]string(nil), lines...)
	plain[c.idx] = strings.TrimRightFunc(strings.Replace(plain[c.idx], failedRequestHint, "", 1), unicode.IsSpace)
	return strings.Join(plain, "\n")
}

func PlainWithoutHints(screen string) string {
	if !strings.Contains(screen, "\x1b") {
		return plainFailedRequestHint(screen)
	}
	lines := Lines(screen)
	plain := make([]string, len(lines))
	for i, l := range lines {
		plain[i] = StripANSI(l)
	}
	if c, ok := locateComposer(lines, composerTail(lines)); ok {
		content := markerRowContent(c)
		if n, ok := hintRows(c, content, lines); ok {
			cells := StyledCells(lines[c.idx])
			at := 0
			for i, x := range cells {
				if x.Ch == claudeGlyph {
					at = i
					break
				}
			}
			var row strings.Builder
			for i, x := range cells {
				if i > at && isHintCell(x, c.marker) {
					row.WriteRune(' ')
				} else {
					row.WriteRune(x.Ch)
				}
			}
			if c.boxed {
				plain[c.idx] = row.String()
			} else {
				plain[c.idx] = strings.TrimRightFunc(row.String(), unicode.IsSpace)
			}
			plain = append(plain[:c.idx+1], plain[c.idx+1+n:]...)
		}
	}
	return strings.Join(plain, "\n")
}

func undecorate(line string) string {
	t := strings.TrimSpace(line)
	t = strings.TrimLeft(t, "│")
	t = strings.TrimRight(t, "│")
	return strings.TrimSpace(t)
}

func atMarkerColumn(raw, marker string) bool {
	t := strings.TrimRightFunc(raw, unicode.IsSpace)
	var body string
	if inner, ok := strings.CutPrefix(strings.TrimLeftFunc(t, unicode.IsSpace), "│"); ok {
		body = strings.TrimPrefix(inner, " ")
	} else {
		body = t
	}
	return strings.HasPrefix(body, marker)
}

func continuationBody(raw, trimmed string) string {
	t := strings.TrimRightFunc(raw, unicode.IsSpace)
	if strings.HasPrefix(strings.TrimLeftFunc(t, unicode.IsSpace), "│") {
		return trimmed
	}
	if rest, ok := strings.CutPrefix(t, "  "); ok {
		return rest
	}
	return strings.TrimLeftFunc(t, unicode.IsSpace)
}

func awaitsInput(text string) bool {
	ls := Lines(text)
	for i := len(ls) - 1; i >= 0 && i >= len(ls)-12; i-- {
		var first rune
		count := 0
		matched := true
		for _, c := range ls[i] {
			if unicode.IsSpace(c) || strings.ContainsRune("│┃╭╮╰╯─━", c) {
				continue
			}
			count++
			if count == 1 {
				first = c
			} else {
				matched = false
				break
			}
		}
		if count == 1 && matched && first == claudeGlyph {
			return true
		}
	}
	return false
}

func composerTextRows(screen string, keepBlankRows bool, tail int) (string, bool) {
	plain := PlainWithoutHints(screen)
	if awaitsInput(plain) {
		return "", false
	}
	lines := Lines(plain)
	window := composerTail(lines)
	if tail >= 0 {
		if tail > window {
			window = tail
		}
		if window > maxWindowRows {
			window = maxWindowRows
		}
	}
	from := len(lines) - window
	if from < 0 {
		from = 0
	}
	tl := lines[from:]
	idx := -1
	for i := len(tl) - 1; i >= 0; i-- {
		t := undecorate(tl[i])
		if !(atMarkerColumn(tl[i], claudePrompt) && strings.HasPrefix(t, claudePrompt)) {
			continue
		}
		content := strings.TrimSpace(t[len(claudePrompt):])
		if content != "" {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", false
	}
	var out []string
	for n, line := range tl[idx:] {
		row := undecorate(line)
		var body string
		if n == 0 {
			body = strings.TrimSpace(row[len(claudePrompt):])
		} else {
			body = continuationBody(line, row)
		}
		if n > 0 && ((body == "" && !keepBlankRows) || isBoxRule(body) || isBoxBottom(body)) {
			break
		}
		out = append(out, body)
	}
	joined := strings.TrimSpace(strings.Join(out, "\n"))
	if joined == "" {
		return "", false
	}
	return joined, true
}

func ComposerText(screen string) (string, bool) {
	return composerTextRows(screen, false, -1)
}

func ComposerTextWhole(screen string) (string, bool) {
	return composerTextRows(screen, true, -1)
}

func ComposerTextWholeWithin(screen string, tail int) (string, bool) {
	return composerTextRows(screen, true, tail)
}
