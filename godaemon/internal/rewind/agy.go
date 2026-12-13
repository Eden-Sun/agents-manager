package rewind

import (
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const (
	AgyKind             = "agy"
	AgyTitle            = "Rewind Conversation"
	AgyChatOnly         = "(chat only)"
	AgyUntouched        = "Workspace and artifact files are left untouched."
	agyFooter           = "Keyboard:"
	AgyHint             = "press esc again to rewind"
	agyMaxSteps         = 400
	agyClearKeysPerLine = 3
	agyClearKeysSlack   = 6
)

func agyLines(s string) []string {
	parts := strings.Split(s, "\n")
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	for i, p := range parts {
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	return parts
}

func agyRead(p Pane) (string, *Fail) {
	raw, err := p.Read()
	if err != nil {
		return "", failf(PaneUnavailable, err.Error())
	}
	return composer.PlainWithoutHints(AgyKind, raw), nil
}

func isAgyRule(line string) bool {
	t := strings.TrimSpace(line)
	return len([]rune(t)) >= 8 && strings.Trim(t, "─") == "" || composer.IsAgyUsageRule(t)
}

func agyMoreLines(row string) (int, bool) {
	t := strings.TrimSpace(row)
	if !(strings.HasPrefix(t, "↑") || strings.HasPrefix(t, "↓")) || !(strings.HasSuffix(t, "more lines") || strings.HasSuffix(t, "more line")) {
		return 0, false
	}
	for _, w := range strings.Fields(t) {
		if n, err := strconv.ParseUint(w, 10, 64); err == nil {
			return int(n), true
		}
	}
	return 0, false
}

type AgyComposer struct {
	Text     string
	Windowed bool
	Lines    int
}

func AgyComposerOf(screen string) *AgyComposer {
	lines := agyLines(screen)
	var rules []int
	for i, l := range lines {
		if isAgyRule(l) {
			rules = append(rules, i)
		}
	}
	n := len(rules)
	if n < 2 {
		return nil
	}
	top, bottom := rules[n-2], rules[n-1]
	rows := lines[top+1 : bottom]
	if len(rows) == 0 {
		return nil
	}
	first := rows[0]
	var head string
	switch {
	case strings.HasPrefix(first, "> "):
		head = first[2:]
	case strings.TrimRight(first, " \t") == ">":
		head = ""
	default:
		return nil
	}
	out := []string{strings.TrimRight(head, " \t")}
	for _, r := range rows[1:] {
		if strings.HasPrefix(r, "  ") {
			out = append(out, strings.TrimRight(r[2:], " \t"))
		} else {
			out = append(out, strings.TrimRight(strings.TrimLeft(r, " \t"), " \t"))
		}
	}
	hidden := 0
	windowed := false
	var visible []string
	for _, r := range out {
		if n, ok := agyMoreLines(r); ok {
			hidden += n
			windowed = true
			continue
		}
		visible = append(visible, r)
	}
	text := strings.TrimSpace(strings.Join(visible, "\n"))
	if text == "" {
		return nil
	}
	return &AgyComposer{Text: text, Windowed: windowed, Lines: len(visible) + hidden}
}

func AgyComposerText(screen string) (string, bool) {
	c := AgyComposerOf(screen)
	if c == nil {
		return "", false
	}
	return c.Text, true
}

type agyCursor struct {
	current bool
	index   int
}

type AgyMenu struct {
	ChatOnly bool
	Entries  []string
	Cursor   agyCursor
	Block    string
}

func agyBody(line string) string {
	return strings.TrimSpace(line)
}

func agyMenuRegion(screen string) (int, []string, bool) {
	lines := agyLines(screen)
	title := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(agyBody(lines[i]), AgyTitle) {
			title = i
			break
		}
	}
	if title < 0 {
		return 0, nil, false
	}
	footer := -1
	for i := title + 1; i < len(lines); i++ {
		if strings.HasPrefix(agyBody(lines[i]), agyFooter) {
			footer = i
			break
		}
	}
	if footer < 0 {
		return 0, nil, false
	}
	return title, lines[title+1 : footer], true
}

func AgyUIOpen(screen string) bool {
	_, _, ok := agyMenuRegion(screen)
	return ok
}

func agyIsMeta(b string) bool {
	return strings.HasPrefix(b, "(") && (strings.Contains(b, " ago)") || strings.HasPrefix(b, "(just now)"))
}

func AgyParseMenu(screen string) *AgyMenu {
	title, region, ok := agyMenuRegion(screen)
	if !ok {
		return nil
	}
	lines := agyLines(screen)
	chatOnly := false
	if strings.Contains(agyBody(lines[title]), AgyChatOnly) {
		for _, l := range region {
			if agyBody(l) == AgyUntouched {
				chatOnly = true
				break
			}
		}
	}
	var entries []string
	var cursor *agyCursor
	for _, line := range region {
		isCursor := strings.HasPrefix(line, "> ")
		rest := line
		if isCursor {
			rest = line[2:]
		}
		b := strings.TrimSpace(rest)
		if b == "" || b == AgyUntouched || (strings.HasPrefix(b, "[") && strings.HasSuffix(b, "]")) || agyIsMeta(b) {
			continue
		}
		if b == "(current)" {
			if isCursor {
				cursor = &agyCursor{current: true}
			}
			continue
		}
		if isCursor {
			cursor = &agyCursor{index: len(entries)}
		}
		entries = append(entries, b)
	}
	var blocks []string
	for _, l := range region {
		b := agyBody(l)
		if !agyIsMeta(b) {
			blocks = append(blocks, b)
		}
	}
	if cursor == nil {
		return nil
	}
	return &AgyMenu{ChatOnly: chatOnly, Entries: entries, Cursor: *cursor, Block: strings.Join(blocks, "\n")}
}

func (m *AgyMenu) CursorText() (string, bool) {
	if m.Cursor.current || m.Cursor.index >= len(m.Entries) {
		return "", false
	}
	return m.Entries[m.Cursor.index], true
}

func agyEntryMatches(display, target string) bool {
	if text, header, paths, ok := attachmentTail(target); ok {
		return agyAttachmentEntryMatches(display, text, header, paths)
	}
	want := Squash(target)
	if want == "" {
		return false
	}
	shown := strings.TrimSpace(display)
	if head, cut := strings.CutSuffix(shown, "..."); cut {
		h := Squash(head)
		return h != "" && strings.HasPrefix(want, h)
	}
	return Squash(shown) == want
}

func agyAttachmentRow(display, text, header string) (bool, string, bool) {
	shown := strings.TrimSpace(display)
	shown, cut := strings.CutSuffix(shown, "...")
	shown = Squash(shown)
	want := Squash(text)
	head := Squash(header)
	if !cut {
		idx := strings.LastIndex(shown, head)
		if idx < 0 {
			return false, "", false
		}
		body, tail := shown[:idx], shown[idx+len(head):]
		if body != want {
			return false, "", false
		}
		return true, tail, true
	}
	rest, ok := strings.CutPrefix(shown, want)
	if !ok {
		return false, "", false
	}
	if rest != "" && strings.HasPrefix(head, rest) {
		return false, "", true
	}
	return false, "", false
}

func agyAttachmentEntryMatches(display, text, header, paths string) bool {
	if Squash(text) == "" {
		shown := Squash(strings.TrimSpace(display))
		idx := strings.LastIndex(shown, Squash(header))
		if idx < 0 {
			return false
		}
		body, tail := shown[:idx], shown[idx+len(Squash(header)):]
		return body == "" && tail != "" && tail == Squash(paths)
	}
	full, tail, ok := agyAttachmentRow(display, text, header)
	if !ok {
		return false
	}
	if full {
		return tail == "" || tail == Squash(paths)
	}
	return true
}

func AgyBodyHit(display, target string) bool {
	text, header, _, ok := attachmentTail(target)
	if !ok {
		return agyEntryMatches(display, target)
	}
	if Squash(text) == "" {
		return agyEntryMatches(display, target)
	}
	if _, _, hit := agyAttachmentRow(display, text, header); hit {
		return true
	}
	shown := strings.TrimSpace(display)
	return !strings.HasSuffix(shown, "...") && Squash(shown) == Squash(text)
}

func AgySentMatches(delivered, target string) bool {
	if text, _, _, ok := attachmentTail(target); ok && Squash(text) != "" {
		return Squash(agyBodyOf(delivered)) == Squash(text)
	}
	return Squash(target) != "" && Squash(delivered) == Squash(target)
}

func agyBodyOf(target string) string {
	if text, _, _, ok := attachmentTail(target); ok {
		return text
	}
	return target
}

func AgySameWhole(a, b string) bool {
	sa := Squash(a)
	return sa != "" && sa == Squash(b)
}

func AgyRefillMatches(c *AgyComposer, target string) bool {
	if c.Windowed {
		return isRefillOf(c.Text, target)
	}
	return Squash(c.Text) == Squash(target)
}

func agyStepMenu(d *Driver, menu *AgyMenu, key string) (*AgyMenu, *Fail) {
	if f := d.keys(key); f != nil {
		return nil, f
	}
	prev := menu.Block
	next, ok, f := agyWait(d, d.Timing.StepWait, func(s string) (*AgyMenu, bool) {
		m := AgyParseMenu(s)
		return m, m != nil && m.ChatOnly && m.Block != prev
	})
	if f != nil || !ok {
		return nil, f
	}
	return next, nil
}

func agyWait[T any](d *Driver, timeout time.Duration, f func(string) (T, bool)) (T, bool, *Fail) {
	var zero T
	deadline := time.Now().Add(timeout)
	for {
		s, fail := agyRead(d.Pane)
		if fail != nil {
			return zero, false, fail
		}
		if v, ok := f(s); ok {
			return v, true, nil
		}
		if !time.Now().Before(deadline) {
			return zero, false, nil
		}
		time.Sleep(d.Timing.Poll)
	}
}

func (d *Driver) agyBackOut() {
	for i := 0; i < 3; i++ {
		s, fail := agyRead(d.Pane)
		if fail != nil || !AgyUIOpen(s) {
			return
		}
		_ = d.keys("Escape")
		if _, ok, _ := agyWait(d, d.Timing.MenuWait, func(s string) (struct{}, bool) { return struct{}{}, !AgyUIOpen(s) }); ok {
			return
		}
	}
}

func (d *Driver) agyOpenMenu(hasHint bool) (*AgyMenu, *Fail) {
	opened := false
	if hasHint {
		if f := d.keys("Escape"); f != nil {
			return nil, f
		}
		type probe int
		const (
			probeOpen probe = iota
			probeHint
		)
		first, ok, f := agyWait(d, d.Timing.MenuWait, func(s string) (probe, bool) {
			if AgyUIOpen(s) {
				return probeOpen, true
			}
			if strings.Contains(s, AgyHint) {
				return probeHint, true
			}
			return 0, false
		})
		if f != nil {
			return nil, f
		}
		if ok {
			switch first {
			case probeOpen:
				opened = true
			case probeHint:
				if f := d.keys("Escape"); f != nil {
					return nil, f
				}
				if _, ok, f := agyWait(d, d.Timing.MenuWait, func(s string) (struct{}, bool) { return struct{}{}, AgyUIOpen(s) }); f != nil {
					return nil, f
				} else if ok {
					opened = true
				} else {
					if f := d.keys("Escape", "Escape"); f != nil {
						return nil, f
					}
					_, ok, f := agyWait(d, d.Timing.MenuWait, func(s string) (struct{}, bool) { return struct{}{}, AgyUIOpen(s) })
					if f != nil {
						return nil, f
					}
					opened = ok
				}
			}
		}
	} else {
		if f := d.keys("Escape", "Escape"); f != nil {
			return nil, f
		}
		_, ok, f := agyWait(d, d.Timing.MenuWait, func(s string) (struct{}, bool) { return struct{}{}, AgyUIOpen(s) })
		if f != nil {
			return nil, f
		}
		opened = ok
	}
	if !opened {
		return nil, failf(MenuNotShown, "")
	}
	s, fail := agyRead(d.Pane)
	if fail != nil {
		return nil, fail
	}
	if m := AgyParseMenu(s); m != nil && m.ChatOnly {
		return m, nil
	}
	d.agyBackOut()
	return nil, failf(MenuNotShown, "")
}

func (d *Driver) AgyDrive(target string, skip, expected int) (Done, *Fail) {
	s, fail := agyRead(d.Pane)
	if fail != nil {
		return Done{}, fail
	}
	if AgyUIOpen(s) {
		return Done{}, failf(UiBusy, "")
	}
	if _, has := AgyComposerText(s); has {
		return Done{}, failf(ComposerBusy, "")
	}
	menu, fail := d.agyOpenMenu(strings.Contains(s, AgyHint))
	if fail != nil {
		return Done{}, fail
	}
	if _, _, _, isAttach := attachmentTail(target); expected == 1 && !isAttach {
		found := false
		for i := 0; i < agyMaxSteps; i++ {
			if t, ok := menu.CursorText(); ok && agyEntryMatches(t, target) {
				found = true
				break
			}
			next, f := agyStepMenu(d, menu, "Up")
			if f != nil {
				return Done{}, f
			}
			if next == nil {
				break
			}
			menu = next
		}
		if !found {
			d.agyBackOut()
			return Done{}, failf(NotInMenu, "")
		}
		if !menu.Cursor.current && menu.Cursor.index == 0 {
			above, f := agyStepMenu(d, menu, "Up")
			if f != nil {
				return Done{}, f
			}
			if above == nil {
				d.agyBackOut()
				return Done{}, failf(FirstMessage, "")
			}
			back, f := agyStepMenu(d, above, "Down")
			if f != nil {
				return Done{}, f
			}
			if back == nil {
				d.agyBackOut()
				return Done{}, failf(NotInMenu, "")
			}
		}
	} else {
		steps, seen, foundAt := 0, 0, 0
		reachedTop := false
		for i := 0; i < agyMaxSteps; i++ {
			next, f := agyStepMenu(d, menu, "Up")
			if f != nil {
				return Done{}, f
			}
			if next == nil {
				reachedTop = true
				break
			}
			steps++
			menu = next
			if t, ok := menu.CursorText(); ok && AgyBodyHit(t, target) {
				if seen == skip && foundAt == 0 {
					foundAt = steps
				}
				seen++
			}
		}
		if !reachedTop {
			d.agyBackOut()
			return Done{}, failf(NotInMenu, "")
		}
		if seen != expected {
			d.agyBackOut()
			return Done{}, failf(NotInMenu, "")
		}
		if foundAt == 0 {
			d.agyBackOut()
			return Done{}, failf(NotInMenu, "")
		}
		if foundAt == steps {
			d.agyBackOut()
			return Done{}, failf(FirstMessage, "")
		}
		for i := foundAt; i < steps; i++ {
			next, f := agyStepMenu(d, menu, "Down")
			if f != nil {
				return Done{}, f
			}
			if next == nil {
				d.agyBackOut()
				return Done{}, failf(NotInMenu, "")
			}
			menu = next
		}
	}

	s, fail = agyRead(d.Pane)
	if fail != nil {
		return Done{}, fail
	}
	now := AgyParseMenu(s)
	if now == nil || !now.ChatOnly {
		d.agyBackOut()
		return Done{}, failf(NotInMenu, "")
	}
	shown, has := now.CursorText()
	if !has || !agyEntryMatches(shown, target) {
		d.agyBackOut()
		return Done{}, failf(TextMismatch, shown)
	}

	if f := d.keys("Enter"); f != nil {
		return Done{}, f
	}
	view, ok, f := agyWait(d, d.Timing.RestoreWait, func(s string) (*AgyComposer, bool) {
		if AgyUIOpen(s) {
			return nil, false
		}
		return AgyComposerOf(s), true
	})
	if f != nil {
		return Done{}, f
	}
	if !ok || view == nil {
		return Done{}, failf(Unconfirmed, "")
	}
	if !AgyRefillMatches(view, target) {
		return Done{}, failf(Unconfirmed, "")
	}
	cleared, f := d.agyClearRefill(view.Text, target)
	if f != nil {
		return Done{}, f
	}
	return Done{PaneCleared: cleared}, nil
}

func (d *Driver) agyClearRefill(text, target string) (bool, *Fail) {
	if isRefillOf(text, target) {
		return d.AgyClearAll(max(1, countLines(target)))
	}
	return false, nil
}

func countLines(s string) int {
	return len(agyLines(s))
}

func (d *Driver) AgyClearAll(lines int) (bool, *Fail) {
	capKeys := agyClearKeysPerLine*max(lines, 1) + agyClearKeysSlack
	for i := 0; i < capKeys; i++ {
		s, fail := agyRead(d.Pane)
		if fail != nil {
			return false, fail
		}
		if AgyUIOpen(s) {
			return false, nil
		}
		if _, has := AgyComposerText(s); !has {
			return true, nil
		}
		if f := d.keys("ctrl+u"); f != nil {
			return false, f
		}
		time.Sleep(d.Timing.Poll)
	}
	s, fail := agyRead(d.Pane)
	if fail != nil {
		return false, fail
	}
	_, has := AgyComposerText(s)
	return !AgyUIOpen(s) && !has, nil
}
