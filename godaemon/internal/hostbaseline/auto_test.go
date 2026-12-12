package hostbaseline

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
)

func fixable(rev, id, action string) Plan {
	return Plan{PlanRev: rev, Actions: []baseline.FixAction{{ID: id, Action: action}}}
}

func planWithFix() Plan {
	return fixable("rev-fix", "codex.config.toml:features.hooks", baseline.MergeKey)
}

func TestOffAndAskNeverApply(t *testing.T) {
	p := planWithFix()
	for _, m := range []SyncMode{ModeOff, ModeAsk} {
		if ok, why := Gate(m, p, AutoState{}, time.Now()); ok || why != "not_auto" {
			t.Fatalf("mode %v: %v %q", m, ok, why)
		}
	}
}

func TestAutoAppliesAFixablePlanOnceAndNotAgainForTheSamePlan(t *testing.T) {
	p := planWithFix()
	now := time.Now()
	var s AutoState
	if ok, _ := Gate(ModeAuto, p, s, now); !ok {
		t.Fatal("a fixable plan must apply in auto")
	}
	Record(&s, p.PlanRev, true, now)
	if ok, why := Gate(ModeAuto, p, s, now); ok || why != "already_applied" {
		t.Fatalf("%v %q", ok, why)
	}
}

func TestAFailedInstallBacksOffAndIsNotRetriedInALoop(t *testing.T) {
	p := fixable("rev-rtk", "tool.rtk", baseline.InstallTool)
	t0 := time.Now()
	var s AutoState
	for i := 0; i < MaxFailures; i++ {
		if ok, why := Gate(ModeAuto, p, s, t0.Add(99999*time.Second)); !ok {
			t.Fatalf("attempt %d skipped: %q", i, why)
		}
		Record(&s, p.PlanRev, false, t0)
	}
	if ok, why := Gate(ModeAuto, p, s, t0.Add(99999*time.Second)); ok || why != "gave_up" {
		t.Fatalf("%v %q", ok, why)
	}
}

func TestNothingFixableIsSkipped(t *testing.T) {
	if ok, why := Gate(ModeAuto, Plan{PlanRev: "r"}, AutoState{}, time.Now()); ok || why != "nothing_to_fix" {
		t.Fatalf("%v %q", ok, why)
	}
}

func TestFailuresBackOffThenGiveUpAndAChangedPlanResets(t *testing.T) {
	p := planWithFix()
	t0 := time.Now()
	var s AutoState
	if d, retry := Record(&s, p.PlanRev, false, t0); !retry || d != 5*time.Minute {
		t.Fatalf("a retry must be scheduled: %v %v", d, retry)
	}
	if s.Failures != 1 {
		t.Fatalf("failures %d", s.Failures)
	}
	if ok, why := Gate(ModeAuto, p, s, t0); ok || why != "backoff" {
		t.Fatalf("%v %q", ok, why)
	}
	if ok, _ := Gate(ModeAuto, p, s, t0.Add(301*time.Second)); !ok {
		t.Fatal("after the first backoff the retry must run")
	}
	if d, retry := Record(&s, p.PlanRev, false, t0.Add(301*time.Second)); !retry || d != 30*time.Minute {
		t.Fatalf("second backoff %v %v", d, retry)
	}
	if _, retry := Record(&s, p.PlanRev, false, t0.Add(2101*time.Second)); retry {
		t.Fatal("the third failure must stop for good")
	}
	if s.Failures != 3 {
		t.Fatalf("failures %d", s.Failures)
	}
	if ok, why := Gate(ModeAuto, p, s, t0.Add(99999*time.Second)); ok || why != "gave_up" {
		t.Fatalf("%v %q", ok, why)
	}
	other := p
	other.PlanRev = "other-rev"
	if ok, _ := Gate(ModeAuto, other, s, t0.Add(99999*time.Second)); !ok {
		t.Fatal("a changed plan must reset the give-up")
	}
}

func TestPartialOrSkippedOutcomesAreNotASuccess(t *testing.T) {
	o := func(r string) Outcome { return Outcome{ID: "x", Result: r} }
	if !AllApplied(ApplyRun{Outcomes: []Outcome{o("applied"), o("present")}}) {
		t.Fatal("applied and present both count")
	}
	if AllApplied(ApplyRun{Outcomes: []Outcome{o("applied"), o("skipped")}}) {
		t.Fatal("a skipped key must be retried, not marked done")
	}
	if AllApplied(ApplyRun{Outcomes: []Outcome{o("applied")}, Error: "backup_failed"}) {
		t.Fatal("an errored run is not a success")
	}
	if AllApplied(ApplyRun{}) {
		t.Fatal("an empty run is not a success")
	}
}

func TestAutoStoreKeepsStatePerHost(t *testing.T) {
	a := NewAuto()
	now := time.Now()
	if d, retry := a.SaveResult("gpu", "rev", false, now); !retry || d != 5*time.Minute {
		t.Fatalf("%v %v", d, retry)
	}
	if st := a.State("gpu"); st.Failures != 1 || st.PlanRev != "rev" {
		t.Fatalf("%+v", st)
	}
	if st := a.State("other"); st.Failures != 0 {
		t.Fatalf("other host leaked: %+v", st)
	}
	gpu := a.HostLock("gpu")
	if gpu != a.HostLock("gpu") || gpu == a.HostLock("other") {
		t.Fatal("one lock per host")
	}
}
