package health

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func obs(kind, resource string) Observation {
	return Observation{Kind: kind, Resource: resource, Severity: "degraded", Detail: "{}"}
}

func thresholds() Thresholds {
	return NewThresholds(120, 300, 7200, 5, 1800)
}

func tm(sec int64) ports.MonoTime {
	return ports.MonoTime(time.Duration(sec) * time.Second)
}

func TestAHugeStalledThresholdYieldsNoCutoffInsteadOfPanicking(t *testing.T) {
	now := time.Date(2026, 12, 9, 1, 2, 3, 0, time.UTC)
	if _, ok := StalledCutoff(now, 1<<63-1); ok {
		t.Fatal("max int64 seconds must yield no cutoff")
	}
	if _, ok := StalledCutoff(now, 10_000_000_000_000); ok {
		t.Fatal("an out-of-range threshold must yield no cutoff")
	}
	got, ok := StalledCutoff(now, 7200)
	if !ok || got != "2026-12-08T23:02:03.000Z" {
		t.Fatalf("cutoff = %q, %v", got, ok)
	}
	if !(NeverStalledCutoff < "2020-01-01T00:00:00.000Z") {
		t.Fatal("the never-stalled cutoff must sort before any real row")
	}
}

func TestARoleThatIsUnavailableForTwoTicksOpensAndClearsByItself(t *testing.T) {
	var d Detector
	th := thresholds()
	seen := []Observation{obs(KindRoleUnavailable, "responder")}
	if got := d.Plan(seen, nil, nil, th, 1000, tm(0)); len(got.Open) != 0 {
		t.Fatal("the first tick only sees it")
	}
	if got := d.Plan(seen, nil, nil, th, 1000+RoleUnavailableHoldSecs-1, tm(59)); len(got.Open) != 0 {
		t.Fatal("one second short must not open")
	}
	if got := d.Plan(seen, nil, nil, th, 1000+RoleUnavailableHoldSecs, tm(60)); len(got.Open) != 1 {
		t.Fatalf("past the hold it opens, got %d", len(got.Open))
	}
	open := []Key{{Kind: KindRoleUnavailable, Resource: "responder"}}
	if got := d.Plan(nil, open, nil, th, 9000, tm(8000)); !equalKeys(got.Resolve, open) {
		t.Fatalf("resolve = %v, want %v", got.Resolve, open)
	}
}

func TestBotStoppedThresholdKeepsElapsedTimeWhenTheWallClockMovesBack(t *testing.T) {
	var d Detector
	th := thresholds()
	seen := []Observation{obs("bot_stopped", "b1")}
	if got := d.Plan(seen, nil, nil, th, 10_000, tm(0)); len(got.Open) != 0 {
		t.Fatal("first sighting is not yet an incident")
	}
	if got := d.Plan(seen, nil, nil, th, 9_000, tm(299)); len(got.Open) != 0 {
		t.Fatal("the incident should still wait for its full monotonic threshold")
	}
	if got := d.Plan(seen, nil, nil, th, 9_000, tm(300)); len(got.Open) != 1 {
		t.Fatal("a wall-clock rollback must not defer an incident after 300 elapsed seconds")
	}
}

func TestARoleProbeThatCouldNotRunNeitherOpensNorResolves(t *testing.T) {
	var d Detector
	th := thresholds()
	open := []Key{{KindRoleUnavailable, "responder"}, {KindRoleUnavailable, "patrol"}}
	got := d.Plan(nil, open, []string{KindRoleUnavailable}, th, 9000, tm(0))
	if len(got.Resolve) != 0 {
		t.Fatal("a blind probe keeps both incidents")
	}
	if len(got.Open) != 0 {
		t.Fatal("nothing opens either")
	}
}

