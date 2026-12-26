package backgroundhook

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func fixture(t *testing.T) map[string]any {
	t.Helper()
	path := filepath.Join("testdata", "claude-2.1.287-stop-background-tasks.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

type env struct {
	t        *testing.T
	clock    *portstest.FakeClock
	snaps    *Snapshots
	counts   *lcaux.BackgroundCounts
	tasks    *portstest.FakeBgTasks
	hook     *Hook
	mu       sync.Mutex
	statuses []ports.BotID
	services uint32
	run      db.Run
}

func setup(t *testing.T) *env {
	t.Helper()
	pane := "w1:p1"
	e := &env{t: t, clock: portstest.NewFakeClock(1_800_000_000_000), tasks: &portstest.FakeBgTasks{}, run: db.Run{ID: "run-1", BotID: "bot-1", PaneID: &pane}}
	e.snaps = New(e.clock)
	e.counts = lcaux.NewBackgroundCounts(e.clock)
	e.hook = NewHook(Deps{
		Snapshots: e.snaps, Counts: e.counts, Tasks: e.tasks,
		Status: func(_ context.Context, bot ports.BotID) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.statuses = append(e.statuses, bot)
		},
		Services: func(context.Context, db.Run, string) uint32 {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.services
		},
	})
	return e
}

func (e *env) stop(payload any) {
	e.t.Helper()
	e.hook.OnStop(context.Background(), e.run, payload)
	e.tasks.Wait()
}

func (e *env) pushed() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.statuses)
}

func (e *env) known() (uint32, bool) { return e.counts.Known(e.run.ID) }

func (e *env) expire() { e.clock.Advance(Grace + time.Second) }

type overlay struct{ s *Snapshots }

func (overlay) ComposerWarning(string) bool            { return false }
func (overlay) AgyWaiting(*string, string, uint32) any { return nil }
func (o overlay) HookDetails(id string) (any, any)     { return o.s.HookDetails(id) }
func (overlay) BlockedReason(string) any               { return nil }
func (overlay) PromptSuggestion(string, *string) any   { return nil }
func (overlay) CompactingSince(string, time.Time) any  { return nil }
func (overlay) TurnErrorKind(string) *string           { return nil }

