package quota

import (
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func parseRFC3339(s string) (time.Time, bool) {
	t, ok := rstime.ParseRFC3339(s)
	if !ok {
		return time.Time{}, false
	}
	return t.Instant.UTC(), true
}

func parseUTC(s string) (time.Time, bool) {
	return parseRFC3339(strings.TrimSpace(s))
}
