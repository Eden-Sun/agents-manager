package quota

import (
	"testing"
	"time"
)

func TestSetErrorReasonKeepsTheNewestReadingAndItsTimestamp(t *testing.T) {
	e := newTestEnv(t)
	oldAt := stampIn(-time.Hour)
	newAt := stampIn(-time.Minute)
	q := codexQ("codex-app-server", nil)
	q.FiveHour = wnd(10, nil)
	q.UpdatedAt = oldAt
	e.s.Set(LocalHost, "codex", q)
	q.FiveHour = wnd(42, nil)
	q.UpdatedAt = newAt
	e.s.Set(LocalHost, "codex", q)
	if !e.s.SetErrorReason(LocalHost, "codex", ErrorReasonLoginExpired, e.hosts.fence(LocalHost)) {
		t.Fatal("SetErrorReason must succeed under the current fence")
	}
	got := e.get(t, "codex")
	if got.FiveHour == nil || got.FiveHour.UsedPct != 42 {
		t.Fatalf("newest reading must be kept, got %+v", got.FiveHour)
	}
	if got.UpdatedAt != newAt {
		t.Fatalf("reading timestamp must stay %q, got %q", newAt, got.UpdatedAt)
	}
	if got.ErrorReason == nil || *got.ErrorReason != ErrorReasonLoginExpired {
		t.Fatalf("reason = %v", got.ErrorReason)
	}
	value, err := QuotaValue(got, false)
	if err != nil {
		t.Fatal(err)
	}
	if value["error_reason"] != ErrorReasonLoginExpired {
		t.Fatalf("api value = %v", value["error_reason"])
	}
}

func TestSetErrorReasonWithoutAPriorReadingAndWithAStaleFence(t *testing.T) {
	e := newTestEnv(t)
	if !e.s.SetErrorReason(LocalHost, "codex", ErrorReasonLoginExpired, e.hosts.fence(LocalHost)) {
		t.Fatal("SetErrorReason without a prior reading must succeed")
	}
	got := e.get(t, "codex")
	if got.ErrorReason == nil || *got.ErrorReason != ErrorReasonLoginExpired || got.FiveHour != nil || got.UpdatedAt == "" {
		t.Fatalf("created reading = %+v stamped %q", got, got.UpdatedAt)
	}
	stale := e.hosts.fence(LocalHost)
	e.hosts.reconnect(LocalHost)
	if e.s.SetErrorReason(LocalHost, "codex", "other", stale) {
		t.Fatal("a stale fence must not set the reason")
	}
	got = e.get(t, "codex")
	if got.ErrorReason == nil || *got.ErrorReason != ErrorReasonLoginExpired {
		t.Fatalf("reason must be unchanged after a stale fence, got %v", got.ErrorReason)
	}
}

func TestLoginExpiredSurvivesPassiveReadingsUntilRealProbeSucceeds(t *testing.T) {
	e := newTestEnv(t)
	fence := e.hosts.fence(LocalHost)
	q := codexQ("codex-app-server", nil)
	q.FiveHour = wnd(20, nil)
	q.UpdatedAt = stampIn(-2 * time.Minute)
	if err := e.s.SetFenced(LocalHost, "codex", q, fence); err != nil {
		t.Fatal(err)
	}
	if !e.s.SetErrorReason(LocalHost, "codex", ErrorReasonLoginExpired, fence) {
		t.Fatal("SetErrorReason failed")
	}

	for _, tc := range []struct {
		name   string
		source string
		used   float64
		at     string
	}{
		{name: "codex statusline", source: "codex-statusline", used: 25, at: stampIn(-time.Minute)},
		{name: "codex rollout", source: CodexRolloutSource, used: 30, at: stampIn(-30 * time.Second)},
		{name: "claude statusline", source: "statusline", used: 35, at: stampIn(-10 * time.Second)},
	} {
		passive := Quota{
			FiveHour:  wnd(tc.used, nil),
			UpdatedAt: tc.at,
			Source:    tc.source,
			Host:      LocalHost,
		}
		if err := e.s.SetFenced(LocalHost, "codex", passive, fence); err != nil {
			t.Fatalf("%s: SetFenced failed: %v", tc.name, err)
		}
		got := e.get(t, "codex")
		if got.ErrorReason == nil || *got.ErrorReason != ErrorReasonLoginExpired {
			t.Fatalf("%s cleared login_expired: got %v", tc.name, got.ErrorReason)
		}
	}

	fresh := codexQ("codex-app-server", nil)
	fresh.FiveHour = wnd(40, nil)
	fresh.UpdatedAt = stampIn(0)
	if err := e.s.SetFenced(LocalHost, "codex", fresh, fence); err != nil {
		t.Fatalf("fresh probe SetFenced failed: %v", err)
	}
	got := e.get(t, "codex")
	if got.ErrorReason != nil {
		t.Fatalf("real authenticated probe must clear login_expired, got %q", *got.ErrorReason)
	}
}
