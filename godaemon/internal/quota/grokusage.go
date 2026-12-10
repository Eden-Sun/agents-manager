package quota

import (
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
)

const (
	GrokPoll          = 30 * time.Second
	GrokDialogTimeout = 25 * time.Second
	grokUsageSource   = "grok-usage"
)

func cleanGrokLine(line string) string {
	var b strings.Builder
	for _, c := range line {
		switch c {
		case '│', '┌', '┐', '└', '┘', '─', '├', '┤', '┬', '┴', '┼':
			b.WriteRune(' ')
		default:
			b.WriteRune(c)
		}
	}
	return strings.TrimSpace(b.String())
}

func wallTime(y int, month, day, h, m uint32, loc *time.Location) (time.Time, bool) {
	if month < 1 || month > 12 || day < 1 || h > 23 || m > 59 {
		return time.Time{}, false
	}
	t := time.Date(y, time.Month(month), int(day), int(h), int(m), 0, 0, loc)
	if t.Year() != y || uint32(t.Month()) != month || uint32(t.Day()) != day || uint32(t.Hour()) != h || uint32(t.Minute()) != m {
		return time.Time{}, false
	}
	if earlier := t.Add(-time.Hour); earlier.Hour() == t.Hour() && earlier.Minute() == t.Minute() && earlier.Day() == t.Day() {
		return earlier, true
	}
	return t, true
}

func naiveBefore(y int, month, day, h, m uint32, cutoff time.Time) (bool, bool) {
	if month < 1 || month > 12 || day < 1 || h > 23 || m > 59 {
		return false, false
	}
	d := time.Date(y, time.Month(month), int(day), int(h), int(m), 0, 0, time.UTC)
	if d.Year() != y || uint32(d.Month()) != month || uint32(d.Day()) != day {
		return false, false
	}
	c := time.Date(cutoff.Year(), cutoff.Month(), cutoff.Day(), cutoff.Hour(), cutoff.Minute(), cutoff.Second(), cutoff.Nanosecond(), time.UTC)
	return d.Before(c), true
}

func ParseGrokReset(rest string, now time.Time) (string, bool) {
	var month, day *uint32
	var year *int
	var hm *[2]uint32
	toks := strings.FieldsFunc(rest, func(c rune) bool { return unicode.IsSpace(c) || c == ',' })
	for _, tok := range toks {
		if month == nil {
			if m, ok := claude.MonthNumToken(tok); ok {
				month = &m
				continue
			}
		}
		if h, mm, ok := strings.Cut(tok, ":"); ok {
			hv, err1 := strconv.ParseUint(h, 10, 32)
			mv, err2 := strconv.ParseUint(strings.TrimFunc(mm, func(c rune) bool { return c < '0' || c > '9' }), 10, 32)
			if err1 == nil && err2 == nil {
				hm = &[2]uint32{uint32(hv), uint32(mv)}
				continue
			}
		}
		var digits strings.Builder
		for _, c := range tok {
			if c >= '0' && c <= '9' {
				digits.WriteRune(c)
			}
		}
		if digits.Len() == 0 {
			continue
		}
		switch {
		case digits.Len() == 4:
			if v, err := strconv.ParseInt(digits.String(), 10, 32); err == nil {
				y := int(v)
				year = &y
			} else {
				year = nil
			}
		case day == nil:
			if v, err := strconv.ParseUint(digits.String(), 10, 32); err == nil {
				d := uint32(v)
				day = &d
			}
		}
	}
	if month == nil || day == nil {
		return "", false
	}
	h, m := uint32(0), uint32(0)
	if hm != nil {
		h, m = hm[0], hm[1]
	}
	loc := now.Location()
	var dt time.Time
	if year != nil {
		t, ok := wallTime(*year, *month, *day, h, m, loc)
		if !ok {
			return "", false
		}
		dt = t
	} else {
		cutoff := now.Add(-24 * time.Hour)
		found := false
		for _, y := range []int{now.Year() - 1, now.Year(), now.Year() + 1} {
			before, valid := naiveBefore(y, *month, *day, h, m, cutoff)
			if !valid || before {
				continue
			}
			t, ok := wallTime(y, *month, *day, h, m, loc)
			if !ok {
				return "", false
			}
			if !t.Before(cutoff) {
				dt, found = t, true
				break
			}
		}
		if !found {
			return "", false
		}
	}
	return FormatTime(dt.UTC()), true
}

