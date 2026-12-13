package rewind

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const (
	ctrlCHint          = "Press Ctrl-C again to exit"
	maxSteps           = 400
	truncatedMinLines  = 4
	cutMarkMinChars    = 24
	confirmNoteOld     = "The conversation will be forked."
	confirmNoteNew     = "The conversation goes back to before this message."
	confirmTitlePrefix = "Confirm you want to restore"
)

var confirmNotes = [...]string{confirmNoteOld, confirmNoteNew}

type Menu struct {
	Selected *string
	Block    string
}

type Confirm struct {
	Quoted []string
}

func body(line string) string {
	return strings.TrimSpace(line)
}

func rewindRegion(screen string) ([]string, bool) {
	lines := composer.Lines(screen)
	title := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if body(lines[i]) == "Rewind" {
			title = i
			break
		}
	}
	if title < 0 {
		return nil, false
	}
	below := lines[title+1:]
	for _, l := range below {
		b := body(l)
		if strings.HasPrefix(strings.ToLower(b), "enter to continue") ||
			strings.HasPrefix(b, "Restore the code and/or conversation") ||
			strings.HasPrefix(b, "⚠ No code restore") ||
			strings.HasPrefix(b, confirmTitlePrefix) {
			return below, true
		}
	}
	return nil, false
}

func isOptionOne(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(strings.TrimLeft(body(line), "❯")), "1. Restore conversation")
}

func ParseMenu(screen string) (Menu, bool) {
	below, ok := rewindRegion(screen)
	if !ok {
		return Menu{}, false
	}
	bodies := make([]string, len(below))
	for i, l := range below {
		bodies[i] = body(l)
	}
	for _, l := range below {
		if isOptionOne(l) || strings.HasPrefix(body(l), confirmTitlePrefix) {
			return Menu{}, false
		}
	}
	var cursor string
	found := false
	for _, b := range bodies {
		if rest, ok := strings.CutPrefix(b, "❯"); ok {
			cursor = strings.TrimSpace(rest)
			found = true
			break
		}
	}
	if !found {
		return Menu{}, false
	}
	m := Menu{Block: strings.Join(bodies, "\n")}
	if cursor != "(current)" {
		c := cursor
		m.Selected = &c
	}
	return m, true
}

func RewindVisible(screen string) bool {
	_, ok := rewindRegion(screen)
	return ok
}

func ParseConfirm(screen string) (Confirm, bool) {
	lines := composer.Lines(screen)
	anchor := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if isConfirmNote(lines[i]) || isOptionOne(lines[i]) {
			anchor = i
			break
		}
	}
	if anchor < 0 {
		return Confirm{}, false
	}
	titled := false
	for _, l := range lines[:anchor] {
		if strings.HasPrefix(body(l), confirmTitlePrefix) {
			titled = true
			break
		}
	}
	noted := false
	optionSeen := false
	for _, l := range lines {
		if isConfirmNote(l) {
			noted = true
		}
		if isOptionOne(l) {
			optionSeen = true
		}
	}
	if !titled && !noted && !optionSeen {
		return Confirm{}, false
	}
	i := anchor
	for i > 0 && !strings.HasPrefix(body(lines[i-1]), "│") {
		i--
		if anchor-i > 6 {
			return Confirm{}, false
		}
	}
	end := i
	for i > 0 && strings.HasPrefix(body(lines[i-1]), "│") {
		i--
	}
	quoted := make([]string, 0, end-i)
	for _, l := range lines[i:end] {
		quoted = append(quoted, strings.TrimSpace(strings.TrimLeft(body(l), "│")))
	}
	if n := len(quoted); n > 0 && strings.HasPrefix(quoted[n-1], "(") && strings.HasSuffix(quoted[n-1], " ago)") {
		quoted = quoted[:n-1]
	}
	if len(quoted) == 0 {
		return Confirm{}, false
	}
	return Confirm{Quoted: quoted}, true
}

func isConfirmNote(line string) bool {
	for _, n := range confirmNotes {
		if body(line) == n {
			return true
		}
	}
	return false
}

func InRewindUI(screen string) bool {
	if _, ok := ParseMenu(screen); ok {
		return true
	}
	if _, ok := ParseConfirm(screen); ok {
		return true
	}
	return RewindVisible(screen)
}

