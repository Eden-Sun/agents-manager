package screen

import (
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const (
	staleBannerGraceMins = 15
	staleBannerRetryMins = 5
	joinedLimitMaxParts  = 16
)

func CodexLimitHitLine(line string) (string, bool) {
	raw := strings.TrimSpace(line)
	if raw == "" {
		return "", false
	}
	r, _ := firstRune(raw)
	var s string
	switch {
	case r == '■' || r == '•':
		s = strings.TrimSpace(raw[len(string(r)):])
	case isAlphanumeric(r):
		s = raw
	default:
		return "", false
	}
	body := s
	for _, p := range []string{"ERROR:", "Error:", "error:"} {
		if rest, ok := strings.CutPrefix(s, p); ok {
			body = strings.TrimLeftFunc(rest, unicode.IsSpace)
			break
		}
	}
	lower := asciiLower(body)
	head := firstRunes(lower, 32)
	usage := (strings.HasPrefix(lower, "you") && strings.Contains(head, "hit your usage limit")) ||
		(strings.HasPrefix(lower, "usage limit") && (strings.Contains(lower, "try again") || strings.Contains(lower, "upgrade to")))
	sLower := asciiLower(s)
	banner := strings.HasPrefix(raw, "■") || strings.HasPrefix(sLower, "error:")
	if !usage && !(banner && isSpendLimitText(lower)) {
		return "", false
	}
	if strings.HasPrefix(sLower, "error:") {
		return s, true
	}
	return "ERROR: " + body, true
}

func firstRune(s string) (rune, bool) {
	for _, r := range s {
		return r, true
	}
	return 0, false
}

func isSpendLimitText(lower string) bool {
	if !strings.HasPrefix(lower, "your ") || !strings.Contains(lower, "reached") {
		return false
	}
	for _, p := range []string{"spend limit", "spending limit", "billing hard limit"} {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

func IsSpendLimit(notice string) bool {
	lower := asciiLower(strings.TrimSpace(notice))
	if rest, ok := strings.CutPrefix(lower, "error:"); ok {
		lower = strings.TrimLeftFunc(rest, unicode.IsSpace)
	}
	return isSpendLimitText(lower)
}

func stripCodexBullet(line string) string {
	t := strings.TrimSpace(line)
	if rest, ok := strings.CutPrefix(t, "•"); ok {
		return strings.TrimLeftFunc(rest, unicode.IsSpace)
	}
	if rest, ok := strings.CutPrefix(t, "■"); ok {
		return strings.TrimLeftFunc(rest, unicode.IsSpace)
	}
	return t
}

func joinWrappedLimitHit(lines []string, i int) (string, bool, int) {
	parts := []string{strings.TrimSpace(lines[i])}
	j := i + 1
	for j < len(lines) && len(parts) < joinedLimitMaxParts {
		t := strings.TrimSpace(lines[j])
		if t == "" || strings.HasPrefix(t, "›") || strings.HasPrefix(t, "❯") || strings.HasPrefix(t, "╭") || strings.HasPrefix(t, "╰") {
			break
		}
		if strings.HasPrefix(asciiLower(t), "gpt-") || strings.Contains(t, "max fas") {
			break
		}
		parts = append(parts, t)
		j++
	}
	joined, ok := CodexLimitHitLine(strings.Join(parts, " "))
	return joined, ok, j
}

func CodexUsageNoticeLines(text string) []string {
	var out []string
	push := func(notice string) {
		if !slicesContains(out, notice) {
			out = append(out, notice)
		}
	}
	lines := composer.Lines(text)
	for i := 0; i < len(lines); {
		line := lines[i]
		if notice, ok := CodexLimitHitLine(line); ok {
			joined, joinedOK, next := joinWrappedLimitHit(lines, i)
			if !bannerIsLastCell(lines, max(next, i+1)) {
				i = max(next, i+1)
				continue
			}
			if !hasTryAgain(notice) && joinedOK && hasTryAgain(joined) {
				push(joined)
				i = next
				continue
			}
			push(notice)
			i++
			continue
		}
		if notice, next, ok := codexHeadsUp(lines, i); ok {
			push(notice)
			i = next
			continue
		}
		if notice, ok := claude.CodexUsageNoticeLine(line); ok {
			push(notice)
			i++
			continue
		}
		headLow := asciiLower(stripCodexBullet(line))
		looksHit := strings.HasPrefix(headLow, "you've hit your usage") ||
			strings.HasPrefix(headLow, "you hit your usage") ||
			(strings.HasPrefix(headLow, "error") && strings.Contains(headLow, "usage")) ||
			(strings.HasPrefix(headLow, "your ") && strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "■"))
		if looksHit {
			joined, joinedOK, next := joinWrappedLimitHit(lines, i)
			if joinedOK && bannerIsLastCell(lines, max(next, i+1)) {
				push(joined)
				i = next
				continue
			}
		}
		i++
	}
	return out
}

func slicesContains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func bannerIsLastCell(lines []string, from int) bool {
	if from > len(lines) {
		return true
	}
	next := ""
	for _, l := range lines[from:] {
		if t := strings.TrimSpace(l); t != "" {
			next = t
			break
		}
	}
	if next == "" {
		return true
	}
	low := asciiLower(next)
	first, _ := firstRune(next)
	switch first {
	case '›', '❯', '╭', '╰', '│', '─':
		return true
	}
	return strings.HasPrefix(low, "gpt-") || strings.Contains(low, "max fas") || strings.Contains(next, " · ")
}

func hasTryAgain(notice string) bool {
	return strings.Contains(asciiLower(notice), "try again at")
}

func ParseCodexTryAgain(notice string) (string, bool) {
	return parseCodexTryAgainAt(notice, time.Now())
}

func ParseCodexTryAgainOffset(notice string, offsetSecs int32) (string, bool) {
	if offsetSecs <= -86400 || offsetSecs >= 86400 {
		return "", false
	}
	loc := time.FixedZone("", int(offsetSecs))
	return parseCodexTryAgainAt(notice, time.Now().In(loc))
}

func parseCodexTryAgainAt(notice string, now time.Time) (string, bool) {
	_, rest, found := strings.Cut(asciiLower(notice), "try again at")
	if !found {
		return "", false
	}
	var (
		month, day, hour *uint32
		minute           uint32
		pm               bool
	)
	yearVal := 0
	hasYear := false
	for _, tok := range strings.FieldsFunc(strings.TrimSpace(rest), func(r rune) bool { return unicode.IsSpace(r) || r == ',' }) {
		if month == nil {
			if m, ok := claude.MonthNumToken(tok); ok {
				month = &m
				continue
			}
		}
		digits := leadingASCIIDigits(tok)
		if digits == "" {
			switch strings.TrimFunc(tok, func(r rune) bool { return !isASCIIAlnum(r) }) {
			case "pm":
				pm = true
			case "am":
				pm = false
			}
			continue
		}
		if h, m, found := strings.Cut(tok, ":"); found {
			hv, hOK := parseRustU32(leadingASCIIDigits(h))
			mv, mOK := parseRustU32(leadingASCIIDigits(m))
			if hOK && mOK {
				hour = &hv
				minute = mv
				tail := asciiLower(tok)
				if strings.Contains(tail, "pm") {
					pm = true
				} else if strings.Contains(tail, "am") {
					pm = false
				}
				continue
			}
		}
		switch {
		case len(digits) == 4:
			yv, err := strconv.Atoi(digits)
			hasYear = err == nil
			yearVal = yv
		case day == nil:
			if v, ok := parseRustU32(digits); ok {
				day = &v
			}
		case hour == nil:
			if v, ok := parseRustU32(digits); ok {
				hour = &v
			}
		}
		if low := asciiLower(tok); strings.HasSuffix(low, "pm") {
			pm = true
		} else if strings.HasSuffix(low, "am") {
			pm = false
		}
	}
	if hour == nil {
		return "", false
	}
	h := *hour
	if pm && h < 12 {
		h += 12
	}
	if !pm && h == 12 {
		h = 0
	}
	if h > 23 || minute > 59 {
		return "", false
	}
	nowNaive := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), time.UTC)
	todayY, todayM, todayD := now.Date()
	var date time.Time
	roll := true
	if month != nil && day != nil {
		y := todayY
		if hasYear {
			y = yearVal
			roll = false
		}
		var ok bool
		date, ok = validDate(y, int(*month), int(*day))
		if !ok {
			return "", false
		}
	} else {
		date = time.Date(todayY, todayM, todayD, 0, 0, 0, 0, time.UTC)
	}
	naive := time.Date(date.Year(), date.Month(), date.Day(), int(h), int(minute), 0, 0, time.UTC)
	bareClock := month == nil || day == nil
	if roll && !naive.After(nowNaive) {
		if bareClock {
			naive = nowNaive.Add(staleBannerRetryMins * time.Minute)
		} else {
			behind := nowNaive.Sub(naive)
			if behind <= staleBannerGraceMins*time.Minute {
				naive = nowNaive.Add(staleBannerRetryMins * time.Minute)
			} else {
				next, ok := validDate(naive.Year()+1, int(naive.Month()), naive.Day())
				if !ok {
					return "", false
				}
				naive = time.Date(next.Year(), next.Month(), next.Day(), naive.Hour(), naive.Minute(), 0, 0, time.UTC)
			}
		}
	}
	instant, ok := earliestInstant(naive, now.Location())
	if !ok {
		return "", false
	}
	return instant.UTC().Format("2006-01-02T15:04:05.000Z"), true
}

