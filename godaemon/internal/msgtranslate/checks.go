package msgtranslate

import (
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate/zhconvert"
)

type fence struct {
	ch byte
	n  int
}

func countLeading(s string, b byte) int {
	n := 0
	for n < len(s) && s[n] == b {
		n++
	}
	return n
}

func countLeadingSpaces(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

func fenceOpen(line string) (fence, bool) {
	trimmed := strings.TrimSuffix(line, "\r")
	indent := countLeadingSpaces(trimmed)
	if indent > 3 {
		return fence{}, false
	}
	rest := trimmed[indent:]
	if rest == "" || (rest[0] != '`' && rest[0] != '~') {
		return fence{}, false
	}
	ch := rest[0]
	n := countLeading(rest, ch)
	if n < 3 || (ch == '`' && strings.Contains(rest[n:], "`")) {
		return fence{}, false
	}
	return fence{ch: ch, n: n}, true
}

func fenceClose(line string, open fence) bool {
	trimmed := strings.TrimSuffix(line, "\r")
	indent := countLeadingSpaces(trimmed)
	if indent > 3 {
		return false
	}
	rest := trimmed[indent:]
	n := countLeading(rest, open.ch)
	return n >= open.n && strings.TrimSpace(rest[n:]) == ""
}

func isATXHeading(line string) bool {
	trimmed := strings.TrimSuffix(line, "\r")
	indent := countLeadingSpaces(trimmed)
	if indent > 3 {
		return false
	}
	rest := trimmed[indent:]
	hashes := countLeading(rest, '#')
	if hashes < 1 || hashes > 6 {
		return false
	}
	if hashes == len(rest) {
		return true
	}
	return rest[hashes] == ' ' || rest[hashes] == '\t'
}

func isListItem(line string) bool {
	s := strings.TrimLeft(strings.TrimSuffix(line, "\r"), " \t")
	for _, p := range []string{"- ", "-\t", "* ", "*\t", "+ ", "+\t"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	digits := 0
	for digits < len(s) && s[digits] >= '0' && s[digits] <= '9' {
		digits++
	}
	if digits < 1 || digits > 9 {
		return false
	}
	rest := s[digits:]
	for _, p := range []string{". ", ".\t", ") ", ")\t"} {
		if strings.HasPrefix(rest, p) {
			return true
		}
	}
	return false
}

func splitTableCells(line string) ([]string, bool) {
	s := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if s == "" {
		return nil, false
	}
	var pipes []int
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) {
			i += 2
			continue
		}
		if s[i] == '|' {
			pipes = append(pipes, i)
		}
		i++
	}
	if len(pipes) == 0 {
		return nil, false
	}
	start := 0
	if pipes[0] == 0 {
		start = 1
	}
	end := len(s)
	if pipes[len(pipes)-1] == len(s)-1 && len(s)-1 >= start {
		end = len(s) - 1
	}
	if start >= end {
		return nil, false
	}
	var cells []string
	cellStart := start
	for _, p := range pipes {
		if p >= start && p < end {
			cells = append(cells, s[cellStart:p])
			cellStart = p + 1
		}
	}
	cells = append(cells, s[cellStart:end])
	return cells, true
}

func isDelimiterCell(cell string) bool {
	c := strings.TrimSpace(cell)
	inner := strings.TrimPrefix(c, ":")
	inner = strings.TrimSuffix(inner, ":")
	return inner != "" && strings.Trim(inner, "-") == ""
}

type delimiterRow struct {
	indent       string
	leadingPipe  bool
	trailingPipe bool
	cells        []string
	hasCR        bool
}

func parseDelimiterRow(line string) (delimiterRow, bool) {
	body := strings.TrimSuffix(line, "\r")
	indentLen := 0
	for indentLen < len(body) && (body[indentLen] == ' ' || body[indentLen] == '\t') {
		indentLen++
	}
	trimmed := strings.TrimRightFunc(body[indentLen:], unicode.IsSpace)
	if trimmed == "" || !strings.Contains(trimmed, "|") {
		return delimiterRow{}, false
	}
	cells, ok := splitTableCells(trimmed)
	if !ok {
		return delimiterRow{}, false
	}
	for _, c := range cells {
		if !isDelimiterCell(c) {
			return delimiterRow{}, false
		}
	}
	return delimiterRow{
		indent:       body[:indentLen],
		leadingPipe:  strings.HasPrefix(trimmed, "|"),
		trailingPipe: strings.HasSuffix(trimmed, "|"),
		cells:        cells,
		hasCR:        body != line,
	}, true
}

