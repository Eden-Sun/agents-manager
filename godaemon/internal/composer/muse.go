package composer

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type MuseBlock int

const (
	MuseNotBlocked MuseBlock = iota
	MuseTrust
	MuseLogin
	MuseQuestion
	MuseApproval
	MuseMenu
)

const (
	museFrameTail = 24
	museLoginTail = 14
)

var musePlaceholders = []string{
	"Type @ to search and insert workspace file paths",
	"Start a message with ! to run a shell command yourself",
	"Paste an image with Ctrl+V",
	"Press Alt+V to dictate instead of typing",
	"Tab queues or steers while a run is active",
	"Press ? on an empty composer to see keyboard shortcuts",
	"Press Ctrl+O to expand collapsed tool output",
	"/side asks a quick question without touching this thread",
	"/fork branches the conversation from the latest point",
	"/goal pins a session objective with a progress bar",
	"/resume reopens a past session (--last for the latest)",
	"Ask to 'use a workflow' to fan out parallel agents on big tasks",
	"Say 'use a workflow' to fan out agents on big tasks",
	"Ask to monitor a running build or log and get pinged on changes",
	"/agent opens the subagent command center",
	"/tasks shows workflows, subagents and terminals in one place",
	"/loop 10m <prompt> schedules a recurring prompt",
	"Ctrl+B sends the selected task to the background queue",
	"/skills browses ready-made skills for repeatable procedures",
	"/plugins marketplace installs new commands and skills",
	"/effort adjusts reasoning depth vs speed",
	"/usage shows this session's token usage",
	"/export saves the conversation to a text file",
}

func IsElapsedToken(s string) bool {
	num, ok := strings.CutSuffix(s, "s")
	if !ok {
		num, ok = strings.CutSuffix(s, "m")
	}
	if !ok {
		num, ok = strings.CutSuffix(s, "h")
	}
	if !ok || num == "" {
		return false
	}
	for _, c := range num {
		if !('0' <= c && c <= '9' || c == '.') {
			return false
		}
	}
	return true
}

func anyPrefix(s string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(s, p) })
}

func museIsRule(s string) bool {
	t := strings.TrimSpace(s)
	if utf8.RuneCountInString(t) < 3 {
		return false
	}
	if strings.Trim(t, "─") == "" {
		return true
	}
	return strings.HasPrefix(t, "──") && strings.HasSuffix(t, "───")
}

func musePlainLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimRightFunc(StripANSI(l), unicode.IsSpace)
	}
	return out
}

func museFrame(lines []string) (top, bottom int, ok bool) {
	bottom = -1
	for i := len(lines) - 1; i >= max(len(lines)-museFrameTail, 0); i-- {
		if museIsRule(lines[i]) {
			bottom = i
			break
		}
	}
	for i := bottom - 1; i >= 0; i-- {
		if museIsRule(lines[i]) {
			return i, bottom, true
		}
	}
	return 0, 0, false
}

func museFrameTop(lines []string) int {
	if top, _, ok := museFrame(lines); ok {
		return top
	}
	return len(lines)
}

func museIsDuration(s string) bool {
	parts := strings.Fields(s)
	return len(parts) > 0 && !slices.ContainsFunc(parts, func(p string) bool { return !IsElapsedToken(p) })
}

func MuseIsWorkingLine(line string) bool {
	first, size := utf8.DecodeRuneInString(line)
	if first != '◇' && first != '◈' && first != '◆' {
		return false
	}
	body, ok := strings.CutSuffix(strings.TrimSpace(line[size:]), ")")
	if !ok {
		return false
	}
	at := strings.LastIndex(body, " (")
	if at < 0 {
		return false
	}
	head, parts := body[:at], strings.Split(body[at+len(" ("):], " · ")
	if !museIsDuration(parts[0]) {
		return false
	}
	switch len(parts) {
	case 1:
		return strings.HasSuffix(head, "— running") || head == "Compacting context"
	case 2:
		return strings.HasSuffix(parts[1], " to interrupt")
	}
	return false
}

