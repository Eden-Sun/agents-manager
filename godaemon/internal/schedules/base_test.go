package schedules

import (
	"testing"
	"time"
)

func TestBuildTrackerStateAndCooldown(t *testing.T) {
	b := NewBuildTracker()
	now := time.Unix(1_700_000_000, 0)
	b.now = func() time.Time { return now }
	if _, _, ok := b.State("b1"); ok {
		t.Fatal("fresh tracker has state")
	}
	b.Begin("b1")
	b.Begin("b1")
	b.End("b1")
	if s, _, _ := b.State("b1"); s != "building" {
		t.Fatalf("state=%q", s)
	}
	b.End("b1")
	b.Fail("b1", "boom")
	if s, m, _ := b.State("b1"); s != "failed" || m == nil || *m != "boom" {
		t.Fatalf("state=%q", s)
	}
	if _, ok := b.RecentFailure("b1"); !ok {
		t.Fatal("expected recent failure")
	}
	now = now.Add(BuildCooldown)
	if _, ok := b.RecentFailure("b1"); ok {
		t.Fatal("cooldown elapsed")
	}
	b.Succeed("b1")
	if _, _, ok := b.State("b1"); ok {
		t.Fatal("succeed clears failure")
	}
}

func TestSupportedBaseKind(t *testing.T) {
	for k, want := range map[string]bool{"codex": true, "agy": true, "claude": false, "grok": false} {
		if SupportedBaseKind(k) != want {
			t.Fatalf("%s", k)
		}
	}
}
