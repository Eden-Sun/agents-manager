package composer

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"unicode"
	"unicode/utf8"
)

const (
	ComposerTailRows        = 24
	windowRowsMax           = 400
	SuggestionMaxChars      = 500
	claudeFailedRequestHint = "Once fixed, resend your message"
)

type BoxState int

const (
	BoxEmpty BoxState = iota
	BoxNonEmpty
	BoxUnready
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

func PromptEchoPrefix(kind string) (string, bool) {
	switch kinds.Harness(kind) {
	case "claude", "grok", "muse":
		return "❯ ", true
	case "codex":
		return "› ", true
	case "agy":
		return "> ", true
	}
	return "", false
}

func promptMarker(kind string) (rune, bool) {
	prefix, ok := PromptEchoPrefix(kind)
	if !ok {
		return 0, false
	}
	r, _ := utf8.DecodeRuneInString(prefix)
	return r, true
}

func IsRuleRow(s string) bool {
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

func IsAgyUsageRule(s string) bool {
	t := strings.TrimSpace(s)
	at := strings.Index(t, "ctx ")
	if at < 0 {
		return false
	}
	rest := t[at+len("ctx "):]
	digits := len(rest) - len(strings.TrimLeft(rest, "0123456789"))
	if digits < 1 || digits > 3 || !strings.HasPrefix(rest[digits:], "%") {
		return false
	}
	left, right := t[:at], rest[digits+1:]
	if (left != "" && !strings.HasSuffix(left, " ")) || (right != "" && !strings.HasPrefix(right, " ")) {
		return false
	}
	line := strings.TrimRight(left, " ") + strings.TrimLeft(right, " ")
	return utf8.RuneCountInString(line) >= 8 && isBoxRule(line)
}

func IsRuleRowFor(kind, s string) bool {
	return IsRuleRow(s) || kind == "agy" && IsAgyUsageRule(s)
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

func IsBoxBottom(row string) bool {
	t := strings.TrimSpace(row)
	return strings.HasPrefix(t, "╰") && strings.HasSuffix(t, "╯")
}

func ComposerTail(kind string, lines []string) int {
	if kind == "codex" {
		if idx, ok := CodexComposerRow(lines); ok {
			if distance := len(lines) - idx; distance > ComposerTailRows {
				return min(distance, windowRowsMax)
			}
		}
		return ComposerTailRows
	}
	if kinds.Harness(kind) != "claude" && kind != "muse" {
		return ComposerTailRows
	}
	if _, ok := locateComposer(kind, lines, false, ComposerTailRows); ok {
		return ComposerTailRows
	}
	n := len(lines)
	rule := func(i int) bool { return IsRuleRow(strings.TrimSpace(StripANSI(lines[i]))) }
	bottom := -1
	for i := n - 1; i >= max(n-ComposerTailRows, 0); i-- {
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
	if marker < bottom && strings.HasPrefix(strings.TrimLeftFunc(StripANSI(lines[marker]), unicode.IsSpace), "❯") {
		return max(n-marker, ComposerTailRows)
	}
	return ComposerTailRows
}

func ComposerRowIdx(kind string, lines []string) (int, bool) {
	c, ok := locateComposer(kind, lines, false, ComposerTail(kind, lines))
	return c.idx, ok
}

func isParticle(c Cell) bool {
	return c.Ch >= 0x2800 && c.Ch <= 0x28FF && c.Fg && !c.Dim
}

func blankParticles(cells []Cell, drop bool) []Cell {
	if !drop {
		return cells
	}
	out := make([]Cell, len(cells))
	for i, c := range cells {
		if isParticle(c) {
			c = Cell{Ch: ' '}
		}
		out[i] = c
	}
	return out
}

func BlankCodexParticles(screen string) string {
	styled := strings.Contains(screen, "\x1b[")
	lines := Lines(screen)
	for i, l := range lines {
		lines[i] = cellsText(blankParticles(StyledCells(l), styled))
	}
	return strings.Join(lines, "\n")
}

func cellsText(cells []Cell) string {
	var b strings.Builder
	for _, c := range cells {
		b.WriteRune(c.Ch)
	}
	return b.String()
}

func locateComposer(kind string, lines []string, drop bool, tail int) (composerRow, bool) {
	glyph, ok := promptMarker(kind)
	if !ok {
		return composerRow{}, false
	}
	from := max(len(lines)-tail, 0)
	for idx := len(lines) - 1; idx >= from; idx-- {
		cells := blankParticles(StyledCells(lines[idx]), drop)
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
		if i < end && cells[i].Ch == glyph {
			row := composerRow{idx: idx, boxed: boxed, marker: marker}
			for _, c := range cells[i+1 : end] {
				row.afterGlyph = append(row.afterGlyph, hintCh{ch: c.Ch, hint: hintCell(kind, c, marker)})
			}
			return row, true
		}
	}
	return composerRow{}, false
}

func IsAgyPlaceholder(text string) bool {
	t := strings.TrimSpace(text)
	return strings.HasSuffix(t, "(shift+tab to cycle)") && strings.Contains(strings.ToLower(t), "mode:")
}

func markerRowContent(kind string, c composerRow, particles bool) []hintCh {
	content := append([]hintCh(nil), c.afterGlyph...)
	if len(content) > 0 && (content[0].ch == ' ' || content[0].ch == ' ') {
		content = content[1:]
	}
	if c.boxed || particles || kinds.Harness(kind) == "claude" || kind == "agy" || kind == "muse" {
		for len(content) > 0 && unicode.IsSpace(content[len(content)-1].ch) {
			content = content[:len(content)-1]
		}
	}
	return content
}

func hintText(content []hintCh) string {
	var b strings.Builder
	for _, h := range content {
		b.WriteRune(h.ch)
	}
	return b.String()
}

func hintRows(kind string, c composerRow, content []hintCh, lines []string, particles bool) (int, bool) {
	text := hintText(content)
	textIsPlaceholder := kind == "agy" && IsAgyPlaceholder(text)
	var visible []bool
	for _, h := range content {
		if !unicode.IsSpace(h.ch) {
			visible = append(visible, h.hint)
		}
	}
	if len(visible) == 0 {
		return 0, false
	}
	allHint := true
	for _, v := range visible {
		allHint = allHint && v
	}
	if !allHint && !textIsPlaceholder {
		return 0, false
	}
	more := 0
	for _, r := range lines[c.idx+1:] {
		cells := blankParticles(StyledCells(r), particles)
		row := cellsText(cells)
		if IsRuleRowFor(kind, row) || IsBoxBottom(row) {
			break
		}
		shown := 0
		rowAllHint := true
		for _, x := range cells {
			if unicode.IsSpace(x.Ch) || x.Ch == '│' {
				continue
			}
			shown++
			rowAllHint = rowAllHint && isHintCell(x, c.marker)
		}
		if shown == 0 || !rowAllHint {
			break
		}
		more++
	}
	return more, true
}

func plainFailedRequestHint(kind, screen string) string {
	if kinds.Harness(kind) != "claude" || !strings.Contains(screen, claudeFailedRequestHint) {
		return screen
	}
	lines := Lines(screen)
	c, ok := locateComposer(kind, lines, false, ComposerTail(kind, lines))
	if !ok {
		return screen
	}
	if strings.TrimSpace(hintText(markerRowContent(kind, c, false))) != claudeFailedRequestHint {
		return screen
	}
	plain := append([]string(nil), lines...)
	plain[c.idx] = strings.TrimRightFunc(strings.Replace(plain[c.idx], claudeFailedRequestHint, "", 1), unicode.IsSpace)
	return strings.Join(plain, "\n")
}

func PlainWithoutHints(kind, screen string) string {
	if kind == "codex" {
		screen = CodexMainConversation(screen)
	}
	if !strings.Contains(screen, "\x1b") {
		return plainFailedRequestHint(kind, screen)
	}
	lines := Lines(screen)
	particles := kind == "codex"
	plain := make([]string, len(lines))
	for i, l := range lines {
		plain[i] = StripANSI(l)
	}
	c, ok := locateComposer(kind, lines, particles, ComposerTail(kind, lines))
	if !ok {
		return strings.Join(plain, "\n")
	}
	content := markerRowContent(kind, c, particles)
	n, ok := hintRows(kind, c, content, lines, particles)
	if !ok {
		return strings.Join(plain, "\n")
	}
	cells := blankParticles(StyledCells(lines[c.idx]), particles)
	glyph, _ := promptMarker(kind)
	at := 0
	for i, x := range cells {
		if x.Ch == glyph {
			at = i
			break
		}
	}
	isPH := kind == "agy" && IsAgyPlaceholder(hintText(content))
	var row strings.Builder
	for i, x := range cells {
		if i > at && (hintCell(kind, x, c.marker) || isPH) {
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
	return strings.Join(append(plain[:c.idx+1], plain[c.idx+1+n:]...), "\n")
}

func BoxStateFor(kind, screen string) BoxState {
	if kind == "codex" {
		screen = CodexMainConversation(screen)
	}
	lines := Lines(screen)
	return BoxStateWithin(kind, screen, ComposerTail(kind, lines))
}

func BoxStateWithin(kind, screen string, tail int) BoxState {
	if kind == "muse" {
		return MuseBoxState(screen)
	}
	if kind == "codex" {
		screen = CodexMainConversation(screen)
	}
	lines := Lines(screen)
	particles := kind == "codex" && strings.Contains(screen, "\x1b[")
	c, ok := locateComposer(kind, lines, particles, tail)
	if !ok {
		return BoxUnready
	}
	if kind == "codex" {
		if idx, ok := CodexComposerRow(lines); !ok || idx != c.idx {
			return BoxUnready
		}
	}
	if kind == "agy" && !hasTopRule(lines, c.idx) {
		return BoxUnready
	}
	content := markerRowContent(kind, c, particles)
	skip, hasContent := 0, false
	if len(content) > 0 {
		if n, ok := hintRows(kind, c, content, lines, particles); ok {
			skip = n
		} else {
			hasContent = true
		}
	}
	rest := make([]string, 0, len(lines)-c.idx-1-skip)
	for _, r := range lines[c.idx+1+skip:] {
		rest = append(rest, cellsText(blankParticles(StyledCells(r), particles)))
	}
	var edge int
	switch {
	case c.boxed:
		edge = firstWithin(rest, tail, IsBoxBottom)
	case kinds.Harness(kind) == "claude" || kind == "agy":
		edge = firstWithin(rest, tail, func(r string) bool { return IsRuleRowFor(kind, strings.TrimSpace(r)) })
	case kind == "codex":
		edge = len(rest)
		for i, r := range rest {
			if strings.TrimSpace(r) == "" || !strings.HasPrefix(r, "  ") {
				edge = i
				break
			}
		}
	default:
		return BoxUnready
	}
	switch {
	case edge < 0:
		return BoxUnready
	case edge == 0 && hasContent:
		return BoxNonEmpty
	case edge == 0:
		return BoxEmpty
	default:
		return BoxNonEmpty
	}
}

func hasTopRule(lines []string, idx int) bool {
	for i := idx - 1; i >= 0 && i >= idx-6; i-- {
		if IsRuleRowFor("agy", strings.TrimSpace(StripANSI(lines[i]))) {
			return true
		}
	}
	return false
}

func firstWithin(rows []string, limit int, pred func(string) bool) int {
	for i := 0; i < len(rows) && i < limit; i++ {
		if pred(rows[i]) {
			return i
		}
	}
	return -1
}

func lonePromptRow(line string, marker rune) bool {
	var first rune
	n := 0
	for _, c := range line {
		if unicode.IsSpace(c) || strings.ContainsRune("│┃╭╮╰╯─━", c) {
			continue
		}
		if n == 0 {
			first = c
		}
		n++
		if n > 1 {
			return false
		}
	}
	return n == 1 && first == marker
}

func PaneAwaitsInput(kind, text string) bool {
	if kind == "muse" {
		return MuseAwaitsInput(text)
	}
	marker, ok := promptMarker(kind)
	if !ok {
		return false
	}
	lines := Lines(text)
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-12; i-- {
		if lonePromptRow(lines[i], marker) {
			return true
		}
	}
	return false
}

func undecorate(line string) string {
	t := strings.TrimSpace(line)
	t = strings.TrimLeft(t, "│")
	t = strings.TrimRight(t, "│")
	return strings.TrimSpace(t)
}

func UndecorateRow(line string) string {
	s := StripGrokDecor(line)
	s = strings.TrimSpace(s)
	s = strings.TrimLeft(s, "│")
	s = strings.TrimRight(s, "│")
	return strings.TrimSpace(s)
}

func undecorateFor(kind, line string) string {
	if kind == "grok" {
		return UndecorateRow(line)
	}
	return undecorate(line)
}

func StripGrokDecor(line string) string {
	s := strings.TrimRightFunc(line, unicode.IsSpace)
	s = strings.TrimRight(s, "█")
	s = strings.TrimRightFunc(s, unicode.IsSpace)
	rest, ok := strings.CutSuffix(s, " AM")
	if !ok {
		rest, ok = strings.CutSuffix(s, " PM")
	}
	if !ok {
		return s
	}
	i := strings.LastIndexByte(rest, ' ')
	if i < 0 {
		return s
	}
	head, clock := rest[:i], rest[i+1:]
	if clockLike(clock) && strings.HasSuffix(head, " ") {
		return strings.TrimRightFunc(head, unicode.IsSpace)
	}
	return s
}

func clockLike(clock string) bool {
	if len(clock) < 4 || len(clock) > 5 || strings.Count(clock, ":") != 1 {
		return false
	}
	for i := 0; i < len(clock); i++ {
		if c := clock[i]; !(c >= '0' && c <= '9' || c == ':') {
			return false
		}
	}
	return true
}

func atMarkerColumn(raw, marker string) bool {
	t := strings.TrimRightFunc(raw, unicode.IsSpace)
	body := t
	if inner, ok := strings.CutPrefix(strings.TrimLeftFunc(t, unicode.IsSpace), "│"); ok {
		body = strings.TrimPrefix(inner, " ")
	}
	return strings.HasPrefix(body, marker)
}

func continuationBody(kind, raw, trimmed string) string {
	t := strings.TrimRightFunc(raw, unicode.IsSpace)
	if (kinds.Harness(kind) != "claude" && kind != "codex") || strings.HasPrefix(strings.TrimLeftFunc(t, unicode.IsSpace), "│") {
		return trimmed
	}
	if rest, ok := strings.CutPrefix(t, "  "); ok {
		return rest
	}
	return strings.TrimLeftFunc(t, unicode.IsSpace)
}

func composerTextRows(kind, screen string, keepBlankRows bool, tail int) (string, bool) {
	if kind == "muse" && (MuseBoxState(screen) == BoxUnready || !MuseFirstLineInView(screen)) {
		return "", false
	}
	plain := PlainWithoutHints(kind, screen)
	prefix, ok := PromptEchoPrefix(kind)
	if !ok {
		return "", false
	}
	marker := strings.TrimRightFunc(prefix, unicode.IsSpace)
	if PaneAwaitsInput(kind, plain) {
		return "", false
	}
	lines := Lines(plain)
	window := ComposerTail(kind, lines)
	if tail >= 0 {
		window = min(max(tail, window), windowRowsMax)
	}
	from := max(len(lines)-window, 0)
	tl := lines[from:]
	idx := -1
	for i := len(tl) - 1; i >= 0; i-- {
		t := undecorateFor(kind, tl[i])
		if !(atMarkerColumn(tl[i], marker) && strings.HasPrefix(t, marker)) {
			continue
		}
		content := strings.TrimSpace(t[len(marker):])
		if content != "" && !(kind == "agy" && IsAgyPlaceholder(content)) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", false
	}
	codexEnd := -1
	if kind == "codex" {
		if row, ok := CodexComposerRow(lines); !ok || row != from+idx {
			return "", false
		}
		codexEnd = CodexBoundary(lines, from+idx)
	}
	var out []string
	for n, line := range tl[idx:] {
		if codexEnd >= 0 && from+idx+n >= codexEnd {
			break
		}
		row := undecorateFor(kind, line)
		var body string
		if n == 0 {
			body = strings.TrimSpace(row[len(marker):])
		} else {
			body = continuationBody(kind, line, row)
		}
		if n > 0 && ((body == "" && !keepBlankRows) || isBoxRule(body) || IsBoxBottom(body)) {
			break
		}
		if n > 0 && kind == "muse" && strings.HasPrefix(out[0], "/") {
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

func ComposerText(kind, screen string) (string, bool) {
	return composerTextRows(kind, screen, false, -1)
}

func ComposerTextWhole(kind, screen string) (string, bool) {
	return composerTextRows(kind, screen, kinds.Harness(kind) == "claude" || kind == "codex", -1)
}

func ComposerTextWholeWithin(kind, screen string, tail int) (string, bool) {
	return composerTextRows(kind, screen, kinds.Harness(kind) == "claude" || kind == "codex", tail)
}

func PromptSuggestion(kind, screen string) (string, bool) {
	if kinds.Harness(kind) != "claude" || !strings.Contains(screen, "\x1b") || BoxStateFor(kind, screen) != BoxEmpty {
		return "", false
	}
	lines := Lines(screen)
	c, ok := locateComposer(kind, lines, false, ComposerTail(kind, lines))
	if !ok {
		return "", false
	}
	content := markerRowContent(kind, c, false)
	more, ok := hintRows(kind, c, content, lines, false)
	if !ok {
		return "", false
	}
	text := strings.TrimSpace(hintText(content))
	for _, row := range lines[c.idx+1 : c.idx+1+more] {
		var b strings.Builder
		for _, x := range StyledCells(row) {
			if x.Ch != '│' {
				b.WriteRune(x.Ch)
			}
		}
		part := strings.TrimSpace(b.String())
		if part == "" {
			continue
		}
		if text != "" && text[len(text)-1] < utf8.RuneSelf && part[0] < utf8.RuneSelf {
			text += " "
		}
		text += part
	}
	if text == "" || utf8.RuneCountInString(text) > SuggestionMaxChars {
		return "", false
	}
	return text, true
}
