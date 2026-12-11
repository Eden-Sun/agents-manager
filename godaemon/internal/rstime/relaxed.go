package rstime

import (
	"strings"
	"time"
	"unicode"
)

const (
	minYear = -262143
	maxYear = 262142
)

func trimSpace(s string) string { return strings.TrimLeftFunc(s, unicode.IsSpace) }

func digits(s string, limit int) (int64, string, bool) {
	var n int64
	i := 0
	for ; i < len(s) && (limit < 0 || i < limit) && s[i] >= '0' && s[i] <= '9'; i++ {
		if n > (1<<63-1-int64(s[i]-'0'))/10 {
			return 0, "", false
		}
		n = n*10 + int64(s[i]-'0')
	}
	return n, s[i:], i > 0
}

func field(s string, lo, hi int64) (int64, string, bool) {
	n, rest, ok := digits(trimSpace(s), 2)
	return n, rest, ok && n >= lo && n <= hi
}

func literal(s string, lit string) (string, bool) {
	s = trimSpace(s)
	return strings.TrimPrefix(s, lit), strings.HasPrefix(s, lit)
}

func relaxedYear(s string) (int64, string, bool) {
	s = trimSpace(s)
	switch {
	case strings.HasPrefix(s, "-"):
		n, rest, ok := digits(s[1:], -1)
		return -n, rest, ok && -n >= -1<<31
	case strings.HasPrefix(s, "+"):
		n, rest, ok := digits(s[1:], -1)
		return n, rest, ok && n <= 1<<31-1
	}
	return digits(s, 4)
}

func relaxedOffset(s string) (time.Duration, string, bool) {
	if len(s) >= 3 && strings.EqualFold(s[:3], "UTC") {
		return 0, s[3:], true
	}
	if strings.HasPrefix(s, "Z") || strings.HasPrefix(s, "z") {
		return 0, s[1:], true
	}
	sign := time.Duration(1)
	switch {
	case strings.HasPrefix(s, "+"):
		s = s[1:]
	case strings.HasPrefix(s, "-"):
		sign, s = -1, s[1:]
	case strings.HasPrefix(s, "−"):
		sign, s = -1, s[len("−"):]
	default:
		return 0, "", false
	}
	hours, hoursOK := twoDigits(s, 0)
	if !hoursOK {
		return 0, "", false
	}
	s = strings.TrimLeftFunc(s[2:], func(r rune) bool { return r == ':' || unicode.IsSpace(r) })
	if len(s) < 2 || s[0] < '0' || s[0] > '5' || s[1] < '0' || s[1] > '9' {
		return 0, "", false
	}
	minutes := int(s[0]-'0')*10 + int(s[1]-'0')
	if hours*3600+minutes*60 >= 86400 {
		return 0, "", false
	}
	return sign * (time.Duration(hours)*time.Hour + time.Duration(minutes)*time.Minute), s[2:], true
}

func ParseRelaxed(s string) (Time, bool) {
	year, s, ok := relaxedYear(s)
	if !ok {
		return Time{}, false
	}
	var month, day, hour, minute, second int64
	steps := []func() bool{
		func() bool { s, ok = literal(s, "-"); return ok },
		func() bool { month, s, ok = field(s, 1, 12); return ok },
		func() bool { s, ok = literal(s, "-"); return ok },
		func() bool { day, s, ok = field(s, 1, 31); return ok },
		func() bool {
			if s == "" || strings.IndexByte("tT ", s[0]) < 0 {
				return false
			}
			s = s[1:]
			return true
		},
		func() bool { hour, s, ok = field(s, 0, 23); return ok },
		func() bool { s, ok = literal(s, ":"); return ok },
		func() bool { minute, s, ok = field(s, 0, 59); return ok },
		func() bool { s, ok = literal(s, ":"); return ok },
		func() bool { second, s, ok = field(s, 0, 60); return ok },
	}
	for _, step := range steps {
		if !step() {
			return Time{}, false
		}
	}
	nanos := 0
	if strings.HasPrefix(s, ".") {
		n, rest, ok := digits(s[1:], 9)
		if !ok {
			return Time{}, false
		}
		for i := len(s[1:]) - len(rest); i < 9; i++ {
			n *= 10
		}
		nanos, s = int(n), strings.TrimLeft(rest, "0123456789")
	}
	offset, s, ok := relaxedOffset(trimSpace(s))
	if !ok || trimSpace(s) != "" || year < minYear || year > maxYear {
		return Time{}, false
	}
	leap := second == 60
	if leap {
		second = 59
	}
	date := time.Date(int(year), time.Month(month), int(day), 0, 0, 0, 0, time.UTC)
	if int64(date.Year()) != year || int64(date.Month()) != month || int64(date.Day()) != day {
		return Time{}, false
	}
	t := time.Date(int(year), time.Month(month), int(day), int(hour), int(minute), int(second), nanos, time.UTC).Add(-offset)
	if t.Year() < minYear || t.Year() > maxYear {
		return Time{}, false
	}
	if leap {
		t = t.Add(time.Second)
	}
	return Time{Instant: t, Leap: leap}, true
}
