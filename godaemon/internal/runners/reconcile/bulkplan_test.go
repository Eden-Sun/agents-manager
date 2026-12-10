package reconcile

import (
	"errors"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func cand(name, kind, state, status string, hasUpdate, inFlight bool) Cand {
	zero := uint32(0)
	return Cand{BotID: "b-" + name, Name: name, Kind: kind, ManagedBy: "user", State: state, AgentStatus: status,
		HasUpdate: hasUpdate, TurnInFlight: inFlight, BackgroundJobs: &zero}
}

func names(cs []Cand) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

func skipCodes(ss []Skipped) []string {
	out := []string{}
	for _, s := range ss {
		out = append(out, s.Why.Code())
	}
	return out
}

func u32(n uint32) *uint32 { return &n }

func TestWorkingAndBlockedAreSkipped(t *testing.T) {
	t.Parallel()
	goList, skip := Plan([]Cand{
		cand("idle-1", "claude", "running", "idle", true, false),
		cand("busy", "claude", "running", "working", true, false),
		cand("asking", "claude", "running", "blocked", true, false),
		cand("idle-2", "claude", "running", "idle", true, false),
	})
	if !reflect.DeepEqual(names(goList), []string{"idle-1", "idle-2"}) {
		t.Fatal(names(goList))
	}
	if len(skip) != 2 || skip[0].Cand.Name != "busy" || skip[0].Why.Code() != "working" || skip[1].Cand.Name != "asking" || skip[1].Why.Code() != "blocked" {
		t.Fatalf("%+v", skip)
	}
}

func TestAnInFlightTurnIsSkippedEvenWhenIdle(t *testing.T) {
	t.Parallel()
	goList, skip := Plan([]Cand{cand("mid-turn", "claude", "running", "idle", true, true)})
	if len(goList) != 0 || skip[0].Why != SkipTurnInFlight {
		t.Fatalf("%v %v", goList, skip)
	}
}

func TestUnstableRunsAreSkipped(t *testing.T) {
	t.Parallel()
	goList, skip := Plan([]Cand{
		cand("booting", "claude", "starting", "idle", true, false),
		cand("dying", "claude", "stopping", "idle", true, false),
		cand("dunno", "claude", "running", "unknown", true, false),
	})
	if len(goList) != 0 || !reflect.DeepEqual(skipCodes(skip), []string{"not_running", "not_running", "unknown_status"}) {
		t.Fatalf("%v %v", goList, skipCodes(skip))
	}
}

func TestNonCandidatesAreNotReportedAtAll(t *testing.T) {
	t.Parallel()
	cands := []Cand{
		cand("gk", "grok", "running", "working", true, false),
		cand("cl-no-update", "claude", "running", "idle", false, false),
		cand("cl-yes", "claude", "running", "idle", true, false),
	}
	goList, skip := Plan(cands)
	if !reflect.DeepEqual(names(goList), []string{"cl-yes"}) || len(skip) != 0 {
		t.Fatalf("%v %v", names(goList), skip)
	}
	if IsCandidate(cands[0]) || IsCandidate(cands[1]) {
		t.Fatal("grok and no-update are not candidates")
	}
}

func TestACodexWithTheUpdateAlreadyInstalledJoinsTheBatchLikeClaude(t *testing.T) {
	t.Parallel()
	cx := cand("cx", "codex", "running", "idle", true, false)
	goList, skip := Plan([]Cand{cx})
	if !IsCandidate(cx) || !reflect.DeepEqual(names(goList), []string{"cx"}) || len(skip) != 0 {
		t.Fatalf("%v %v", goList, skip)
	}
}

func TestACodexThatStillNeedsAManualInstallIsSkippedWithAClearReason(t *testing.T) {
	t.Parallel()
	cx := cand("cx", "codex", "running", "idle", true, false)
	cx.NeedsManualInstall = true
	goList, skip := Plan([]Cand{cx})
	if !IsCandidate(cx) || len(goList) != 0 || skip[0].Why != SkipNeedsManualInstall {
		t.Fatalf("%v %v", goList, skip)
	}
}

func TestAClaudeThatStillNeedsAManualInstallIsNotRestarted(t *testing.T) {
	t.Parallel()
	c := cand("claude", "claude", "running", "idle", true, false)
	c.NeedsManualInstall = true
	goList, skip := Plan([]Cand{c})
	if !IsCandidate(c) || len(goList) != 0 || skip[0].Why != SkipNeedsManualInstall {
		t.Fatalf("%v %v", goList, skip)
	}
}

func TestChildrenAreListedAsSkippedNotRestarted(t *testing.T) {
	t.Parallel()
	kid := cand("kid", "claude", "running", "idle", true, false)
	kid.ManagedBy, kid.Child = "child", true
	goList, skip := Plan([]Cand{kid, cand("mine", "claude", "running", "idle", true, false)})
	if !reflect.DeepEqual(names(goList), []string{"mine"}) || len(skip) != 1 || skip[0].Cand.Name != "kid" || skip[0].Why != SkipChild {
		t.Fatalf("%v %v", goList, skip)
	}
	if SkipChild.Code() != "child" {
		t.Fatal(SkipChild.Code())
	}
}

func TestABotWithBackgroundWorkIsSkippedButAnUnobservedOneIsNot(t *testing.T) {
	t.Parallel()
	busy := cand("bg", "claude", "running", "idle", true, false)
	busy.BackgroundJobs = u32(2)
	unknown := cand("unknown", "claude", "running", "idle", true, false)
	unknown.BackgroundJobs = nil
	goList, skip := Plan([]Cand{busy, cand("none", "claude", "running", "idle", true, false), unknown})
	if !reflect.DeepEqual(names(goList), []string{"none", "unknown"}) || len(skip) != 1 {
		t.Fatalf("%v %v", names(goList), skip)
	}
	if skip[0].Why != SkipBackgroundJobs(2) || skip[0].Why.Code() != "background_jobs" || skip[0].Why.Label() != "背景執行中（2）" {
		t.Fatalf("%+v %s", skip[0].Why, skip[0].Why.Label())
	}
	working := cand("w", "claude", "running", "working", true, false)
	working.BackgroundJobs = u32(1)
	if w, ok := SkipReason(working); !ok || w != SkipWorking {
		t.Fatal(w)
	}
}

func TestABotInTheUsersDefaultSessionIsSkipped(t *testing.T) {
	t.Parallel()
	mine := cand("mine", "claude", "running", "idle", true, false)
	mine.DefaultSession = true
	goList, skip := Plan([]Cand{mine})
	if len(goList) != 0 || skip[0].Why != SkipDefaultSession || skip[0].Why.Code() != "default_session" {
		t.Fatal(skip)
	}
}

func TestABusyChildIsSkippedForBeingAChildFirst(t *testing.T) {
	t.Parallel()
	kid := cand("kid", "claude", "running", "working", true, false)
	kid.ManagedBy, kid.Child = "child", true
	goList, skip := Plan([]Cand{kid})
	if len(goList) != 0 || skip[0].Why != SkipChild {
		t.Fatal(skip)
	}
}

func TestTheSupervisorIsRestartedLast(t *testing.T) {
	t.Parallel()
	ts := func(ids ...string) []Target {
		out := []Target{}
		for _, id := range ids {
			out = append(out, Target{BotID: id, Name: "n-" + id})
		}
		return out
	}
	order := func(v []Target) []string {
		out := []string{}
		for _, t := range v {
			out = append(out, t.BotID)
		}
		return out
	}
	agm := "agm"
	in := ts("a", "agm", "b", "c")
	if got := order(SupervisorLast(in, &agm)); !reflect.DeepEqual(got, []string{"a", "b", "c", "agm"}) {
		t.Fatal(got)
	}
	if order(in)[1] != "agm" {
		t.Fatal("SupervisorLast must not reorder its input in place")
	}
	if got := order(SupervisorLast(ts("a", "b"), &agm)); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatal(got)
	}
	if got := order(SupervisorLast(ts("agm", "a"), nil)); !reflect.DeepEqual(got, []string{"agm", "a"}) {
		t.Fatal(got)
	}
}

