package health

import (
	"fmt"
	"testing"
)

func seqIDs() func() string {
	n := 0
	return func() string {
		n++
		return fmt.Sprintf("id%d", n)
	}
}

func observeAndAck(d *Debounce, severity, supervisorStatus string) bool {
	due := d.Observe(severity, supervisorStatus)
	if due {
		d.Acknowledge()
	}
	return due
}

func TestTheUnavailableReasonsAreAStableContract(t *testing.T) {
	got := []string{ReasonNeedsLogin, ReasonWaitingQuota, ReasonNoRun}
	want := []string{"needs_login", "waiting_quota", "no_run"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("reason %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestOnlyUnavailableIsGroundsForReassigning(t *testing.T) {
	if !unavailable(ReasonNeedsLogin).IsUnavailable() {
		t.Fatal("unavailable state must report IsUnavailable")
	}
	if r, ok := unavailable(ReasonNeedsLogin).UnavailableReason(); !ok || r != "needs_login" {
		t.Fatalf("reason = %q, %v", r, ok)
	}
	for _, s := range []RoleState{{Kind: RoleUnknown}, {Kind: RoleAvailable}, {Kind: RoleNotConfigured}} {
		if s.IsUnavailable() {
			t.Fatalf("%+v must not be grounds for reassigning", s)
		}
		if _, ok := s.UnavailableReason(); ok {
			t.Fatalf("%+v must not carry a reason", s)
		}
	}
}

func TestCountersDoNotMakeEventsOnlyStateDoes(t *testing.T) {
	d := NewDebounce(seqIDs())
	if !observeAndAck(d, "healthy", "idle") {
		t.Fatal("the first reading after boot is news")
	}
	if observeAndAck(d, "healthy", "idle") {
		t.Fatal("same state twice must be debounced")
	}
	if observeAndAck(d, "healthy", "busy") {
		t.Fatal("the manager's own busy/idle is not a state change")
	}
	if !observeAndAck(d, "degraded", "idle") {
		t.Fatal("degraded is news")
	}
	if !observeAndAck(d, "healthy", "idle") {
		t.Fatal("recovery is news")
	}
	if !observeAndAck(d, "critical", "waiting_quota") {
		t.Fatal("critical with waiting_quota is news")
	}
}

func TestAHealthTransitionIsRetriedUntilItsInboxWriteSucceeds(t *testing.T) {
	d := NewDebounce(seqIDs())
	if !d.Observe("degraded", "idle") {
		t.Fatal("first observation must be due")
	}
	if !d.Observe("degraded", "idle") {
		t.Fatal("a failed durable write must remain due")
	}
	first, ok := d.PendingEventKey()
	if !ok {
		t.Fatal("pending key missing")
	}
	if !d.Observe("degraded", "idle") {
		t.Fatal("retry must stay due")
	}
	again, _ := d.PendingEventKey()
	if again != first {
		t.Fatalf("retry key %q, want the original %q", again, first)
	}
	d.Acknowledge()
	if d.Observe("degraded", "idle") {
		t.Fatal("after persistence it is debounced")
	}
}

func TestEventKeyIsHealthSeverityStateAndID(t *testing.T) {
	d := NewDebounce(seqIDs())
	d.Observe("degraded/healthy", "busy")
	key, _ := d.PendingEventKey()
	if want := "health:degraded/healthy:running:id1"; key != want {
		t.Fatalf("key = %q, want %q", key, want)
	}
}

func TestNothingIsQueuedWhileTheManagerIsDownAndOneSnapshotWhenItIsBack(t *testing.T) {
	d := NewDebounce(seqIDs())
	if !observeAndAck(d, "healthy", "idle") {
		t.Fatal("boot")
	}
	for i := 0; i < 660; i++ {
		if observeAndAck(d, "degraded", "stopped") {
			t.Fatalf("tick %d queued while the manager is down", i)
		}
	}
	if observeAndAck(d, "degraded", "starting") {
		t.Fatal("starting is still down")
	}
	if !observeAndAck(d, "healthy", "idle") {
		t.Fatal("one snapshot once it is back, even to the same state")
	}
	if observeAndAck(d, "healthy", "idle") {
		t.Fatal("and then debounced again")
	}
}

func TestAResponderGoingDegradedIsNewsEvenWhenTheManagerIsFine(t *testing.T) {
	sev := func(m, r string) string { return InboxSeverity(m, r) }
	d := NewDebounce(seqIDs())
	if !observeAndAck(d, sev("healthy", "healthy"), "idle") {
		t.Fatal("boot")
	}
	if !observeAndAck(d, sev("healthy", "degraded"), "idle") {
		t.Fatal("responder waiting_quota must queue an event")
	}
	if observeAndAck(d, sev("healthy", "degraded"), "busy") {
		t.Fatal("the same key while busy is debounced")
	}
	if !observeAndAck(d, sev("healthy", "healthy"), "idle") {
		t.Fatal("and its recovery too")
	}
	if InboxSeverity("healthy", "healthy") != "healthy/healthy" {
		t.Fatal("unset responder reads as healthy")
	}
}

func TestAResponderThatIsNotRunningWhileRequestsWaitIsDegraded(t *testing.T) {
	r := func(status string, desired bool, waiting int64) string {
		return ResponderSeverity(ResponderView{Status: status, DesiredRunning: desired, WakePending: waiting})
	}
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"stopped, nobody waiting", r("stopped", false, 0), "healthy"},
		{"stopped, two waiting", r("stopped", false, 2), "degraded"},
		{"missing status, one waiting", r("missing", false, 1), "degraded"},
		{"stopped but wanted", r("stopped", true, 0), "degraded"},
		{"running, five waiting", r("idle", false, 5), "healthy"},
		{"not configured, three waiting", r("not_configured", false, 3), "healthy"},
		{"old shape without wake_pending", r("stopped", false, 0), "healthy"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, c.got, c.want)
		}
	}
}

