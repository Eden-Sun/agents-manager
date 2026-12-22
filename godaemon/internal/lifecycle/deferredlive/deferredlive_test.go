package deferredlive

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type fakes struct {
	mu       sync.Mutex
	outcomes []prompt.LiveApplyOutcome
	calls    []Pending
	events   []string
	during   func()
}

func (f *fakes) ApplyLiveSettingWithRevision(_ context.Context, _ string, fields []string, baseline, target string) prompt.LiveApplyOutcome {
	f.mu.Lock()
	f.calls = append(f.calls, Pending{Fields: fields, BaselineRev: baseline, TargetRev: target})
	out := prompt.LiveApplyOutcome{Kind: prompt.LiveApplied}
	if len(f.outcomes) > 0 {
		out, f.outcomes = f.outcomes[0], f.outcomes[1:]
	}
	during := f.during
	f.during = nil
	f.mu.Unlock()
	if during != nil {
		during()
	}
	return out
}

func (f *fakes) Emit(_ context.Context, kind string, payload any) error {
	f.mu.Lock()
	f.events = append(f.events, kind+":"+payload.(map[string]any)["bot_id"].(string))
	f.mu.Unlock()
	return nil
}

func (f *fakes) applied() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func newService(t *testing.T) (*Service, *fakes, *portstest.FakeBgTasks) {
	t.Helper()
	f, tasks := &fakes{}, &portstest.FakeBgTasks{}
	s, err := New(Deps{Apply: f, Events: f, Clock: apibotcore.NewLiveClock(), Tasks: tasks})
	if err != nil {
		t.Fatal(err)
	}
	return s, f, tasks
}

func TestADeletedBotsDeferredLiveApplyIsDropped(t *testing.T) {
	t.Parallel()
	s, _, _ := newService(t)
	for _, bot := range []string{"defer-gone", "defer-kept"} {
		if !s.Defer(bot, []string{"model"}, "r0", "r1", false) {
			t.Fatal(bot)
		}
	}
	s.RetainBots([]string{"defer-kept"})
	if s.IsDeferred("defer-gone") || !s.IsDeferred("defer-kept") {
		t.Fatal("only the live bot keeps its deferred apply")
	}
	s.RetainBots(nil)
	if s.IsDeferred("defer-kept") {
		t.Fatal("an empty live list drops everything")
	}
}

func TestOnlyABusyBotIsWorthWaitingFor(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]bool{
		"slash_gate: agent_busy":        true,
		"slash_gate: turn_in_flight":    true,
		"codex: busy_not_ready":         true,
		"busy_not_ready":                false,
		"slash_gate: not_running":       false,
		"codex: readback_fast_mismatch": false,
	} {
		if IsBusyReason(reason) != want {
			t.Fatalf("%q", reason)
		}
	}
}

func TestDeferringCollectsKnownFieldsOnceAndTakeEmptiesIt(t *testing.T) {
	t.Parallel()
	s, _, _ := newService(t)
	id := "test-deferred-live-bot"
	if s.IsDeferred(id) {
		t.Fatal("nothing is deferred yet")
	}
	if !s.Defer(id, []string{"fast", "bogus", "fast"}, "baseline-a", "target-a", false) || !s.Defer(id, []string{"effort"}, "baseline-b", "target-b", false) {
		t.Fatal("both must defer")
	}
	if !s.IsDeferred(id) {
		t.Fatal("deferred")
	}
	got, ok := s.take(id)
	want := Pending{Fields: []string{"fast", "effort"}, BaselineRev: "baseline-a", TargetRev: "target-b"}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("coalescing retains the first loaded baseline and newest requested revision: %+v", got)
	}
	if s.IsDeferred(id) {
		t.Fatal("take 之後就沒了：不會套兩次")
	}
	if _, ok := s.take(id); ok {
		t.Fatal("a second take finds nothing")
	}
}

