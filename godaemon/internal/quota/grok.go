package quota

import (
	"log/slog"
	"strings"
	"time"
)

type GrokPctClear struct {
	ClearedAt time.Time
	Bucket    string
	Until     *time.Time
	Rehits    uint32
	CountedAt *string
}

func grokBucketLen(bucket string) (time.Duration, bool) {
	switch bucket {
	case "five_hour", AgyGeminiBucket, AgyClaudeGPTBucket:
		return FiveHourLen, true
	case "seven_day", AgyGeminiWeeklyBucket, AgyClaudeGPTWeeklyBucket:
		return SevenDayLen, true
	}
	return 0, false
}

func grokPctClearExpired(m *GrokPctClear, now time.Time) bool {
	length, ok := grokBucketLen(m.Bucket)
	if !ok || now.Sub(m.ClearedAt) >= length {
		return true
	}
	return m.Until != nil && !now.Before(*m.Until)
}

func grokPctClearsRoom(marks map[string]*GrokPctClear, now time.Time) bool {
	if len(marks) >= GrokPctClearsMax {
		for k, m := range marks {
			if grokPctClearExpired(m, now) {
				delete(marks, k)
			}
		}
	}
	return len(marks) < GrokPctClearsMax
}

func pctClearLogKey(mark string) string {
	_, rest, ok := strings.Cut(mark, "\x00")
	if !ok {
		return mark
	}
	if k, _, hasPool := strings.Cut(rest, "\x00"); hasPool {
		return k
	}
	return rest
}

func GrokPctClearAllowed(marks map[string]*GrokPctClear, mark string, hit *LimitHit, now time.Time) bool {
	if m := marks[mark]; m != nil && grokPctClearExpired(m, now) {
		delete(marks, mark)
	}
	at, ok := ParseUTC(hit.At)
	if !ok {
		return false
	}
	if m := marks[mark]; m != nil {
		if at.Before(m.ClearedAt) {
			return true
		}
		if m.CountedAt == nil || *m.CountedAt != hit.At {
			m.Rehits++
			s := hit.At
			m.CountedAt = &s
			slog.Warn("limit hit again after a /usage percentage cleared it; percentage no longer clears it within the window",
				"key", pctClearLogKey(mark), "bucket", m.Bucket, "rehits", m.Rehits)
		}
		return false
	}
	return grokPctClearsRoom(marks, now)
}

func NoteGrokPctClear(marks map[string]*GrokPctClear, mark string, hit *LimitHit, now time.Time) {
	if hit.Bucket == nil {
		return
	}
	var until *time.Time
	if hit.Until != nil {
		if u, ok := ParseUTC(*hit.Until); ok {
			until = &u
		}
	}
	if m := marks[mark]; m != nil {
		m.ClearedAt = now
		m.Bucket = *hit.Bucket
		m.Until = until
	} else if grokPctClearsRoom(marks, now) {
		marks[mark] = &GrokPctClear{ClearedAt: now, Bucket: *hit.Bucket, Until: until}
	}
}