func (e *env) runJSON() map[string]any {
	e.t.Helper()
	v, err := lcaux.RunJSON(e.counts, e.clock, overlay{e.snaps}, map[string]any{"id": e.run.ID}, &e.run.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

func TestTheRealPayloadShapeParsesAndAnAbsentKeyMeansAnOldClaude(t *testing.T) {
	r, ok := Parse(fixture(t))
	if !ok || len(r.Tasks) != 2 {
		t.Fatalf("2.1.287 payload: %+v %v", r, ok)
	}
	if r.Tasks[0].Kind != "shell" || r.Tasks[0].Status != "running" {
		t.Fatalf("first task = %+v", r.Tasks[0])
	}
	if r.Tasks[0].Command == nil || *r.Tasks[0].Command != "sleep 600 && echo done" {
		t.Fatalf("command = %v", r.Tasks[0].Command)
	}
	if want := []Cron{{ID: "c1", Schedule: "30 14 2 10 *", Recurring: false, Prompt: "check the build"}}; !reflect.DeepEqual(r.Crons, want) {
		t.Fatalf("crons = %+v", r.Crons)
	}
	old := fixture(t)
	delete(old, "background_tasks")
	if _, ok := Parse(old); ok {
		t.Fatal("an old claude has no key: that is 'did not say', not 'zero'")
	}
	empty := fixture(t)
	empty["background_tasks"] = []any{}
	if r, ok := Parse(empty); !ok || len(r.Tasks) != 0 {
		t.Fatalf("an empty array means 'said: none', got %+v %v", r, ok)
	}
	odd := fixture(t)
	odd["background_tasks"] = "nope"
	if _, ok := Parse(odd); ok {
		t.Fatal("a wrong shape counts as not said")
	}
	sparse := fixture(t)
	sparse["background_tasks"] = []any{map[string]any{"id": "x"}, float64(7)}
	r, ok = Parse(sparse)
	if !ok || len(r.Tasks) != 1 {
		t.Fatalf("non-object elements are skipped, got %+v", r.Tasks)
	}
	if r.Tasks[0].Kind != "unknown" {
		t.Fatalf("kind = %q", r.Tasks[0].Kind)
	}
}

func TestOnlyShellsCanBeServicesAndEverythingElseCounts(t *testing.T) {
	p := fixture(t)
	p["background_tasks"] = []any{
		map[string]any{"id": "1", "type": "shell", "status": "running", "description": "a"},
		map[string]any{"id": "2", "type": "shell", "status": "running", "description": "dev server"},
		map[string]any{"id": "3", "type": "subagent", "status": "running", "description": "review", "agent_type": "Explore"},
	}
	r, _ := Parse(p)
	s := Snapshot{Reported: r}
	if s.Jobs() != 3 {
		t.Fatalf("services unknown: nothing deducted, got %d", s.Jobs())
	}
	one, nine := uint32(1), uint32(9)
	s.Services = &one
	if s.Jobs() != 2 {
		t.Fatalf("jobs = %d", s.Jobs())
	}
	s.Services = &nine
	if s.Jobs() != 1 {
		t.Fatalf("deduction stops at the non-shell tasks, got %d", s.Jobs())
	}
}

func TestAStopWithBackgroundTasksSetsTheCountAndTheDetailsAtOnce(t *testing.T) {
	e := setup(t)
	if _, ok := e.known(); ok {
		t.Fatal("nothing is known before the first Stop")
	}
	e.stop(fixture(t))
	if n, ok := e.known(); !ok || n != 2 {
		t.Fatalf("the count must not wait for the 30s patrol, got %d %v", n, ok)
	}
	if e.pushed() == 0 || e.statuses[0] != "bot-1" {
		t.Fatalf("a changed count must push bot_status, got %v", e.statuses)
	}
	v := e.runJSON()
	if n, ok := v["background_jobs"].(*uint32); !ok || n == nil || *n != 2 {
		t.Fatalf("background_jobs = %#v", v["background_jobs"])
	}
	if v["background_source"] != "hook" {
		t.Fatalf("background_source = %v", v["background_source"])
	}
	tasks := v["background_tasks"].([]any)
	if first := tasks[0].(map[string]any); first["description"] != "wait for the remote build" || first["type"] != "shell" {
		t.Fatalf("first task = %v", first)
	}
	if crons := v["session_crons"].([]any); crons[0].(map[string]any)["schedule"] != "30 14 2 10 *" {
		t.Fatalf("crons = %v", crons)
	}

	none := fixture(t)
	delete(none, "background_tasks")
	e.stop(none)
	if n, ok := e.known(); !ok || n != 2 {
		t.Fatalf("no key: untouched, left to the screen, got %d %v", n, ok)
	}

	empty := fixture(t)
	empty["background_tasks"] = []any{}
	e.stop(empty)
	if n, ok := e.known(); !ok || n != 0 {
		t.Fatalf("known = %d %v", n, ok)
	}
	v = e.runJSON()
	if got, ok := v["background_tasks"].([]any); !ok || len(got) != 0 {
		t.Fatalf("'none' is evidence too: an empty list, not null, got %#v", v["background_tasks"])
	}
	if crons, ok := v["session_crons"].([]any); !ok || len(crons) != 1 {
		t.Fatalf("session_crons = %#v", v["session_crons"])
	}
}

func (e *env) noDetails(why string) {
	e.t.Helper()
	if tasks, crons := e.snaps.HookDetails(e.run.ID); tasks != nil || crons != nil {
		e.t.Fatalf("%s: details = %v %v", why, tasks, crons)
	}
}

func (e *env) reconcile(screen, want uint32, why string) {
	e.t.Helper()
	if got := e.snaps.Reconcile(e.run.ID, screen); got != want {
		e.t.Fatalf("%s: reconcile(%d) = %d, want %d", why, screen, got, want)
	}
}

func TestTheScreenDoesNotOverruleAFreshHookReportButDoesOverruleAStaleOne(t *testing.T) {
	e := setup(t)
	e.stop(fixture(t))
	e.reconcile(0, 2, "fresh hook wins")
	e.expire()
	e.reconcile(0, 0, "stale hook yields")
	e.noDetails("dropped with the snapshot")
	e.reconcile(3, 3, "no snapshot")

	e.stop(fixture(t))
	e.expire()
	e.reconcile(1, 1, "stale again")
	e.noDetails("stale shell-only details are dropped")
	empty := fixture(t)
	empty["background_tasks"] = []any{}
	e.stop(empty)
	e.reconcile(1, 0, "a fresh 'none' wins")
	e.expire()
	e.reconcile(1, 1, "a stale 'none' yields")
	e.noDetails("stale none")
}

func TestAStaleHookShellCountIsReplacedByTheCurrentScreenCount(t *testing.T) {
	e := setup(t)
	e.stop(map[string]any{
		"background_tasks": []any{
			map[string]any{"id": "shell-1", "type": "shell", "status": "running", "description": "sleep 1"},
			map[string]any{"id": "shell-2", "type": "shell", "status": "running", "description": "sleep 2"},
		},
		"session_crons": []any{},
	})
	e.expire()
	e.reconcile(1, 1, "the stale hook said two, but only one shell remains on screen")
	e.noDetails("screen-derived counts must not expose stale hook task details")
}

func TestAStaleNonShellHookTaskFallsBackToTheCurrentScreen(t *testing.T) {
	e := setup(t)
	e.stop(map[string]any{
		"background_tasks": []any{map[string]any{"id": "agent-1", "type": "subagent", "status": "running", "description": "review"}},
		"session_crons":    []any{},
	})
	e.expire()
	e.reconcile(2, 2, "stale hook data yields to current screen count")
	e.noDetails("stale hook details are no longer authoritative")
}

func TestARunThatEndedLeavesNothingBehind(t *testing.T) {
	e := setup(t)
	e.stop(fixture(t))
	e.snaps.RetainRuns(nil)
	e.noDetails("retain")
}

func TestResidentServicesAreDeductedOnceTheyAreKnown(t *testing.T) {
	e := setup(t)
	e.services = 1
	e.stop(fixture(t))
	if n, ok := e.known(); !ok || n != 1 {
		t.Fatalf("one of the two shells serves a port, got %d %v", n, ok)
	}
	if e.pushed() != 2 {
		t.Fatalf("the first count and the deduction each push bot_status, got %d", e.pushed())
	}
	before := e.pushed()
	e.stop(fixture(t))
	if e.pushed() != before+2 {
		t.Fatalf("an identical report recounts two before the deduction lands, pushes = %d (was %d)", e.pushed(), before)
	}
}

func TestAnOlderServicesAnswerDoesNotOverwriteANewerReport(t *testing.T) {
	e := setup(t)
	e.hook.d.Tasks = heldTasks{}
	e.stop(fixture(t))
	e.hook.refineServices(context.Background(), e.run, 0)
	if n, _ := e.known(); n != 2 {
		t.Fatalf("a services answer for another snapshot must be ignored, got %d", n)
	}
	noPane := e.run
	noPane.PaneID = nil
	e.hook.refineServices(context.Background(), noPane, e.snaps.seq)
	if tasks, _ := e.snaps.HookDetails(e.run.ID); len(tasks.([]any)) != 2 {
		t.Fatal("a run without a pane must leave the snapshot alone")
	}
}

type heldTasks struct{}

func (heldTasks) PortMode() ports.Mode                              { return ports.ModeReplay }
func (heldTasks) Go(context.Context, string, func(context.Context)) {}
func (heldTasks) Wait()                                             {}

func TestArtifactWatcherIsExcludedWhileOtherMonitorsAndShellsStillCount(t *testing.T) {
	watcher := map[string]any{
		"description": "live updates for artifact https://claude.ai/artifact/XXXX (re-armed on session resume)",
		"id":          "s5qw612go",
		"status":      "running",
		"type":        "monitor",
	}
	shell := map[string]any{
		"id":          "sh1",
		"type":        "shell",
		"status":      "running",
		"description": "run tests",
	}
	normalMonitor := map[string]any{
		"id":          "m1",
		"type":        "monitor",
		"status":      "running",
		"description": "watch deploy status",
	}
	shellSamePrefix := map[string]any{
		"id":          "sh2",
		"type":        "shell",
		"status":      "running",
		"description": "live updates for artifact https://claude.ai/artifact/XXXX",
	}

	e := setup(t)
	e.stop(map[string]any{"background_tasks": []any{watcher}, "session_crons": []any{}})
	if n, ok := e.known(); !ok || n != 0 {
		t.Fatalf("only watcher: known = (%d, %v), want (0, true)", n, ok)
	}
	if got := e.snaps.HookJobs(e.run.ID); got != 0 {
		t.Fatalf("only watcher: HookJobs = %d, want 0", got)
	}
	v := e.runJSON()
	if got, ok := v["background_tasks"].([]any); !ok || len(got) != 0 {
		t.Fatalf("only watcher: background_tasks = %#v, want empty slice", v["background_tasks"])
	}
	if v["background_source"] != "hook" {
		t.Fatalf("only watcher: background_source = %v, want hook", v["background_source"])
	}

	e.stop(map[string]any{"background_tasks": []any{watcher, shell}, "session_crons": []any{}})
	if n, ok := e.known(); !ok || n != 1 {
		t.Fatalf("watcher + shell: known = (%d, %v), want (1, true)", n, ok)
	}
	if got := e.snaps.HookJobs(e.run.ID); got != 1 {
		t.Fatalf("watcher + shell: HookJobs = %d, want 1", got)
	}
	tasks, _ := e.snaps.HookDetails(e.run.ID)
	if list := tasks.([]any); len(list) != 1 || list[0].(map[string]any)["id"] != "sh1" {
		t.Fatalf("watcher + shell: HookDetails = %#v, want only sh1", list)
	}

	e.stop(map[string]any{"background_tasks": []any{normalMonitor}, "session_crons": []any{}})
	if n, ok := e.known(); !ok || n != 1 {
		t.Fatalf("normal monitor: known = (%d, %v), want (1, true)", n, ok)
	}
	if got := e.snaps.HookJobs(e.run.ID); got != 1 {
		t.Fatalf("normal monitor: HookJobs = %d, want 1", got)
	}

	r, ok := Parse(map[string]any{"background_tasks": []any{shellSamePrefix}})
	if !ok || len(r.Tasks) != 1 || r.Tasks[0].ID != "sh2" {
		t.Fatalf("non-monitor with prefix must stay: %+v %v", r, ok)
	}
}
