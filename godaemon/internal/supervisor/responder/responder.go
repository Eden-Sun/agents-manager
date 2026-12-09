package responder

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const BotName = "AGM-responder"

func ValidModel(m string) bool {
	if m == "" || len(m) > 40 {
		return false
	}
	for i, c := range m {
		lower := c >= 'a' && c <= 'z'
		digit := c >= '0' && c <= '9'
		switch {
		case i == 0 && !lower && !digit:
			return false
		case lower, digit, c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

func parseTS(s string) (time.Time, bool) {
	t, ok := rstime.ParseRFC3339(s)
	if !ok {
		return time.Time{}, false
	}
	sec, nsec := t.Split()
	return time.Unix(sec, int64(nsec)).UTC(), true
}

func Past(iso string) bool {
	t, ok := parseTS(iso)
	if !ok {
		return true
	}
	return !t.After(time.Now())
}

func CmpTS(a, b string) int {
	ta, okA := parseTS(a)
	tb, okB := parseTS(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func BatchDue(oldestWake string, lastWake *string, batchSecs int64, now time.Time) bool {
	age := func(iso string) int64 {
		t, ok := parseTS(iso)
		if !ok {
			return 1<<63 - 1
		}
		return int64(now.Sub(t) / time.Second)
	}
	oldest := age(oldestWake)
	ripe := oldest < 0 || oldest >= batchSecs
	spaced := true
	if lastWake != nil {
		a := age(*lastWake)
		spaced = a < 0 || a >= batchSecs
	}
	return ripe && spaced
}

func BackoffSecs(attempts int64, capSecs uint64) uint64 {
	if attempts < 0 {
		attempts = 0
	}
	if attempts > 16 {
		attempts = 16
	}
	base := uint64(15) * (uint64(1) << uint64(attempts))
	ceil := max(capSecs, 15)
	if base > ceil {
		return ceil
	}
	return base
}

func QuotaRetryAt(reset *string, retry string) string {
	if reset != nil && CmpTS(*reset, retry) < 0 && !Past(*reset) {
		return *reset
	}
	return retry
}

func Snippet(s string, limit int) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return "（空）"
	}
	if utf8.RuneCountInString(t) <= limit {
		return t
	}
	return string([]rune(t)[:limit]) + "…"
}

func PersonaBody(doc string) string {
	if _, body, ok := strings.Cut(doc, "\n---\n"); ok {
		return strings.TrimSpace(body)
	}
	return strings.TrimSpace(doc)
}

func RuntimeJSON(port int, selfID string, managerID *string, dataDir string) map[string]any {
	return map[string]any{
		"daemon_url":       "http://127.0.0.1:" + strconv.Itoa(port),
		"role":             store.RoleResponder.AsStr(),
		"self_bot_id":      selfID,
		"responder_bot_id": selfID,
		"manager_bot_id":   strOrNil(managerID),
		"data_dir":         dataDir,
		"supervisor_id":    store.SupervisorID,
	}
}