func TestASingleFieldKindDoesNotMergeASecondField(t *testing.T) {
	t.Parallel()
	s, _, _ := newService(t)
	id := "test-deferred-live-single"
	if !s.Defer(id, []string{"model"}, "base", "t1", true) {
		t.Fatal("first")
	}
	if !s.Defer(id, []string{"model"}, "base", "t2", true) {
		t.Fatal("同一個欄位再改：更新目標版本")
	}
	if s.Defer(id, []string{"effort"}, "base", "t3", true) {
		t.Fatal("別的欄位：不排，回需重啟")
	}
	got, ok := s.take(id)
	if !ok || !reflect.DeepEqual(got, Pending{Fields: []string{"model"}, BaselineRev: "base", TargetRev: "t2", SingleField: true}) {
		t.Fatalf("%+v", got)
	}
	if !s.Defer(id, []string{"effort"}, "base", "t4", true) {
		t.Fatal("清空後新的一筆照排")
	}
	s.take(id)
}

func TestASingleFieldKindKeepsItsRuleWhileAnApplyIsInFlight(t *testing.T) {
	t.Parallel()
	s, _, _ := newService(t)
	id := "test-deferred-live-single-in-flight"
	if !s.Defer(id, []string{"model"}, "base", "t1", true) {
		t.Fatal("first")
	}
	queued, gen, ok := s.takeForApply(id)
	if !ok {
		t.Fatal("take for apply")
	}
	if s.Defer(id, []string{"effort"}, "base", "t2", true) {
		t.Fatal("in-flight model must not leave an empty-map window for effort")
	}
	if !s.Defer(id, []string{"model"}, "base", "t3", true) {
		t.Fatal("same-field updates still defer")
	}
	s.requeue(id, gen, queued)
	got, _ := s.take(id)
	if !reflect.DeepEqual(got.Fields, []string{"model"}) || got.BaselineRev != "base" || got.TargetRev != "t3" || !got.SingleField {
		t.Fatalf("%+v", got)
	}
}

func TestABusyRequeueKeepsTheNewerTargetAndTheOlderBaseline(t *testing.T) {
	t.Parallel()
	s, _, _ := newService(t)
	id := "test-deferred-requeue"
	if !s.Defer(id, []string{"fast"}, "b1", "t1", false) {
		t.Fatal("first")
	}
	queued, gen, _ := s.takeForApply(id)
	if !s.Defer(id, []string{"effort"}, "b2", "t2", false) {
		t.Fatal("second")
	}
	s.requeue(id, gen, queued)
	got, _ := s.take(id)
	if got.TargetRev != "t2" || got.BaselineRev != "b1" {
		t.Fatalf("%+v", got)
	}
	if !slices.Contains(got.Fields, "fast") || !slices.Contains(got.Fields, "effort") || len(got.Fields) != 2 {
		t.Fatalf("%+v", got.Fields)
	}
}

func TestABusyRequeueWithoutANewerPatchRestoresItAsIs(t *testing.T) {
	t.Parallel()
	s, _, _ := newService(t)
	id := "test-deferred-requeue-same"
	if !s.Defer(id, []string{"model", "fast"}, "b1", "t1", false) {
		t.Fatal("first")
	}
	queued, gen, _ := s.takeForApply(id)
	s.requeue(id, gen, queued)
	got, ok := s.take(id)
	if !ok || !reflect.DeepEqual(got, queued) {
		t.Fatalf("%+v", got)
	}
}