func tableHeaderCols(line string) (int, bool) {
	if isATXHeading(line) {
		return 0, false
	}
	if _, ok := parseDelimiterRow(line); ok {
		return 0, false
	}
	cells, ok := splitTableCells(line)
	return len(cells), ok
}

type tableShape struct {
	cols int
	rows int
}

type markdownStructure struct {
	tables        []tableShape
	codeBlocks    int
	unclosedFence bool
	headings      int
	listItems     int
}

func extractMarkdownStructure(text string) markdownStructure {
	lines := strings.Split(text, "\n")
	var s markdownStructure
	var open *fence
	for i := 0; i < len(lines); {
		line := lines[i]
		if open != nil {
			if fenceClose(line, *open) {
				open = nil
			}
			i++
			continue
		}
		if f, ok := fenceOpen(line); ok {
			open = &f
			s.codeBlocks++
			i++
			continue
		}
		if hcols, ok := tableHeaderCols(line); ok && i+1 < len(lines) {
			if d, ok := parseDelimiterRow(lines[i+1]); ok && len(d.cells) == hcols {
				i += 2
				rows := 0
				for i < len(lines) && strings.TrimSpace(lines[i]) != "" && !isFence(lines[i]) && !isATXHeading(lines[i]) && splitOK(lines[i]) {
					rows++
					i++
				}
				s.tables = append(s.tables, tableShape{cols: hcols, rows: rows})
				continue
			}
		}
		if isATXHeading(line) {
			s.headings++
		} else if isListItem(line) {
			s.listItems++
		}
		i++
	}
	s.unclosedFence = open != nil
	return s
}

func isFence(line string) bool {
	_, ok := fenceOpen(line)
	return ok
}

func splitOK(line string) bool {
	_, ok := splitTableCells(line)
	return ok
}

func roughlyMatches(src, dst int) bool {
	if src == dst {
		return true
	}
	if src == 0 {
		return dst <= 1
	}
	if dst == 0 {
		return false
	}
	diff := src - dst
	if diff < 0 {
		diff = -diff
	}
	limit := src / 3
	if limit < 1 {
		limit = 1
	}
	return diff <= limit
}

func markdownStructureMatches(source, reply string) bool {
	s, d := extractMarkdownStructure(source), extractMarkdownStructure(reply)
	if (!s.unclosedFence && d.unclosedFence) || s.codeBlocks != d.codeBlocks || len(s.tables) != len(d.tables) {
		return false
	}
	for i := range s.tables {
		st, dt := s.tables[i], d.tables[i]
		if st.cols != dt.cols || (st.rows > 0 && (dt.rows == 0 || !roughlyMatches(st.rows, dt.rows))) {
			return false
		}
	}
	return roughlyMatches(s.headings, d.headings) && roughlyMatches(s.listItems, d.listItems)
}

func normalizeSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func englishWords(line string) int {
	count := 0
	for n, tok := range strings.Split(line, "`") {
		if n%2 != 0 {
			continue
		}
		for _, w := range strings.Fields(tok) {
			if strings.HasPrefix(w, "http://") || strings.HasPrefix(w, "https://") {
				continue
			}
			if hasASCIIAlpha(w) {
				count++
			}
		}
	}
	return count
}

func hasASCIIAlpha(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return true
		}
	}
	return false
}

func partiallyUntranslated(source, reply string) bool {
	replyNorm := normalizeSpace(reply)
	var open *fence
	for _, line := range strings.Split(source, "\n") {
		if open != nil {
			if fenceClose(line, *open) {
				open = nil
			}
			continue
		}
		if f, ok := fenceOpen(line); ok {
			open = &f
			continue
		}
		if englishWords(line) >= 8 {
			needle := normalizeSpace(line)
			if needle != "" && strings.Contains(replyNorm, needle) {
				return true
			}
		}
	}
	return false
}