func TestANotIdleRefusalUnderTheLockIsASkipNotAFailure(t *testing.T) {
	t.Parallel()
	conflict := func(busy string) error {
		return ports.NewLcConflict("not_idle", map[string]any{"bot_id": "b", "busy": busy})
	}
	cases := map[string]Skip{"working": SkipWorking, "blocked": SkipBlocked, "turn_in_flight": SkipTurnInFlight, "not_running": SkipNotRunning, "???": SkipUnknownStatus,
		"background_jobs:3": SkipBackgroundJobs(3), "background_jobs:+4": SkipBackgroundJobs(4), "background_jobs:x": SkipUnknownStatus}
	for busy, want := range cases {
		if got, ok := busySkip(conflict(busy)); !ok || got != want {
			t.Errorf("%s: %v %v", busy, got, ok)
		}
	}
	if got, ok := busySkip(ports.NewLcConflict("not_idle", map[string]any{"busy": "background_jobs", "background_jobs": 2})); !ok || got != SkipBackgroundJobs(2) {
		t.Errorf("background_jobs count: %v", got)
	}
	if got, ok := busySkip(ports.NewLcConflict("not_idle", map[string]any{"busy": "background_jobs", "background_jobs": float64(0)})); !ok || got != SkipUnknownStatus {
		t.Errorf("zero background jobs: %v", got)
	}
	if got, ok := busySkip(ports.NewLcConflict("host_superseded", nil)); !ok || got != SkipHostSuperseded {
		t.Errorf("host_superseded: %v", got)
	}
	if _, ok := busySkip(ports.NewLcConflict("default_session", map[string]any{})); ok {
		t.Error("default_session is not busy")
	}
	if _, ok := busySkip(&ports.LcError{Kind: ports.LcUpstream, Message: "herdr down"}); ok {
		t.Error("upstream is not busy")
	}
	if _, ok := busySkip(errors.New("plain")); ok {
		t.Error("plain errors are not busy")
	}
}

func TestNothingToDoIsAnEmptyPlan(t *testing.T) {
	t.Parallel()
	goList, skip := Plan(nil)
	if len(goList) != 0 || len(skip) != 0 {
		t.Fatal(goList, skip)
	}
}

func TestTheZeroSkipIsNotAReason(t *testing.T) {
	t.Parallel()
	var z Skip
	if z.Valid() || z.Code() == "child" || z == SkipChild {
		t.Fatal("zero Skip must not alias a real reason")
	}
	if _, ok := SkipReason(cand("ok", "claude", "running", "idle", true, false)); ok {
		t.Fatal("a clean candidate has no reason")
	}
}

func TestWhyFlattensLifecycleErrorsLikeRust(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want string
	}{
		{&ports.LcError{Kind: ports.LcNotFound, Message: "bot"}, "找不到 bot"},
		{&ports.LcError{Kind: ports.LcUpstream, Message: "herdr down"}, "herdr down"},
		{&ports.LcError{Kind: ports.LcBad, Message: "bad input"}, "bad input"},
		{ports.NewLcConflict("name_taken", nil), "name_taken"},
		{&ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"message": "later"}}, "later"},
		{&ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"reason": 7, "message": "later"}}, `{"message":"later","reason":7}`},
		{errors.New("plain"), "plain"},
	}
	for _, c := range cases {
		if got := why(c.err); got != c.want {
			t.Errorf("why(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}
