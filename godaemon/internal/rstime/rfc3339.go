package rstime

import (
	"strings"
	"time"
)

type Time struct {
	Instant time.Time
	Leap    bool
}

func (t Time) split() (int64, int) {
	whole, nanos := t.Instant, 0
	if t.Leap {
		whole, nanos = t.Instant.Add(-time.Second), int(time.Second)
	}
	return whole.Unix(), nanos + whole.Nanosecond()
}

func (t Time) Compare(u Time) int {
	ts, tn := t.split()
	us, un := u.split()
	switch {
	case ts < us || (ts == us && tn < un):
		return -1
	case ts == us && tn == un:
		return 0
	}
	return 1
}

func (t Time) ISOMillis() string {
	if !t.Leap {
		return t.Instant.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	s := t.Instant.Add(-time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
	return s[:17] + "60" + s[19:]
}

func twoDigits(s string, at int) (int, bool) {
	if at+2 > len(s) || s[at] < '0' || s[at] > '9' || s[at+1] < '0' || s[at+1] > '9' {
		return 0, false
	}
	return int(s[at]-'0')*10 + int(s[at+1]-'0'), true
}

func ParseRFC3339(s string) (Time, bool) {
	if len(s) < 19 || s[4] != '-' || s[7] != '-' || strings.IndexByte("tT ", s[10]) < 0 || s[13] != ':' || s[16] != ':' {
		return Time{}, false
	}
	var fields [7]int
	for i, at := range [7]int{0, 2, 5, 8, 11, 14, 17} {
		n, ok := twoDigits(s, at)
		if !ok {
			return Time{}, false
		}
		fields[i] = n
	}
	year, month, day := fields[0]*100+fields[1], time.Month(fields[2]), fields[3]
	hour, minute, second := fields[4], fields[5], fields[6]
	leap := second == 60
	if leap {
		second = 59
	}
	if hour > 23 || minute > 59 || second > 59 {
		return Time{}, false
	}
	date := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	if date.Year() != year || date.Month() != month || date.Day() != day {
		return Time{}, false
	}
	rest, nanos := s[19:], 0
	if strings.HasPrefix(rest, ".") {
		digits := 0
		for scale := 100_000_000; 1+digits < len(rest) && rest[1+digits] >= '0' && rest[1+digits] <= '9'; digits++ {
			nanos += int(rest[1+digits]-'0') * scale
			scale /= 10
		}
		if digits == 0 {
			return Time{}, false
		}
		rest = rest[1+digits:]
	}
	offset, ok := parseOffset(rest)
	if !ok {
		return Time{}, false
	}
	t := time.Date(year, month, day, hour, minute, second, nanos, time.UTC).Add(-offset)
	if leap {
		t = t.Add(time.Second)
	}
	return Time{Instant: t, Leap: leap}, true
}

func parseOffset(s string) (time.Duration, bool) {
	if s == "Z" || s == "z" {
		return 0, true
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
		return 0, false
	}
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	hours, hoursOK := twoDigits(s, 0)
	minutes, minutesOK := twoDigits(s, 3)
	if !hoursOK || !minutesOK || hours > 23 || minutes > 59 {
		return 0, false
	}
	return sign * (time.Duration(hours)*time.Hour + time.Duration(minutes)*time.Minute), true
}