func museStatusRow(lines []string, top int) (string, bool) {
	for i := top - 1; i >= 0; i-- {
		l := lines[i]
		if l != "" && !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "⚠") && !strings.HasPrefix(l, "└") && !strings.HasPrefix(l, "◆ Queued input") {
			return l, true
		}
	}
	return "", false
}

func MuseStillBusy(screen string) bool {
	lines := musePlainLines(Lines(screen))
	row, ok := museStatusRow(lines, museFrameTop(lines))
	return ok && MuseIsWorkingLine(row)
}

func MuseBlocked(screen string) MuseBlock {
	lines := musePlainLines(Lines(screen))
	var tail []string
	for i := len(lines) - 1; i >= 0 && len(tail) < museLoginTail; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			tail = append(tail, t)
		}
	}
	last := ""
	if len(tail) > 0 {
		last = tail[0]
	}
	if strings.HasPrefix(last, "Use Up/Down or 1/2, then Enter.") && slices.Contains(tail, "Do you trust this workspace?") {
		return MuseTrust
	}
	if strings.HasPrefix(last, "↓↑ to select") && strings.HasSuffix(last, "Esc to quit") &&
		slices.ContainsFunc(tail, func(l string) bool { return strings.HasPrefix(l, "Log in with browser") }) {
		return MuseLogin
	}
	recent := lines[max(len(lines)-24, 0):]
	if slices.ContainsFunc(recent, func(l string) bool { return strings.Contains(l, "You're using your quota fast") }) &&
		slices.ContainsFunc(recent, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "▸ ") }) {
		return MuseMenu
	}
	top, bottom, ok := museFrame(lines)
	if !ok {
		return MuseNotBlocked
	}
	if slices.ContainsFunc(lines[bottom+1:], func(l string) bool {
		return strings.Contains(l, "esc go back") || strings.Contains(l, "esc close")
	}) {
		return MuseMenu
	}
	inside := lines[top+1 : bottom]
	if slices.ContainsFunc(inside, func(l string) bool {
		return strings.HasPrefix(l, "⟩ ")
	}) {
		return MuseApproval
	}
	for i := top - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "⚠") {
			continue
		}
		if lines[i] != "" && !strings.HasPrefix(lines[i], " ") {
			break
		}
		l := strings.TrimSpace(lines[i])
		if strings.HasPrefix(l, "Enter to select · ↑/↓ to move") || strings.HasPrefix(l, "Review answers before submit ·") {
			return MuseQuestion
		}
	}
	return MuseNotBlocked
}

func museIsHintCell(cell Cell, marker *Cell) bool {
	if cell.Dim {
		return true
	}
	if cell.FgRGB == nil || marker == nil || marker.FgRGB == nil {
		return false
	}
	return luma(*cell.FgRGB) < 0.85*luma(*marker.FgRGB)
}

func museIsPlaceholder(text string) bool {
	return anyPrefix(strings.TrimSpace(text), musePlaceholders)
}

func MuseBoxState(screen string) BoxState {
	if MuseBlocked(screen) != MuseNotBlocked {
		return BoxUnready
	}
	raw := Lines(screen)
	lines := musePlainLines(raw)
	top, bottom, ok := museFrame(lines)
	if !ok {
		return BoxUnready
	}
	if !strings.HasPrefix(lines[top+1], "❯") {
		allIndented := true
		anyContent := false
		for _, l := range lines[top+1 : bottom] {
			if strings.TrimSpace(l) == "" {
				continue
			}
			anyContent = true
			if !strings.HasPrefix(l, "  ") {
				allIndented = false
			}
		}
		if allIndented && anyContent {
			return BoxNonEmpty
		}
		return BoxUnready
	}
	if top+1 >= bottom {
		return BoxUnready
	}
	cells := StyledCells(raw[top+1])
	marker := cells[0]
	typed := !museIsPlaceholder(strings.TrimLeft(lines[top+1], "❯")) &&
		slices.ContainsFunc(cells[1:], func(c Cell) bool { return !unicode.IsSpace(c.Ch) && !museIsHintCell(c, &marker) })
	more := slices.ContainsFunc(lines[top+2:bottom], func(l string) bool { return strings.TrimSpace(l) != "" })
	if typed || more {
		return BoxNonEmpty
	}
	return BoxEmpty
}

