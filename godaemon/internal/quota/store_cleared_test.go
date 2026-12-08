package quota

import (
	"testing"
	"time"
)

func TestLimitClearedSinceSeesOnlyClearsAfterTheMark(t *testing.T) {
	e := newTestEnv(t)
	key := QuotaKey(LocalHost, "codex")
	keys := []string{key}
	now := clock()

	if e.s.LimitClearedSince(keys, now.Add(-time.Hour)) {
		t.Fatal("nothing cleared yet")
	}
	e.s.ClearLimitHit(LocalHost, "codex")
	if !e.s.LimitClearedSince(keys, now.Add(-time.Hour)) {
		t.Fatal("cleared after the mark must count")
	}
	if e.s.LimitClearedSince(keys, now.Add(time.Hour)) {
		t.Fatal("cleared before the mark must not count")
	}
	if e.s.LimitClearedSince([]string{QuotaKey(LocalHost, "claude")}, now.Add(-time.Hour)) {
		t.Fatal("another key must not count")
	}
}