func TestABrokenPatrolIsNeverToldAboutItself(t *testing.T) {
	if !Notifiable(KindRoleUnavailable, "responder", false) {
		t.Fatal("a broken responder is announced to patrol regardless of the responder")
	}
	if !Notifiable(KindRoleUnavailable, "patrol", true) {
		t.Fatal("a broken patrol with a responder goes to the responder")
	}
	if Notifiable(KindRoleUnavailable, "patrol", false) {
		t.Fatal("a broken patrol without a responder is not pushed into a queue nobody reads")
	}
	if Notifiable(KindNotifyExhausted, "responder", false) {
		t.Fatal("notify_exhausted without a responder is not pushed")
	}
	if !Notifiable("host_disconnected", "some-host", false) {
		t.Fatal("host_disconnected is always notifiable")
	}
}

func TestEachRoleGetsItsOwnIncidentRow(t *testing.T) {
	var d Detector
	th := thresholds()
	seen := []Observation{obs(KindRoleUnavailable, "responder"), obs(KindRoleUnavailable, "patrol")}
	at := 1000 + RoleUnavailableHoldSecs
	d.Plan(seen, nil, nil, th, 1000, tm(0))
	if got := d.Plan(seen, nil, nil, th, at, tm(60)); len(got.Open) != 2 {
		t.Fatalf("open = %d, want 2", len(got.Open))
	}
	open := []Key{seen[0].Key(), seen[1].Key()}
	got := d.Plan(seen[:1], open, nil, th, at+30, tm(90))
	if !equalKeys(got.Resolve, []Key{{KindRoleUnavailable, "patrol"}}) {
		t.Fatalf("resolve = %v", got.Resolve)
	}
	if len(got.Open) != 1 {
		t.Fatalf("open = %d, want 1", len(got.Open))
	}
}

func TestAFailingClassifierOpensAnIncidentThatNeverGoesThroughTheInbox(t *testing.T) {
	if ClassifyFailureLimit < 2 {
		t.Fatal("at least one tick must be survived")
	}
	var d Detector
	th := thresholds()
	seen := []Observation{obs(KindClassifyFailing, "inbox")}
	if got := d.Plan(seen, nil, nil, th, 1000, tm(0)); len(got.Open) != 1 {
		t.Fatalf("open = %d, want 1", len(got.Open))
	}
	if Notifiable(KindClassifyFailing, "inbox", true) || Notifiable(KindClassifyFailing, "inbox", false) {
		t.Fatal("a broken classifier must not be reported through itself")
	}
	if !Notifiable("host_disconnected", "mac2", true) {
		t.Fatal("other kinds stay notifiable")
	}
	open := []Key{{KindClassifyFailing, "inbox"}}
	if got := d.Plan(nil, open, nil, th, 9000, tm(8000)); !equalKeys(got.Resolve, open) {
		t.Fatalf("resolve = %v", got.Resolve)
	}
}

func TestABlipIsNotAnIncidentButARealOutageIs(t *testing.T) {
	var d Detector
	th := thresholds()
	seen := []Observation{obs("host_disconnected", "mac2")}
	if got := d.Plan(seen, nil, nil, th, 1000, tm(0)); len(got.Open) != 0 {
		t.Fatal("first sighting is not yet an incident")
	}
	if got := d.Plan(seen, nil, nil, th, 1119, tm(119)); len(got.Open) != 0 {
		t.Fatal("one second short of the threshold")
	}
	if got := d.Plan(seen, nil, nil, th, 1120, tm(120)); len(got.Open) != 1 {
		t.Fatal("past the threshold it opens")
	}
	open := []Key{{"host_disconnected", "mac2"}}
	if got := d.Plan(seen, open, nil, th, 9999, tm(9000)); len(got.Open) != 1 {
		t.Fatal("an already open incident stays open")
	}
}

func TestAConditionThatClearsResolvesExactlyTheOpenOne(t *testing.T) {
	var d Detector
	th := thresholds()
	open := []Key{{"host_disconnected", "mac2"}}
	got := d.Plan(nil, open, nil, th, 5000, tm(0))
	if !equalKeys(got.Resolve, open) {
		t.Fatalf("resolve = %v", got.Resolve)
	}
	if len(got.Open) != 0 {
		t.Fatal("nothing opens")
	}
	seen := []Observation{obs("host_disconnected", "mac2")}
	if got := d.Plan(seen, nil, nil, th, 6000, tm(1000)); len(got.Open) != 0 {
		t.Fatal("seeing it again restarts the threshold")
	}
}