func leadingASCIIDigits(s string) string {
	i := 0
	for i < len(s) && '0' <= s[i] && s[i] <= '9' {
		i++
	}
	return s[:i]
}

func validDate(y, m, d int) (time.Time, bool) {
	if m < 1 || m > 12 || d < 1 {
		return time.Time{}, false
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if t.Year() != y || int(t.Month()) != m || t.Day() != d {
		return time.Time{}, false
	}
	return t, true
}

func earliestInstant(naive time.Time, loc *time.Location) (time.Time, bool) {
	var best time.Time
	found := false
	seen := map[int]bool{}
	probe := time.Date(naive.Year(), naive.Month(), naive.Day(), naive.Hour(), naive.Minute(), naive.Second(), naive.Nanosecond(), loc)
	for _, anchor := range []time.Time{probe.Add(-12 * time.Hour), probe, probe.Add(12 * time.Hour)} {
		_, off := anchor.In(loc).Zone()
		if seen[off] {
			continue
		}
		seen[off] = true
		cand := naive.Add(-time.Duration(off) * time.Second).In(loc)
		if !sameWallClock(cand, naive) {
			continue
		}
		if !found || cand.Before(best) {
			best = cand
			found = true
		}
	}
	return best, found
}

func sameWallClock(t, naive time.Time) bool {
	return t.Year() == naive.Year() && t.Month() == naive.Month() && t.Day() == naive.Day() &&
		t.Hour() == naive.Hour() && t.Minute() == naive.Minute() && t.Second() == naive.Second() &&
		t.Nanosecond() == naive.Nanosecond()
}
