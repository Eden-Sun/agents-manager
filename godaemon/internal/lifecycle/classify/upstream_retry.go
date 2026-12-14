package classify

import (
	"strconv"
	"strings"
)

const UpstreamOutageAttempts = 3

type UpstreamRetry struct {
	Status  int
	Attempt int
	Max     int
	Row     string
}

func ParseUpstreamRetry(line string) (UpstreamRetry, bool) {
	row, ok := RetryStatusRow(line)
	if !ok {
		return UpstreamRetry{}, false
	}
	code, _, _ := strings.Cut(row, " ")
	status, err := strconv.Atoi(code)
	if err != nil {
		return UpstreamRetry{}, false
	}
	tail := row[strings.LastIndex(row, "attempt ")+len("attempt "):]
	n, m, _ := strings.Cut(tail, "/")
	attempt, err := strconv.Atoi(n)
	if err != nil {
		return UpstreamRetry{}, false
	}
	end := strings.IndexFunc(m, func(r rune) bool { return !isASCIIDigit(r) })
	if end < 0 {
		end = len(m)
	}
	limit, _ := strconv.Atoi(m[:end])
	return UpstreamRetry{Status: status, Attempt: attempt, Max: limit, Row: row}, true
}

func (r UpstreamRetry) Sustained() bool {
	return r.Status >= 500 && r.Attempt >= UpstreamOutageAttempts
}
