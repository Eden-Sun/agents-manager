package quota

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	ClaudePoll         = 60 * time.Second
	ClaudeProbeTimeout = 40 * time.Second
	ClaudeProbeSession = "am-quota"
	ClaudeProbeLabel   = "am-quota-claude"
	ClaudeAuthBegin    = "AM_AUTH_BEGIN"
	ClaudeAuthEnd      = "AM_AUTH_END"
	ClaudeUsageDone    = "AM_USAGE_DONE="
	claudeUsageSource  = "claude-usage"
)

func cleanClaudeLine(line string) string {
	var b strings.Builder
	for _, c := range line {
		switch c {
		case '│', '┌', '┐', '└', '┘', '─', '├', '┤', '┬', '┴', '┼', '▎', '▔', '↓':
			b.WriteRune(' ')
		default:
			b.WriteRune(c)
		}
	}
	return strings.TrimSpace(b.String())
}

func trailingNumber(head string) string {
	i := len(head)
	for i > 0 && (head[i-1] == '.' || (head[i-1] >= '0' && head[i-1] <= '9')) {
		i--
	}
	return head[i:]
}

func parseClaudeUsedPct(line string) (float64, bool) {
	if at := strings.Index(asciiLowerStr(line), "% used"); at >= 0 {
		if num := trailingNumber(line[:at]); num != "" {
			v, err := strconv.ParseFloat(num, 64)
			return v, err == nil
		}
	}
	if strings.ContainsAny(line, "█░▌") {
		head, _, ok := strings.Cut(line, "%")
		if !ok {
			return 0, false
		}
		if num := trailingNumber(head); num != "" {
			v, err := strconv.ParseFloat(num, 64)
			return v, err == nil
		}
	}
	return 0, false
}

func leadingDigits(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i]
}

func parseU32(s string) (uint32, bool) {
	v, err := strconv.ParseUint(s, 10, 32)
	return uint32(v), err == nil
}

func parseAmPmTime(tok string) (uint32, uint32, bool) {
	t := asciiLowerStr(strings.TrimSpace(tok))
	var hm string
	var pm bool
	if h, ok := strings.CutSuffix(t, "pm"); ok {
		hm, pm = h, true
	} else if h, ok := strings.CutSuffix(t, "am"); ok {
		hm = h
	} else {
		return 0, 0, false
	}
	var h, m uint32
	if hs, ms, ok := strings.Cut(hm, ":"); ok {
		hv, ok1 := parseU32(hs)
		mv, ok2 := parseU32(leadingDigits(ms))
		if !ok1 || !ok2 {
			return 0, 0, false
		}
		h, m = hv, mv
	} else {
		hv, ok := parseU32(leadingDigits(hm))
		if !ok {
			return 0, 0, false
		}
		h = hv
	}
	switch {
	case h == 12 && !pm:
		h = 0
	case h == 12 && pm:
	case pm:
		h += 12
	}
	if h < 24 && m < 60 {
		return h, m, true
	}
	return 0, 0, false
}