func TestBotChurnProducesNothing(t *testing.T) {
	var d Detector
	th := thresholds()
	for i := int64(0); i < 660; i++ {
		if got := d.Plan(nil, nil, nil, th, 1000+i*30, tm(i*30)); len(got.Open) != 0 {
			t.Fatalf("tick %d opened %v", i, got.Open)
		}
	}
}

func TestProbesThatAlreadyTestedAgeOpenImmediately(t *testing.T) {
	var d Detector
	th := thresholds()
	seen := []Observation{obs("assignment_stalled", "a1"), obs(KindNotifyExhausted, "e1")}
	if got := d.Plan(seen, nil, nil, th, 1000, tm(0)); len(got.Open) != 2 {
		t.Fatalf("open = %d, want 2", len(got.Open))
	}
}

func TestAProbeThatCouldNotRunNeverResolvesItsIncidents(t *testing.T) {
	var d Detector
	th := thresholds()
	open := []Key{{"host_disconnected", "mac2"}, {"assignment_stalled", "a1"}}
	got := d.Plan(nil, open, []string{"assignment_stalled"}, th, 5000, tm(0))
	if !equalKeys(got.Resolve, []Key{{"host_disconnected", "mac2"}}) {
		t.Fatalf("resolve = %v, want only the probe that actually looked", got.Resolve)
	}
	got = d.Plan(nil, open, nil, th, 5030, tm(30))
	if len(got.Resolve) != 2 {
		t.Fatalf("resolve = %d, want 2", len(got.Resolve))
	}
}

func TestABlindPassDoesNotResetAThresholdInProgress(t *testing.T) {
	var d Detector
	th := thresholds()
	seen := []Observation{obs("host_disconnected", "mac2")}
	if got := d.Plan(seen, nil, nil, th, 1000, tm(0)); len(got.Open) != 0 {
		t.Fatal("clock starts")
	}
	for _, at := range []int64{1030, 1060, 1090} {
		if got := d.Plan(nil, nil, []string{"host_disconnected"}, th, at, tm(at-1000)); len(got.Open) != 0 {
			t.Fatalf("blind pass at %d opened", at)
		}
	}
	if got := d.Plan(seen, nil, nil, th, 1120, tm(120)); len(got.Open) != 1 {
		t.Fatal("threshold measured from the first sighting")
	}
}

func TestTheBrokenNotificationChannelIsNotUsedToReportItself(t *testing.T) {
	if Notifiable(KindNotifyExhausted, "responder", false) {
		t.Fatal("this one would retry, exhaust, and open another incident")
	}
	if !Notifiable(KindNotifyExhausted, "responder", true) {
		t.Fatal("with a responder it is notifiable")
	}
	for _, kind := range []string{"host_disconnected", "bot_stopped", "assignment_stalled", "assignment_undelivered", "approval_stalled"} {
		if !Notifiable(kind, "whatever", false) {
			t.Fatalf("%s is safe to wake the manager about", kind)
		}
	}
}

func TestAZeroOrNegativeNotifyBudgetIsClampedLikeTheSendingPathDoes(t *testing.T) {
	for _, bad := range []int64{0, -3} {
		if got := NewThresholds(1, 1, 1, bad, 1).NotifyMaxAttempts; got != 1 {
			t.Fatalf("notify budget %d -> %d, want 1", bad, got)
		}
	}
	if got := NewThresholds(1, 1, 1, 5, 1).NotifyMaxAttempts; got != 5 {
		t.Fatalf("normal budget -> %d, want 5", got)
	}
}

func TestProbedIsOKOnlyWhenNothingFailed(t *testing.T) {
	if !(Probed{}).OK() {
		t.Fatal("no failures is ok")
	}
	if (Probed{Failed: []string{"bot_stopped"}}).OK() {
		t.Fatal("a failed probe is not ok")
	}
}

func equalKeys(a, b []Key) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
