package quota

import (
	"encoding/json"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

var clock = func() time.Time { return time.Now().UTC() }

func NowString() string { return FormatTime(clock()) }

func FormatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func ParseUTC(s string) (time.Time, bool) {
	t, ok := rstime.ParseRFC3339(strings.TrimSpace(s))
	if !ok {
		return time.Time{}, false
	}
	return t.Instant.UTC(), true
}

const msThreshold = int64(1_000_000_000_000)

const (
	minUnixSecs = -8334601228800
	maxUnixSecs = 8210266876799
)

func UnixToRFC3339(v any) (string, bool) {
	var raw int64
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) {
			return "", false
		}
		raw = f64ToI64(x)
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		if err != nil {
			return "", false
		}
		raw = f64ToI64(f)
	case string:
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			raw = n
		} else if _, ok := ParseUTC(x); ok {
			return x, true
		} else {
			slog.Warn("額度讀數的重置時間不是 RFC3339，丟掉", "raw", x)
			return "", false
		}
	default:
		return "", false
	}
	secs, millis := raw, int64(0)
	if abs64(raw) >= msThreshold {
		secs = floorDiv(raw, 1000)
		millis = raw - secs*1000
	}
	if secs < minUnixSecs || secs > maxUnixSecs {
		return "", false
	}
	return FormatTime(time.Unix(secs, millis*1_000_000)), true
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

func rustMax(a, b float64) float64 {
	if math.IsNaN(a) {
		return b
	}
	if math.IsNaN(b) {
		return a
	}
	return math.Max(a, b)
}