func parseGrokPct(line string) (float64, bool) {
	if !strings.ContainsRune(line, '█') && !strings.ContainsRune(line, '░') {
		return 0, false
	}
	head, _, ok := strings.Cut(line, "%")
	if !ok {
		return 0, false
	}
	end := len(head)
	start := end
	for start > 0 && (head[start-1] >= '0' && head[start-1] <= '9' || head[start-1] == '.') {
		start--
	}
	if start == end {
		return 0, false
	}
	v, err := strconv.ParseFloat(head[start:end], 64)
	return v, err == nil
}

func parseGrokHeader(line string) (string, *string, bool) {
	low := asciiLowerStr(line)
	at := strings.Index(low, " limit")
	if at < 0 {
		return "", nil, false
	}
	window := asciiLowerStr(strings.TrimSpace(line[:at]))
	if window == "" || strings.ContainsRune(window, ' ') {
		return "", nil, false
	}
	var plan *string
	if _, r, ok := strings.Cut(line[at:], "("); ok {
		if p, _, ok := strings.Cut(r, ")"); ok {
			if p = strings.TrimSpace(p); p != "" {
				plan = &p
			}
		}
	}
	return window, plan, true
}

func asciiLowerStr(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func ParseGrokUsage(screen string, now time.Time) (Quota, bool) {
	raw := strings.Split(screen, "\n")
	lines := make([]string, len(raw))
	for i, l := range raw {
		lines[i] = cleanGrokLine(strings.TrimSuffix(l, "\r"))
	}
	if strings.HasSuffix(screen, "\n") {
		lines = lines[:len(lines)-1]
	}
	var five, seven *Window
	var plan *string
	i := 0
	for i < len(lines) {
		window, p, ok := parseGrokHeader(lines[i])
		if !ok {
			i++
			continue
		}
		var pct *float64
		var resets *string
		j := i + 1
		for j < len(lines) && j < i+8 {
			if _, _, hdr := parseGrokHeader(lines[j]); hdr {
				break
			}
			if pct == nil {
				if v, ok := parseGrokPct(lines[j]); ok {
					pct = &v
				}
			}
			if rest, ok := strings.CutPrefix(lines[j], "Resets:"); ok {
				resets = nil
				if r, ok := ParseGrokReset(rest, now); ok {
					resets = &r
				}
			}
			j++
		}
		if pct != nil {
			w := &Window{UsedPct: *pct, ResetsAt: resets}
			if strings.Contains(window, "week") {
				seven = w
			} else if strings.Contains(window, "hour") {
				five = w
			}
			if plan == nil {
				plan = p
			}
		}
		i = j
	}
	if five == nil && seven == nil {
		return Quota{}, false
	}
	return Quota{FiveHour: five, SevenDay: seven, Plan: plan, UpdatedAt: NowString(), Source: grokUsageSource, Host: LocalHost}, true
}

func ParseGrokUsageRemote(screen string, now time.Time, offsetSecs *int) (Quota, bool) {
	if offsetSecs != nil && *offsetSecs > -86400 && *offsetSecs < 86400 {
		return ParseGrokUsage(screen, now.In(time.FixedZone("", *offsetSecs)))
	}
	q, ok := ParseGrokUsage(screen, now.UTC())
	if !ok {
		return q, false
	}
	for _, w := range []*Window{q.FiveHour, q.SevenDay} {
		if w != nil {
			w.ResetsAt = nil
		}
	}
	return q, true
}

func ParseGrokProbeScreen(host string, offsetSecs *int, screen string, now time.Time) (Quota, bool) {
	if host == LocalHost {
		return ParseGrokUsage(screen, now.In(time.Local))
	}
	return ParseGrokUsageRemote(screen, now, offsetSecs)
}