func hasJapaneseKana(text string) bool {
	for _, c := range text {
		if c >= 0x3040 && c <= 0x30FF {
			return true
		}
	}
	return false
}

func isMostlyEnglish(text string) bool {
	if englishByCJKRatio(text, 4) {
		return true
	}
	return englishByCJKRatio(withoutTableLines(text), 4)
}

func withoutInlineCode(line string) string {
	var b strings.Builder
	for i, tok := range strings.Split(line, "`") {
		if i%2 == 0 {
			b.WriteString(tok)
		} else {
			b.WriteByte(' ')
		}
	}
	return b.String()
}

func withoutTableLines(text string) string {
	lines := strings.Split(text, "\n")
	stripped := make([]string, len(lines))
	fenced := make([]bool, len(lines))
	inFence := false
	for i, line := range lines {
		stripped[i] = withoutInlineCode(line)
		if inFence {
			fenced[i] = true
			if strings.Count(line, "```")%2 == 1 {
				inFence = false
			}
			continue
		}
		if strings.Count(line, "```")%2 == 1 {
			fenced[i] = true
			inFence = true
		}
	}
	drop := make([]bool, len(lines))
	for i := 0; i < len(lines); {
		if fenced[i] || strings.TrimSpace(lines[i]) == "" {
			i++
			continue
		}
		j := i
		delim := -1
		for j < len(lines) && !fenced[j] && strings.TrimSpace(lines[j]) != "" {
			if delim < 0 {
				if _, ok := parseDelimiterRow(stripped[j]); ok {
					delim = j
				}
			}
			j++
		}
		tableStart := -1
		if delim >= 0 {
			tableStart = delim
			if delim > i {
				tableStart = delim - 1
			}
		}
		for k := i; k < j; k++ {
			if strings.HasPrefix(strings.TrimSpace(stripped[k]), "|") || (tableStart >= 0 && k >= tableStart) {
				drop[k] = true
			}
		}
		i = j
	}
	var kept []string
	for i, line := range lines {
		if !drop[i] {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func isMostlyEnglishReply(text string) bool {
	return englishByCJKRatio(text, 10)
}

func englishByCJKRatio(text string, maxCJKMultiple int) bool {
	var prose strings.Builder
	rest := text
	for {
		i := strings.Index(rest, "```")
		if i < 0 {
			break
		}
		prose.WriteString(rest[:i])
		prose.WriteByte(' ')
		after := rest[i+3:]
		if j := strings.Index(after, "```"); j >= 0 {
			rest = after[j+3:]
		} else {
			rest = ""
		}
	}
	prose.WriteString(rest)

	var clean strings.Builder
	for _, line := range splitInclusiveNewline(prose.String()) {
		inCode := false
		for _, tok := range strings.Split(line, "`") {
			if !inCode {
				clean.WriteString(tok)
			} else {
				clean.WriteByte(' ')
			}
			inCode = !inCode
		}
		if strings.HasSuffix(line, "\n") {
			clean.WriteByte('\n')
		}
	}

	latin, cjk := 0, 0
	for _, w := range strings.Fields(clean.String()) {
		if strings.HasPrefix(w, "http://") || strings.HasPrefix(w, "https://") {
			continue
		}
		for _, c := range w {
			if c < 128 && ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
				latin++
			} else if (c >= 0x3040 && c <= 0x30FF) || (c >= 0x3400 && c <= 0x9FFF) || (c >= 0xAC00 && c <= 0xD7AF) {
				cjk++
			}
		}
	}
	return latin >= 20 && cjk*maxCJKMultiple <= latin
}

func splitInclusiveNewline(s string) []string {
	var out []string
	for s != "" {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:i+1])
		s = s[i+1:]
	}
	return out
}

func localCheckFlags(source, reply string) map[string]any {
	flags := map[string]any{
		"untranslated":           isMostlyEnglish(source) && isMostlyEnglishReply(reply),
		"partially_untranslated": partiallyUntranslated(source, reply),
		"markdown_structure":     !markdownStructureMatches(source, reply),
		"japanese_output":        !hasJapaneseKana(source) && hasJapaneseKana(reply),
	}
	if zhconvert.IsMostlySimplified(reply) {
		flags["simplified_output"] = true
	}
	return flags
}
