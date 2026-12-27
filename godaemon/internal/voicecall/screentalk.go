package voicecall

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	keptEntries  = 40
	neighbours   = 3
	spinnerSigns = "✻✽✶✳✢·*∗"

	introLeast = 5
	introExtra = 4
)

func (c *Call) followScreen(ctx context.Context, heard *heardTalk) {
	t := time.NewTicker(c.s.Timing.Talk)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID)
		if err != nil {
			continue
		}
		fresh := heard.next(readTalk(screen))
		c.mu.Lock()
		for _, said := range fresh {
			said.Intro = said.Who == WhoUser && c.isIntroLocked(said.Text)
			c.sendLocked(said)
		}
		c.mu.Unlock()
	}
}

func (c *Call) isIntroLocked(text string) bool {
	if c.meeting == nil || !time.Now().Before(c.introUntil) {
		return false
	}
	is, whole := introLine(c.meeting.Sentence, text)
	if whole && len(c.intro) == 0 {
		c.introUntil = time.Time{}
	}
	return is
}

var introScript = strings.NewReplacer("這", "这", "場", "场", "會", "会", "議", "议", "裡", "里", "裏", "里", "雞", "鸡", "麼", "么", "誰", "谁", "嗎", "吗")

func introLine(sentence, text string) (is, whole bool) {
	plain := func(s string) []rune {
		return []rune(strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, introScript.Replace(s)))
	}
	want, got := plain(sentence), plain(text)
	for _, asks := range []string{"什么", "谁", "吗"} {
		if strings.Contains(string(got), asks) {
			return false, false
		}
	}
	same := 0
	for _, k := range align(want, got, func(a, b rune) int {
		if a == b {
			return 1
		}
		return 0
	}) {
		if k >= 0 {
			same++
			whole = whole || k >= len(want)/2
		}
	}
	is = same >= introLeast && len(got)-same <= len(want)-same+introExtra
	return is, is && whole
}

type talkRow struct {
	Said
	line *heardLine
}

type heardLine struct {
	Said
	above, below []Said
}

type talkScreen struct {
	rows []talkRow
	live bool
}

func readTalk(screen string) talkScreen {
	var lines []string
	for _, l := range strings.Split(screen, "\n") {
		lines = append(lines, strings.TrimRight(strings.ReplaceAll(l, "\u00a0", " "), " \r"))
	}
	var out talkScreen
	for i := len(lines) - 1; i > 0; i-- {
		if strings.HasPrefix(lines[i], "❯") && strings.HasPrefix(lines[i-1], "─") {
			out.live, lines = true, lines[:i-1]
			break
		}
	}
	open := false
	for _, l := range lines {
		user, isUser := strings.CutPrefix(l, "User (voice):")
		claude, isClaude := strings.CutPrefix(l, "Claude (voice):")
		text := strings.TrimSpace(l)
		switch {
		case isUser:
			out.rows, open = append(out.rows, talkRow{Said: Said{Who: WhoUser, Text: strings.TrimSpace(user)}}), true
		case isClaude:
			out.rows, open = append(out.rows, talkRow{Said: Said{Who: WhoClaude, Text: strings.TrimSpace(claude)}}), true
		case text == "" || strings.HasPrefix(l, "─"):
			open = false
		case open && !strings.HasPrefix(l, "❯"):
			last := &out.rows[len(out.rows)-1]
			last.Text = joinWrapped(last.Text, text)
		default:
			open = false
			if sign, _, ok := strings.Cut(text, " "); !ok || !strings.Contains(spinnerSigns, sign) {
				out.rows = append(out.rows, talkRow{Said: Said{Text: text}})
			}
		}
	}
	out.rows = slices.DeleteFunc(out.rows, func(r talkRow) bool { return r.Text == "" })
	return out
}

func joinWrapped(a, b string) string {
	if a == "" || b == "" || a[len(a)-1] >= 0x80 || b[0] >= 0x80 {
		return a + b
	}
	return a + " " + b
}