func Squash(s string) string {
	var out strings.Builder
	rest := s
	for {
		i := strings.Index(rest, "[Image #")
		if i < 0 {
			break
		}
		out.WriteString(rest[:i])
		after := rest[i+len("[Image #"):]
		digits := 0
		for digits < len(after) && after[digits] >= '0' && after[digits] <= '9' {
			digits++
		}
		if digits > 0 && strings.HasPrefix(after[digits:], "]") {
			rest = after[digits+1:]
		} else {
			out.WriteString("[Image #")
			rest = after
		}
	}
	out.WriteString(rest)
	var clean strings.Builder
	for _, r := range out.String() {
		if !unicode.IsSpace(r) {
			clean.WriteRune(r)
		}
	}
	return clean.String()
}

func SameComposer(current, expected string) bool {
	return strings.ReplaceAll(current, "\r\n", "\n") == strings.ReplaceAll(expected, "\r\n", "\n")
}

func firstLine(text string) string {
	for _, l := range composer.Lines(text) {
		if t := strings.TrimSpace(l); t != "" {
			return t
		}
	}
	return ""
}

func EntryMatches(display, target string) bool {
	want := Squash(firstLine(target))
	if want == "" {
		return false
	}
	if head, ok := strings.CutSuffix(strings.TrimSpace(display), "…"); ok {
		h := Squash(head)
		return h != "" && strings.HasPrefix(want, h)
	}
	return Squash(display) == want
}

func ConfirmMatches(quoted []string, target string) bool {
	return confirmMatchesWithIdentity(quoted, target, false)
}

func confirmMatchesWithIdentity(quoted []string, target string, uniqueTarget bool) bool {
	shown := Squash(strings.Join(quoted, "\n"))
	want := Squash(target)
	if shown == "" {
		return false
	}
	if shown == want {
		return true
	}
	cut := len(quoted) > 0 && strings.HasSuffix(quoted[len(quoted)-1], "…")
	core := shown
	if cut {
		core = strings.TrimSuffix(shown, "…")
	}
	prefixMatches := func(full string) bool {
		if cut {
			return utf8.RuneCountInString(core) >= cutMarkMinChars && strings.HasPrefix(full, core)
		}
		return strings.HasPrefix(full, core) && len(quoted) >= truncatedMinLines
	}
	if text, header, paths, ok := attachmentTail(target); ok {
		if Squash(text) == "" {
			return false
		}
		heading := Squash(header)
		if idx := strings.LastIndex(shown, heading); idx >= 0 {
			bodyPart := shown[:idx]
			tail := shown[idx+len(heading):]
			bodyMatches := bodyPart == Squash(text)
			return bodyMatches && ((tail != "" && tail == Squash(paths)) || (tail == "" && uniqueTarget))
		}
		return uniqueTarget && prefixMatches(Squash(text))
	}
	return prefixMatches(want)
}

var attachmentHeaders = [...]string{
	"附加圖片（請讀取這個檔案來查看）：",
	"附加圖片（請讀取這些檔案來查看）：",
	"附加檔案（請讀取這個檔案來查看）：",
	"附加檔案（請讀取這些檔案來查看）：",
}

func attachmentTail(target string) (text, header, paths string, ok bool) {
	for _, h := range attachmentHeaders {
		idx := strings.LastIndex(target, h)
		if idx < 0 {
			continue
		}
		t := target[:idx]
		suffix := target[idx+len(h):]
		if !(t == "" || strings.HasSuffix(t, "\n\n")) {
			continue
		}
		p, has := strings.CutPrefix(suffix, "\n")
		if !has {
			continue
		}
		if p == "" {
			continue
		}
		allAbs := true
		for _, line := range composer.Lines(p) {
			if !strings.HasPrefix(line, "/") {
				allAbs = false
				break
			}
		}
		if allAbs {
			return t, h, p, true
		}
	}
	return "", "", "", false
}

func SameFirstLine(a, b string) bool {
	return Squash(firstLine(a)) == Squash(firstLine(b))
}

func Preview(s string, n int) string {
	one := strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(one) > n {
		return string([]rune(one)[:n]) + "…"
	}
	return one
}