func TestApplyOnceRequeuesOnlyWhenTheBotIsBusy(t *testing.T) {
	t.Parallel()
	s, f, tasks := newService(t)
	if _, ok := s.ApplyOnce(context.Background(), "b"); ok || f.applied() != 0 {
		t.Fatal("nothing deferred means nothing applied")
	}
	s.Defer("b", []string{"fast"}, "base", "t1", false)
	f.outcomes = []prompt.LiveApplyOutcome{{Kind: prompt.LiveFailed, Reason: "slash_gate: turn_in_flight"}}
	out, ok := s.ApplyOnce(context.Background(), "b")
	if !ok || out.Kind != prompt.LiveFailed || !s.IsDeferred("b") {
		t.Fatalf("a busy bot keeps its deferred apply: %+v", out)
	}
	tasks.Wait()
	if f.applied() != 1 {
		t.Fatalf("a busy result must wait for the next idle edge, not reschedule itself: %d", f.applied())
	}
	f.outcomes = []prompt.LiveApplyOutcome{{Kind: prompt.LiveFailed, Reason: "codex: readback_fast_mismatch"}}
	if _, ok := s.ApplyOnce(context.Background(), "b"); !ok || s.IsDeferred("b") {
		t.Fatal("a real failure drops the deferred apply and leaves the restart badge")
	}
	s.Defer("b", []string{"effort"}, "base", "t2", false)
	f.outcomes = []prompt.LiveApplyOutcome{{Kind: prompt.LiveBookkeepingPending, Reason: "live_runtime_write_failed: x"}}
	if _, ok := s.ApplyOnce(context.Background(), "b"); !ok || s.IsDeferred("b") {
		t.Fatal("pending bookkeeping is finished by the DB-only retry, not by another TUI apply")
	}
	if !reflect.DeepEqual(f.events, []string{"bot_changed:b", "bot_changed:b", "bot_changed:b"}) {
		t.Fatal(f.events)
	}
	if got := f.calls[2]; !reflect.DeepEqual(got, Pending{Fields: []string{"effort"}, BaselineRev: "base", TargetRev: "t2"}) {
		t.Fatalf("%+v", got)
	}
}

func TestAPatchDuringAnApplyIsAppliedAfterwards(t *testing.T) {
	s, f, tasks := newService(t)
	s.Defer("b", []string{"fast"}, "base", "t1", false)
	f.during = func() {
		if !s.Defer("b", []string{"effort"}, "t1", "t2", false) {
			t.Error("a patch during the apply must still defer")
		}
	}
	start := time.Now()
	if _, ok := s.ApplyOnce(context.Background(), "b"); !ok {
		t.Fatal("applied")
	}
	tasks.Wait()
	if f.applied() != 2 || s.IsDeferred("b") {
		t.Fatalf("the newer patch must be applied by a follow-up: calls=%d", f.applied())
	}
	if time.Since(start) < IdleSettle {
		t.Fatal("the follow-up waits for the idle settle")
	}
	if got := f.calls[1]; !reflect.DeepEqual(got, Pending{Fields: []string{"effort"}, BaselineRev: "t1", TargetRev: "t2"}) {
		t.Fatalf("%+v", got)
	}
}

func TestScheduleDoesNothingWithoutADeferredApply(t *testing.T) {
	t.Parallel()
	s, f, tasks := newService(t)
	s.Schedule(context.Background(), "b")
	tasks.Wait()
	if f.applied() != 0 {
		t.Fatal("nothing to apply")
	}
	if _, err := New(Deps{}); err != ErrMissingDeps {
		t.Fatal(err)
	}
}

func TestADeferredModelSwitchIsDroppedWhileTheModelIsHeld(t *testing.T) {
	t.Parallel()
	s, f, _ := newService(t)
	s.SetModelHeld(func(context.Context, string) bool { return true })
	s.Defer("held-only", []string{"model"}, "r0", "r1", false)
	if _, ran := s.ApplyOnce(context.Background(), "held-only"); !ran || f.applied() != 0 || s.IsDeferred("held-only") {
		t.Fatal(ran, f.applied(), s.IsDeferred("held-only"))
	}
	s.Defer("held-mixed", []string{"model", "effort"}, "r0", "r1", false)
	s.ApplyOnce(context.Background(), "held-mixed")
	if f.applied() != 1 || !slices.Equal(f.calls[0].Fields, []string{"effort"}) {
		t.Fatal(f.calls)
	}
}
