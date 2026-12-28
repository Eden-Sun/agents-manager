package promptcache

import (
	"fmt"
	"testing"
	"time"
)

func claudeLine(requests int, window string, used, input, read int) string {
	return fmt.Sprintf(`{"model":{"id":"claude-fable-5-2"},"prompt_cache":{"requests":%d,"recache_tokens_if_cold":200000},"context_window":{"current_usage":{"input_tokens":2,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d}},"rate_limits":{%q:{"used_percentage":%d,"resets_at":1798783200}}}`, requests, input, read, window, used)
}

func TestFeedStatuslinePairsConsecutiveRequests(t *testing.T) {
	at := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name, window, want string
		requests, used     int
		calls              int
		pct                float64
	}{
		{"five hour", "five_hour", "", 8, 61, 1, 21},
		{"seven day", "seven_day", SevenDayWindow, 8, 40, 1, 0},
		{"gap over a minute", "five_hour", "", 8, 61, 0, 0},
		{"skipped request", "five_hour", "", 9, 61, 0, 0},
	} {
		s := &Store{entries: map[string]*entry{}}
		s.FeedStatusline("r", claudeLine(7, c.window, 40, 150000, 20000), at)
		s.FeedStatusline("r", claudeLine(7, c.window, 40, 150000, 20000), at.Add(time.Second))
		s.FeedStatusline("r", claudeLine(c.requests, c.window, c.used, 100, 170000), at.Add(map[bool]time.Duration{true: 61 * time.Second, false: time.Minute}[c.name == "gap over a minute"]))
		got := s.TakeColdCalls("r")
		if len(got) != c.calls {
			t.Fatalf("%s: %+v", c.name, got)
		}
		if c.calls == 1 && (got[0].Pct != c.pct || got[0].Window != c.want || got[0].Uncached != 150002 || got[0].Cached != 20000) {
			t.Fatalf("%s: %+v", c.name, got[0])
		}
	}
}
