package aiapi

import (
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	chronoShort   = "premature end of input"
	chronoInvalid = "input contains invalid characters"
	chronoLong    = "trailing input"
	chronoRange   = "input is out of range"
)

func nowISO(t time.Time) string { return rstime.Time{Instant: t}.ISOMillis() }

func badTimestamp(s string) string {
	return fmt.Sprintf("invalid RFC3339 timestamp '%s': %s", s, chronoProblem(s))
}

func leadingNumber(s string, width int) (int, string, string) {
	if len(s) < width {
		return 0, s, chronoShort
	}
	n := 0
	for _, c := range []byte(s[:width]) {
		if c < '0' || c > '9' {
			return 0, s, chronoInvalid
		}
		n = n*10 + int(c-'0')
	}
	return n, s[width:], ""
}

func separator(s, allowed string) (string, string) {
	switch {
	case s == "":
		return s, chronoShort
	case strings.IndexByte(allowed, s[0]) < 0:
		return s, chronoInvalid
	}
	return s[1:], ""
}

func chronoProblem(s string) string {
	for _, f := range []struct {
		width, low, high int
		then             string
	}{{4, 0, 9999, "-"}, {2, 1, 12, "-"}, {2, 1, 31, "tT "}, {2, 0, 23, ":"}, {2, 0, 59, ":"}, {2, 0, 60, ""}} {
		n, rest, why := leadingNumber(s, f.width)
		if why != "" {
			return why
		}
		if n < f.low || n > f.high {
			return chronoRange
		}
		s = rest
		if f.then == "" {
			break
		}
		if s, why = separator(s, f.then); why != "" {
			return why
		}
	}
	if fraction, ok := strings.CutPrefix(s, "."); ok {
		if _, _, why := leadingNumber(fraction, 1); why != "" {
			return why
		}
		s = strings.TrimLeft(fraction, "0123456789")
	}
	if rest, ok := strings.CutPrefix(strings.ToUpper(s), "Z"); ok {
		if rest != "" {
			return chronoLong
		}
		return chronoRange
	}
	if minus, ok := strings.CutPrefix(s, "−"); ok {
		s = "-" + minus
	}
	s, why := separator(s, "+-")
	if why == "" {
		_, s, why = leadingNumber(s, 2)
	}
	if why == "" {
		s, why = separator(s, ":")
	}
	minutes := 0
	if why == "" {
		minutes, s, why = leadingNumber(s, 2)
	}
	switch {
	case why != "":
		return why
	case minutes > 59:
		return chronoRange
	case s != "":
		return chronoLong
	}
	return chronoRange
}