func (s Said) grownFrom(old Said) bool {
	return s.Who == old.Who && strings.HasPrefix(s.Text, old.Text)
}

type heardTalk struct {
	begun bool
	known []*heardLine
	shown []talkRow
}

func (h *heardTalk) next(now talkScreen) (fresh []Said) {
	first := !h.begun
	h.begun = true
	rows := now.rows
	if len(rows) == 0 {
		return nil
	}
	same := align(h.shown, rows, func(old, now talkRow) int {
		switch {
		case old.Said == now.Said:
			return 2
		case now.Who != "" && now.grownFrom(old.Said):
			return 1
		}
		return 0
	})
	near := func(i, step int) (out []Said) {
		for k := i + step; k >= 0 && k < len(rows) && len(out) < neighbours; k += step {
			out = append(out, rows[k].Said)
		}
		return out
	}
	taken := map[*heardLine]bool{}
	for i, k := range same {
		if k < 0 {
			continue
		}
		line := h.shown[k].line
		if line != nil && line.Said != rows[i].Said && differ(line.above, near(i, -1)) {
			same[i] = -1
			continue
		}
		rows[i].line, taken[line] = line, true
	}
	anchor := slices.IndexFunc(same, func(k int) bool { return k >= 0 })
	last := -1
	for i := range rows {
		last = max(last, same[i])
		if rows[i].Who == "" {
			continue
		}
		line, above, below := rows[i].line, near(i, -1), near(i, 1)
		if line == nil {
			follows := now.live && last >= 0 && last == len(h.shown)-1
			for _, old := range slices.Backward(h.known) {
				if !taken[old] && rows[i].grownFrom(old.Said) && (i < anchor || old.stood(above, below, follows)) {
					line = old
					break
				}
			}
		}
		if line == nil {
			line = &heardLine{}
			h.known = append(h.known, line)
			if !first {
				fresh = append(fresh, rows[i].Said)
			}
		}
		taken[line], rows[i].line, line.Said = true, line, rows[i].Said
		if len(above) >= len(line.above) {
			line.above = above
		}
		if len(below) >= len(line.below) {
			line.below = below
		}
	}
	h.shown = rows
	h.known = slices.Clone(h.known[max(0, len(h.known)-keptEntries):])
	return fresh
}

func differ(a, b []Said) bool {
	n := min(len(a), len(b))
	return !slices.Equal(a[:n], b[:n])
}

func agree(a, b []Said) bool { return len(a) > 0 && len(b) > 0 && !differ(a, b) }

func (l *heardLine) stood(above, below []Said, follows bool) bool {
	sameAbove, sameBelow := agree(l.above, above), agree(l.below, below)
	if follows {
		return sameAbove && (sameBelow || len(l.below)+len(below) == 0)
	}
	return sameAbove && !differ(l.below, below) || sameBelow && !differ(l.above, above)
}

func align[T any](old, now []T, score func(old, now T) int) []int {
	best := make([][]int, len(old)+1)
	for k := range best {
		best[k] = make([]int, len(now)+1)
	}
	for k := len(old) - 1; k >= 0; k-- {
		for i := len(now) - 1; i >= 0; i-- {
			best[k][i] = max(best[k+1][i], best[k][i+1])
			if n := score(old[k], now[i]); n > 0 {
				best[k][i] = max(best[k][i], n+best[k+1][i+1])
			}
		}
	}
	out := make([]int, len(now))
	for i := range out {
		out[i] = -1
	}
	for k, i := 0, 0; k < len(old) && i < len(now); {
		n := score(old[k], now[i])
		switch {
		case n > 0 && best[k][i] == n+best[k+1][i+1]:
			out[i] = k
			k, i = k+1, i+1
		case best[k][i] == best[k+1][i]:
			k++
		default:
			i++
		}
	}
	return out
}