func wallCandidates(y int, month time.Month, day int, h, m uint32, loc *time.Location) []time.Time {
	t := time.Date(y, month, day, int(h), int(m), 0, 0, loc)
	same := func(c time.Time) bool {
		return c.Year() == y && c.Month() == month && c.Day() == day && uint32(c.Hour()) == h && uint32(c.Minute()) == m
	}
	if !same(t) {
		return nil
	}
	out := []time.Time{t}
	for _, d := range []time.Duration{-time.Hour, time.Hour} {
		if c := t.Add(d); same(c) {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

func ParseClaudeReset(line string, now time.Time) (string, bool) {
	trimmed := strings.TrimSpace(line)
	rest, ok := strings.CutPrefix(trimmed, "Resets")
	if !ok {
		if rest, ok = strings.CutPrefix(trimmed, "resets"); !ok {
			return "", false
		}
	}
	rest = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(rest), ":"))
	rest, tzName, ok := strings.Cut(rest, "(")
	if !ok {
		return "", false
	}
	tzName = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(tzName), ")"))
	if tzName == "" || tzName == "Local" {
		return "", false
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return "", false
	}
	now = now.In(loc)
	var month, day *uint32
	var hm *[2]uint32
	toks := strings.FieldsFunc(strings.TrimSpace(rest), func(c rune) bool { return unicode.IsSpace(c) || c == ',' })
	for _, tok := range toks {
		if strings.EqualFold(tok, "at") {
			continue
		}
		if hm == nil {
			if h, m, ok := parseAmPmTime(tok); ok {
				hm = &[2]uint32{h, m}
				continue
			}
		}
		if month == nil {
			if mo, ok := claude.MonthNumToken(tok); ok {
				month = &mo
				continue
			}
		}
		var digits strings.Builder
		for _, c := range tok {
			if c >= '0' && c <= '9' {
				digits.WriteRune(c)
			}
		}
		if digits.Len() > 0 && digits.Len() <= 2 && day == nil {
			if v, ok := parseU32(digits.String()); ok {
				day = &v
			}
		}
	}
	if hm == nil {
		return "", false
	}
	h, m := hm[0], hm[1]
	var dt time.Time
	if month != nil && day != nil {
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
	} else {
		tomorrow := func() (time.Time, bool) {
			d := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
			c := wallCandidates(d.Year(), d.Month(), d.Day(), h, m, loc)
			if len(c) == 0 {
				return time.Time{}, false
			}
			return c[0], true
		}
		cands := wallCandidates(now.Year(), now.Month(), now.Day(), h, m, loc)
		switch len(cands) {
		case 0:
			return "", false
		case 1:
			if cands[0].After(now) {
				dt = cands[0]
			} else if t, ok := tomorrow(); ok {
				dt = t
			} else {
				return "", false
			}
		default:
			picked := false
			for _, c := range cands {
				if c.After(now) {
					dt, picked = c, true
					break
				}
			}
			if !picked {
				t, ok := tomorrow()
				if !ok {
					return "", false
				}
				dt = t
			}
		}
	}
	return FormatTime(dt), true
}

func claudeHeaderKind(line string) string {
	head, _, _ := strings.Cut(line, ":")
	head = asciiLowerStr(strings.TrimSpace(head))
	if head == "current session" || strings.HasPrefix(head, "current session ") {
		return "five"
	}
	if strings.HasPrefix(head, "current week") {
		if strings.Contains(head, "fable") {
			return "fable"
		}
		if strings.Contains(head, "all models") || head == "current week" {
			return "seven"
		}
	}
	return ""
}

