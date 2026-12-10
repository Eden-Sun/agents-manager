package store

import (
	"os"
	"strings"
	"testing"
)

func TestRoleSQLMatchesTheRustRolesVerbatim(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/roles.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := string(src)
	for name, stmt := range map[string]string{
		"selectRole":             selectRole,
		"insertRoleDefault":      insertRoleDefault,
		"setRoleEnv":             setRoleEnv,
		"setRoleRuntime":         setRoleRuntime,
		"setRoleDesiredRunning":  setRoleDesiredRunning,
		"setRoleStatus":          setRoleStatus,
		"setRoleStatusDetail":    setRoleStatusDetail,
		"setRoleWatchdog":        setRoleWatchdog,
		"markRoleWatchdogGaveUp": markRoleWatchdogGaveUp,
		"setRoleNotifyNext":      setRoleNotifyNext,
		"recordRoleWake":         recordRoleWake,
		"countRoleDuplicate":     countRoleDuplicate,
		"countRoleMerged":        countRoleMerged,
	} {
		if !strings.Contains(rust, stmt) {
			t.Errorf("%s is not the Rust text verbatim:\n%s", name, stmt)
		}
	}
}

func TestTheRoleRowIsCreatedOnceWithTheRustDefaults(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	a, err := GetRole(ctx, s, RoleResponder)
	if err != nil {
		t.Fatal(err)
	}
	b, err := GetRole(ctx, s, RoleResponder)
	if err != nil {
		t.Fatal(err)
	}
	if a.CreatedAt != b.CreatedAt || a.Role != "responder" {
		t.Fatalf("second read replaced the row: %+v / %+v", a, b)
	}
	if a.Identity != "cc0" || a.Model != "opus" || a.Effort != "high" {
		t.Fatalf("defaults = %q %q %q", a.Identity, a.Model, a.Effort)
	}
}

func TestAResponderIsNotConfiguredUntilItHasABot(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	ok, err := ResponderConfigured(ctx, s)
	if err != nil || ok {
		t.Fatalf("configured = %v, %v", ok, err)
	}
	if err := SetRoleEnv(ctx, s, RoleResponder, "resp-bot", "p1", "/cwd"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := ResponderConfigured(ctx, s); !ok {
		t.Fatal("a configured bot makes the responder configured even while it is stopped")
	}
	got, err := RoleOfBot(ctx, s, "resp-bot")
	if err != nil || got == nil || *got != RoleResponder {
		t.Fatalf("RoleOfBot = %v, %v", got, err)
	}
}

func TestRoleOfBotNamesThePatrolAndNothingElse(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	sup := mustGet(t, ctx, s)
	if sup.BotID != nil {
		t.Fatal("fresh patrol has no bot")
	}
	if err := SetEnv(ctx, s, "patrol-bot", "p1", "/cwd"); err != nil {
		t.Fatal(err)
	}
	got, err := RoleOfBot(ctx, s, "patrol-bot")
	if err != nil || got == nil || *got != RolePatrol {
		t.Fatalf("RoleOfBot(patrol) = %v, %v", got, err)
	}
	none, err := RoleOfBot(ctx, s, "stranger")
	if err != nil || none != nil {
		t.Fatalf("RoleOfBot(stranger) = %v, %v", none, err)
	}
}

func TestSetRoleStatusKeepsWaitingSinceWhileWaitingAndClearsItAfter(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	if _, err := GetRole(ctx, s, RoleResponder); err != nil {
		t.Fatal(err)
	}
	if err := SetRoleStatus(ctx, s, RoleResponder, "waiting_quota", nil, nil); err != nil {
		t.Fatal(err)
	}
	first, _ := GetRole(ctx, s, RoleResponder)
	if first.WaitingSince == nil {
		t.Fatal("waiting_quota records when it started waiting")
	}
	if err := SetRoleStatus(ctx, s, RoleResponder, "waiting_quota", nil, nil); err != nil {
		t.Fatal(err)
	}
	again, _ := GetRole(ctx, s, RoleResponder)
	if *again.WaitingSince != *first.WaitingSince {
		t.Fatal("waiting_since must not move while still waiting")
	}
	if err := SetRoleStatus(ctx, s, RoleResponder, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	done, _ := GetRole(ctx, s, RoleResponder)
	if done.WaitingSince != nil {
		t.Fatal("waiting_since clears once it is no longer waiting")
	}
}

func TestMarkWatchdogGaveUpReportsOnlyTheFirstTime(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	if _, err := GetRole(ctx, s, RoleResponder); err != nil {
		t.Fatal(err)
	}
	first, err := MarkRoleWatchdogGaveUp(ctx, s, RoleResponder, "boom")
	if err != nil || first == nil {
		t.Fatalf("first = %v, %v", first, err)
	}
	second, err := MarkRoleWatchdogGaveUp(ctx, s, RoleResponder, "boom")
	if err != nil || second != nil {
		t.Fatalf("second = %v, %v; only the first marks", second, err)
	}
	if err := SetRoleWatchdog(ctx, s, RoleResponder, 0, nil, nil); err != nil {
		t.Fatal(err)
	}
	r, _ := GetRole(ctx, s, RoleResponder)
	if r.WatchdogGaveUpAt != nil {
		t.Fatal("a reset to zero attempts with no next time clears the give-up marker")
	}
}

func TestWakeAndCountersAccumulate(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	if err := RecordRoleWake(ctx, s, RoleResponder, 3, "bot_request"); err != nil {
		t.Fatal(err)
	}
	if err := CountRoleDuplicate(ctx, s, RoleResponder); err != nil {
		t.Fatal(err)
	}
	if err := CountRoleMerged(ctx, s, RoleResponder, 2); err != nil {
		t.Fatal(err)
	}
	if err := CountRoleMerged(ctx, s, RoleResponder, 0); err != nil {
		t.Fatal(err)
	}
	r, _ := GetRole(ctx, s, RoleResponder)
	if r.Wakes != 1 || r.EventsDelivered != 3 || r.Duplicates != 1 || r.Merged != 2 {
		t.Fatalf("counters = wakes %d delivered %d dup %d merged %d", r.Wakes, r.EventsDelivered, r.Duplicates, r.Merged)
	}
	if r.LastWakeReason == nil || *r.LastWakeReason != "bot_request" || r.NotifyNextAt != nil {
		t.Fatalf("last wake = %v, notify_next = %v", r.LastWakeReason, r.NotifyNextAt)
	}
}