func MuseVisibleTailMatches(screen, sent string) (bool, bool) {
	if MuseBlocked(screen) != MuseNotBlocked {
		return false, false
	}
	lines := musePlainLines(Lines(screen))
	top, bottom, ok := museFrame(lines)
	if !ok || strings.HasPrefix(lines[top+1], "❯") {
		return false, false
	}
	var rows []string
	for _, l := range lines[top+1 : bottom] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if !strings.HasPrefix(l, "  ") {
			return false, false
		}
		rows = append(rows, strings.TrimSpace(l))
	}
	if len(rows) == 0 {
		return false, false
	}
	strip := func(s string) string {
		var b strings.Builder
		for _, r := range s {
			if !unicode.IsSpace(r) && r != '\ufe0e' && r != '\ufe0f' {
				b.WriteRune(r)
			}
		}
		return b.String()
	}
	want := strip(strings.Join(rows, ""))
	if utf8.RuneCountInString(want) < 4 {
		return false, true
	}
	return strings.HasSuffix(strip(sent), want), true
}

func MuseFirstLineInView(screen string) bool {
	lines := musePlainLines(Lines(screen))
	top, _, ok := museFrame(lines)
	return ok && strings.HasPrefix(lines[top+1], "❯")
}

func MuseAwaitsInput(screen string) bool { return MuseBoxState(screen) == BoxEmpty }

func MusePromptEchoRow(lines []string) (int, bool) {
	plain := musePlainLines(lines)
	for i := museFrameTop(plain) - 1; i >= 0; i-- {
		if rest, ok := strings.CutPrefix(plain[i], "❯ "); ok && strings.TrimSpace(rest) != "" {
			return i, true
		}
	}
	return 0, false
}

func museIsEventRow(body []string, i int) bool {
	row := body[i]
	return MuseIsWorkingLine(row) ||
		strings.HasSuffix(row, "· ctrl+o") ||
		i+1 < len(body) && strings.HasPrefix(strings.TrimLeftFunc(body[i+1], unicode.IsSpace), "└") ||
		anyPrefix(row, []string{"◆ Worked for ", "◆ Context compacted", "◆ Queued input", "◆ Interrupted"})
}

func museIsToolRecord(body []string, i int) bool {
	alone := body[i-1] == "" && (i+1 >= len(body) || body[i+1] == "")
	return alone && anyPrefix(strings.TrimLeftFunc(body[i], unicode.IsSpace),
		[]string{"Read ", "Structured user input answered", "Model interrupted"})
}

func MuseExtractReply(screen string) (string, bool) {
	lines := musePlainLines(Lines(screen))
	end, start := museFrameTop(lines), 0
	if i, ok := MusePromptEchoRow(lines); ok {
		start = min(i+1, end)
	}
	body := lines[start:end]
	at := -1
	for i := len(body) - 1; i >= 0; i-- {
		if strings.HasPrefix(body[i], "◆ ") && !museIsEventRow(body, i) {
			at = i
			break
		}
	}
	if at < 0 {
		return "", false
	}
	out := []string{strings.TrimSpace(strings.TrimPrefix(body[at], "◆ "))}
rows:
	for i := at + 1; i < len(body); i++ {
		rest, indented := strings.CutPrefix(body[i], "  ")
		switch {
		case indented && museIsToolRecord(body, i), body[i] == "":
			rest = ""
		case !indented:
			break rows
		}
		if rest != "" || out[len(out)-1] != "" {
			out = append(out, rest)
		}
	}
	text := strings.TrimSpace(strings.Join(out, "\n"))
	return text, text != ""
}
