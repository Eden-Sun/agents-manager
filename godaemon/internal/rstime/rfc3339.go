package rstime

import (
	"fmt"
	"strings"
	"time"
)

type Time struct {
	Instant time.Time
	Leap    bool
}

func (t Time) Split() (int64, int) {
	whole, nanos := t.Instant, 0
	if t.Leap {
		whole, nanos = t.Instant.Add(-time.Second), int(time.Second)
	}
	return whole.Unix(), nanos + whole.Nanosecond()
}

func (t Time) Compare(u Time) int {
	ts, tn := t.Split()
	us, un := u.Split()
	switch {
	case ts < us || (ts == us && tn < un):
		return -1
	case ts == us && tn == un:
		return 0
	}
	return 1
}

func (t Time) Add(d time.Duration) Time {
	sum := t.Instant.Add(d)
	if !t.Leap {
		return Time{Instant: sum}
	}
	into := time.Duration(t.Instant.Nanosecond())
	switch {
	case d >= time.Second || (d > 0 && into+d >= time.Second):
		return Time{Instant: sum.Add(-time.Second)}
	case d <= -time.Second:
		return Time{Instant: sum}
	}
	return Time{Instant: sum, Leap: into+d >= 0}
}

func (t Time) ISOMillis() string {
	shown, extra := t.Instant.UTC(), 0
	if t.Leap {
		shown, extra = shown.Add(-time.Second), 1
	}
	year := fmt.Sprintf("%04d", shown.Year())
	if shown.Year() < 0 || shown.Year() > 9999 {
		year = fmt.Sprintf("%+05d", shown.Year())
	}
	return fmt.Sprintf("%s-%02d-%02dT%02d:%02d:%02d.%03dZ", year, shown.Month(), shown.Day(),
		shown.Hour(), shown.Minute(), shown.Second()+extra, shown.Nanosecond()/int(time.Millisecond))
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

func (t Time) naive() (day, sod, frac int64) {
	whole, nanos := t.Split()
	day = whole / 86400
	if whole%86400 < 0 {
		day--
	}
	return day, whole - day*86400, int64(nanos)
}

func (t Time) SecsSince(earlier Time) int64 {
	ad, as, af := t.naive()
	bd, bs, bf := earlier.naive()
	secs := as - bs
	switch {
	case as > bs && bf >= 1e9:
		secs++
	case as < bs && af >= 1e9:
		secs--
	}
	frac := af - bf
	carry := frac / 1e9
	if frac%1e9 < 0 {
		carry--
	}
	total, nanos := (ad-bd)*86400+secs+carry, frac-carry*1e9
	if total < 0 && nanos > 0 {
		total++
	}
	return total
}