func TestAResponderThatIsBeingBypassedIsNeverHealthy(t *testing.T) {
	reason := func(s string) *string { return &s }
	cases := []struct {
		name string
		v    ResponderView
		want string
	}{
		{"idle + notify_stalled", ResponderView{Status: "idle", Reason: reason("notify_stalled")}, "degraded"},
		{"busy + notify_stalled", ResponderView{Status: "busy", Reason: reason("notify_stalled")}, "degraded"},
		{"stopped + no_run", ResponderView{Status: "stopped", Reason: reason(ReasonNoRun)}, "healthy"},
		{"stopped + no_run + waiting", ResponderView{Status: "stopped", Reason: reason(ReasonNoRun), WakePending: 2}, "degraded"},
		{"needs_login + needs_login", ResponderView{Status: "needs_login", Reason: reason(ReasonNeedsLogin)}, "critical"},
		{"idle + needs_login reason", ResponderView{Status: "idle", Reason: reason(ReasonNeedsLogin)}, "critical"},
		{"waiting_quota + waiting_quota", ResponderView{Status: "waiting_quota", Reason: reason(ReasonWaitingQuota)}, "degraded"},
		{"idle, no reason", ResponderView{Status: "idle"}, "healthy"},
	}
	for _, c := range cases {
		if got := ResponderSeverity(c.v); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestAManagerThatWasNeverUpGetsItsFirstSnapshotWhenItIs(t *testing.T) {
	d := NewDebounce(seqIDs())
	if d.Observe("degraded", "not_configured") {
		t.Fatal("not configured is down")
	}
	if d.Observe("degraded", "stopped") {
		t.Fatal("stopped is down")
	}
	if !d.Observe("healthy", "busy") {
		t.Fatal("first snapshot once it is up")
	}
}

func TestWorstKeepsUnknownAboveHealthyBelowDegraded(t *testing.T) {
	if Worst("healthy", "unknown") != "unknown" {
		t.Fatal("unknown is worse than healthy")
	}
	if Worst("unknown", "degraded") != "degraded" {
		t.Fatal("degraded is worse than unknown")
	}
	if Worst("critical", "degraded") != "critical" {
		t.Fatal("critical wins")
	}
	if Worst("bogus", "healthy") != "bogus" {
		t.Fatal("an unrecognised severity ranks as healthy and a tie keeps the first argument")
	}
}

func TestDecideRoleReadsTheEvidenceInRustOrder(t *testing.T) {
	bot := "b1"
	fault := "notify_stalled"
	cases := []struct {
		name string
		e    RoleEvidence
		want RoleState
	}{
		{"record unreadable", RoleEvidence{ReadFailed: true, BotID: &bot}, RoleState{Kind: RoleUnknown}},
		{"not configured", RoleEvidence{}, RoleState{Kind: RoleNotConfigured}},
		{"needs_login wins over everything", RoleEvidence{BotID: &bot, Status: "needs_login", BotLookupFailed: true}, unavailable(ReasonNeedsLogin)},
		{"waiting_quota", RoleEvidence{BotID: &bot, Status: "waiting_quota"}, unavailable(ReasonWaitingQuota)},
		{"bot lookup failed", RoleEvidence{BotID: &bot, BotLookupFailed: true, BotLive: true}, RoleState{Kind: RoleUnknown}},
		{"bot deleted", RoleEvidence{BotID: &bot}, unavailable(ReasonNoRun)},
		{"run lookup failed", RoleEvidence{BotID: &bot, BotLive: true, RunLookupFailed: true}, RoleState{Kind: RoleUnknown}},
		{"no active run", RoleEvidence{BotID: &bot, BotLive: true}, unavailable(ReasonNoRun)},
		{"fault on a running bot", RoleEvidence{BotID: &bot, BotLive: true, HasActiveRun: true, Fault: &fault}, unavailable(fault)},
		{"available", RoleEvidence{BotID: &bot, BotLive: true, HasActiveRun: true}, RoleState{Kind: RoleAvailable}},
	}
	for _, c := range cases {
		if got := DecideRole(c.e); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}