func screenLines(screen string) []string {
	raw := strings.Split(screen, "\n")
	if strings.HasSuffix(screen, "\n") {
		raw = raw[:len(raw)-1]
	}
	out := make([]string, len(raw))
	for i, l := range raw {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out
}

func claudeQuota(five, seven, fable *Window, account *string) Quota {
	var acc *string
	if account != nil {
		v := *account
		acc = &v
	}
	return Quota{FiveHour: five, SevenDay: seven, Fable: fable, UpdatedAt: NowString(), Source: claudeUsageSource, Account: acc, Host: LocalHost}
}

func ParseClaudeUsage(screen string, now time.Time, account *string) (Quota, bool) {
	var lines []string
	for _, l := range screenLines(screen) {
		if c := cleanClaudeLine(l); c != "" {
			lines = append(lines, c)
		}
	}
	var five, seven, fable *Window
	set := func(kind string, w *Window) {
		switch kind {
		case "five":
			five = w
		case "seven":
			seven = w
		default:
			fable = w
		}
	}
	resetsOf := func(s string) *string {
		if r, ok := ParseClaudeReset(s, now); ok {
			return &r
		}
		return nil
	}
	i := 0
	for i < len(lines) {
		kind := claudeHeaderKind(lines[i])
		if kind == "" {
			i++
			continue
		}
		if pct, ok := parseClaudeUsedPct(lines[i]); ok {
			var resets *string
			if at := strings.Index(asciiLowerStr(lines[i]), "resets"); at >= 0 {
				resets = resetsOf(lines[i][at:])
			}
			set(kind, &Window{UsedPct: pct, ResetsAt: resets})
			i++
			continue
		}
		var pct *float64
		var resets *string
		j := i + 1
		for j < len(lines) && j < i+6 {
			if claudeHeaderKind(lines[j]) != "" {
				break
			}
			if pct == nil {
				if v, ok := parseClaudeUsedPct(lines[j]); ok {
					pct = &v
				}
			}
			if resets == nil && strings.HasPrefix(asciiLowerStr(lines[j]), "resets") {
				resets = resetsOf(lines[j])
			}
			j++
		}
		if pct != nil {
			set(kind, &Window{UsedPct: *pct, ResetsAt: resets})
		}
		i = j
	}
	if five == nil && seven == nil {
		return Quota{}, false
	}
	return claudeQuota(five, seven, fable, account), true
}

func jsonPath(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func ParseClaudeUsageReport(segment string, account *string) (Quota, bool) {
	var line string
	found := false
	for _, l := range screenLines(segment) {
		if strings.Contains(l, `"usage_report"`) {
			line, found = l, true
			break
		}
	}
	if !found {
		return Quota{}, false
	}
	start := strings.IndexByte(line, '{')
	if start < 0 {
		return Quota{}, false
	}
	var v any
	if json.Unmarshal([]byte(strings.TrimRightFunc(line[start:], unicode.IsSpace)), &v) != nil {
		return Quota{}, false
	}
	limits, ok := jsonPath(v, "usage_report", "rate_limits", "limits").([]any)
	if !ok {
		return Quota{}, false
	}
	win := func(row any) *Window {
		pct, ok := jsonPath(row, "percent").(float64)
		if !ok {
			return nil
		}
		w := &Window{UsedPct: min(max(pct, 0), 100)}
		if s, ok := jsonPath(row, "resets_at").(string); ok {
			if t, ok := rstime.ParseRFC3339(s); ok {
				r := FormatTime(t.Instant)
				w.ResetsAt = &r
			}
		}
		return w
	}
	var five, seven, fable *Window
	for _, row := range limits {
		kind, _ := jsonPath(row, "kind").(string)
		switch kind {
		case "session":
			five = win(row)
		case "weekly_all":
			seven = win(row)
		case "weekly_scoped":
			model, _ := jsonPath(row, "scope", "model", "display_name").(string)
			if f := strings.Fields(model); len(f) > 0 && strings.EqualFold(f[0], "fable") {
				fable = win(row)
			}
		}
	}
	if five == nil && seven == nil && fable == nil {
		return Quota{}, false
	}
	return claudeQuota(five, seven, fable, account), true
}

func ClaudeProbeExitCode(out string) (int, bool) {
	done := strings.LastIndex(out, ClaudeUsageDone)
	if done < 0 {
		return 0, false
	}
	rest := out[done+len(ClaudeUsageDone):]
	digits := leadingDigits(strings.TrimSpace(rest))
	if digits == "" {
		return 0, false
	}
	v, err := strconv.Atoi(digits)
	return v, err == nil
}

func ClaudeUsageErrorReason(usage string) string {
	for _, l := range screenLines(usage) {
		line := strings.TrimSpace(l)
		if strings.Contains(line, `"is_error"`) {
			if start := strings.IndexByte(line, '{'); start >= 0 {
				var v any
				if json.Unmarshal([]byte(line[start:]), &v) == nil {
					if isErr, _ := jsonPath(v, "is_error").(bool); isErr {
						if r, _ := jsonPath(v, "result").(string); strings.TrimSpace(r) != "" {
							return capReason(r)
						}
						return "claude -p reported is_error"
					}
				}
			}
		}
		if r, ok := strings.CutPrefix(line, "Error:"); ok && strings.TrimSpace(r) != "" {
			return capReason(strings.TrimSpace(r))
		}
	}
	return ""
}

func capReason(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		return s[:300]
	}
	return s
}

func SplitClaudeProbeOutput(out string) (string, string, bool) {
	head, finished := out, false
	if done := strings.LastIndex(out, ClaudeUsageDone); done >= 0 {
		head, finished = out[:done], true
	}
	e := strings.LastIndex(head, ClaudeAuthEnd)
	if e < 0 {
		return "", "", false
	}
	b := strings.LastIndex(head[:e], ClaudeAuthBegin)
	if b < 0 {
		return "", "", false
	}
	b += len(ClaudeAuthBegin)
	usage := head[e+len(ClaudeAuthEnd):]
	if !finished {
		if _, ok := ParseClaudeUsageReport(usage, nil); !ok {
			return "", "", false
		}
	}
	return head[b:e], usage, true
}
