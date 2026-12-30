package compactnote

import (
	"fmt"
	"strconv"
	"strings"
)

const pending = " →"

func Tokens(n int64) string {
	switch {
	case n <= 0:
		return ""
	case n < 1000:
		return strconv.FormatInt(n, 10)
	case n < 999_500:
		return fmt.Sprintf("%dk", (n+500)/1000)
	}
	return fmt.Sprintf("%.1fM", float64((n+50_000)/100_000)/10)
}

func Range(before, after int64) string {
	from := Tokens(before)
	if from == "" {
		return ""
	}
	to := Tokens(after)
	if to == "" {
		return from + pending
	}
	return from + " → " + to
}

func WithSize(text string, before, after int64) string {
	r := Range(before, after)
	if r == "" {
		return text
	}
	return text + " · 已壓縮 " + r
}

func Pending(note string) bool {
	return strings.HasSuffix(note, pending)
}

func Settle(note string, after int64) (string, bool) {
	to := Tokens(after)
	if to == "" || !Pending(note) {
		return note, false
	}
	return note + " " + to, true
}
