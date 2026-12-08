package rstime

import (
	"strconv"
	"strings"
)

func ParseVersion(s string) ([]uint64, bool) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return nil, false
	}
	tok := strings.TrimLeft(strings.TrimRight(strings.TrimLeft(fields[0], "["), "]"), "v")
	parts := strings.Split(tok, ".")
	out := make([]uint64, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.ParseUint(strings.TrimPrefix(p, "+"), 10, 64)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}
