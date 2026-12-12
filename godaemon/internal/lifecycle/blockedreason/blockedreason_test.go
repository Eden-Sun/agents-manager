package blockedreason

import (
	"context"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const fixtureDir = "../../../../crates/am-lifecycle/src/lifecycle/fixtures/"

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(fixtureDir + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type fakeAsync struct {
	reasons  map[string]string
	forgot   []string
	retained [][]string
}

func (a *fakeAsync) SetReason(runID string, text *string) bool {
	if text == nil {
		delete(a.reasons, runID)
		return true
	}
	a.reasons[runID] = *text
	return true
}

func (a *fakeAsync) Reason(runID string) (string, bool) {
	text, ok := a.reasons[runID]
	return text, ok
}

func (a *fakeAsync) Forget(runID string) {
	delete(a.reasons, runID)
	a.forgot = append(a.forgot, runID)
}

func (a *fakeAsync) RetainRuns(active []string) {
	for id := range a.reasons {
		if !slices.Contains(active, id) {
			delete(a.reasons, id)
		}
	}
	a.retained = append(a.retained, active)
}

type world struct {
	kind      string
	screen    string
	readOK    bool
	migration *Reason
	rmOpen    bool
	agyLabel  *string
	agyTool   bool
	paused    bool
	async     *fakeAsync
	emitted   []string
	readCalls int
}

func newWorld() *world {
	return &world{kind: "claude", readOK: true, async: &fakeAsync{reasons: map[string]string{}}}
}

func (w *world) tracker(t *testing.T) *Tracker {
	t.Helper()
	tr, err := New(Deps{
		BotKind: func(context.Context, string) (string, bool) { return w.kind, true },
		ReadPane: func(context.Context, db.Run) (string, bool) {
			w.readCalls++
			return w.screen, w.readOK
		},
		EmitBotStatus: func(_ context.Context, botID string) { w.emitted = append(w.emitted, botID) },
	}, Sources{
		CodexMigrationDialog: func(string) (Reason, bool) {
			if w.migration == nil {
				return Reason{}, false
			}
			return *w.migration, true
		},
		DangerousRmOpen:     func(string) bool { return w.rmOpen },
		AgyLabel:            func(string) *string { return w.agyLabel },
		AgyToolConfirmation: func(string) bool { return w.agyTool },
		SessionPausedForced: func(string) bool { return w.paused },
		CodexAsync:          w.async,
	})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func run(id string, pane *string) db.Run {
	return db.Run{ID: id, BotID: "bot-" + id, PaneID: pane}
}

func strp(s string) *string { return &s }

func TestEachKindOfBlockHasItsOwnCodeAndText(t *testing.T) {
	label := "agy 等待權限"
	for _, tc := range []struct {
		name string
		set  func(*world)
		code string
		text string
	}{
		{"dangerous rm", func(w *world) { w.rmOpen = true }, "dangerous_rm", "claude 防誤刪（Dangerous rm）確認框等待回答"},
		{"agy dialog label", func(w *world) { w.agyLabel = &label }, "agy_dialog", label},
		{"agy tool confirmation", func(w *world) { w.agyTool = true }, "agy_dialog", "agy 等待工具權限確認：到「終端」分頁回答"},
		{"session paused", func(w *world) { w.paused = true }, "session_paused", "claude Session paused 選單等待選擇"},
		{"codex migration", func(w *world) {
			w.migration = &Reason{Code: "codex_migration", Text: "codex 模型升級提示等待選擇"}
		}, "codex_migration", "codex 模型升級提示等待選擇"},
		{"codex async question", func(w *world) { w.async.reasons["r"] = "選一個方案？" }, "codex_async_question", "選一個方案？"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld()
			tc.set(w)
			got, ok := w.tracker(t).Of("r")
			if !ok || got.Code != tc.code || got.Text != tc.text {
				t.Fatalf("got %+v ok=%v, want code %q text %q", got, ok, tc.code, tc.text)
			}
		})
	}
}

func TestAClaudePermissionMenuNamesItsToolAndNothingIsPressed(t *testing.T) {
	w := newWorld()
	w.screen = fixture(t, "claude-2.1.287-bash-permission.txt")
	tr := w.tracker(t)
	tr.Observe(context.Background(), run("r", strp("p1")))
	got, ok := tr.Of("r")
	if !ok || got.Code != "permission_prompt" || got.Text != "等待權限確認：Bash" {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
	if !reflect.DeepEqual(w.emitted, []string{"bot-r"}) {
		t.Fatalf("emitted=%v", w.emitted)
	}
	if !reflect.DeepEqual(tr.JSON("r"), map[string]any{"code": "permission_prompt", "text": "等待權限確認：Bash"}) {
		t.Fatalf("json=%v", tr.JSON("r"))
	}
}

func TestTheReasonFollowsTheScreenAndEmitsOnlyWhenItChanges(t *testing.T) {
	w := newWorld()
	tr := w.tracker(t)
	r := run("r", strp("p1"))
	w.screen = fixture(t, "claude-2.1.287-bash-permission.txt")
	tr.Observe(context.Background(), r)
	tr.Observe(context.Background(), r)
	if len(w.emitted) != 1 {
		t.Fatalf("same screen emitted %d times, want 1", len(w.emitted))
	}
	w.screen = fixture(t, "claude-2.1.287-fetch-permission.txt")
	tr.Observe(context.Background(), r)
	if got, _ := tr.Of("r"); got.Text != "等待權限確認：Fetch" || len(w.emitted) != 2 {
		t.Fatalf("after fetch: %+v emitted=%d", got, len(w.emitted))
	}
	w.async.reasons["r"] = "q"
	w.screen = "────────────\n❯\n────────────\n"
	tr.Observe(context.Background(), r)
	if _, ok := tr.Of("r"); ok || len(w.emitted) != 3 {
		t.Fatalf("after the menu closed: ok=%v emitted=%d", ok, len(w.emitted))
	}
	if _, ok := w.async.reasons["r"]; ok {
		t.Fatal("a closed menu on a claude pane also drops the run's codex question, as Rust forget does")
	}
	if tr.JSON("r") != nil {
		t.Fatalf("json=%v, want nil", tr.JSON("r"))
	}
}

func TestOnlyClaudeRunsWithAPaneAreObserved(t *testing.T) {
	w := newWorld()
	w.screen = fixture(t, "claude-2.1.287-bash-permission.txt")
	tr := w.tracker(t)
	w.kind = "codex"
	tr.Observe(context.Background(), run("c", strp("p1")))
	w.kind = "claude"
	tr.Observe(context.Background(), run("n", nil))
	tr.Observe(context.Background(), run("b", strp("   ")))
	if w.readCalls != 0 || len(w.emitted) != 0 {
		t.Fatalf("reads=%d emitted=%v", w.readCalls, w.emitted)
	}
	for _, id := range []string{"c", "n", "b"} {
		if _, ok := tr.Of(id); ok {
			t.Fatalf("%s got a reason", id)
		}
	}
}

func TestAFailedReadKeepsTheLastObservation(t *testing.T) {
	w := newWorld()
	w.screen = fixture(t, "claude-2.1.287-bash-permission.txt")
	tr := w.tracker(t)
	r := run("r", strp("p1"))
	tr.Observe(context.Background(), r)
	w.readOK, w.screen = false, "────────────\n❯\n────────────\n"
	tr.Observe(context.Background(), r)
	if got, ok := tr.Of("r"); !ok || got.Text != "等待權限確認：Bash" || len(w.emitted) != 1 {
		t.Fatalf("got %+v ok=%v emitted=%d", got, ok, len(w.emitted))
	}
}

func TestTheTopmostOpenBlockWins(t *testing.T) {
	w := newWorld()
	w.migration = &Reason{Code: "codex_migration", Text: "m"}
	w.rmOpen = true
	label := "agy label"
	w.agyLabel = &label
	w.agyTool = true
	w.paused = true
	w.screen = fixture(t, "claude-2.1.287-bash-permission.txt")
	w.async.reasons["r"] = "q"
	tr := w.tracker(t)
	tr.Observe(context.Background(), run("r", strp("p1")))
	for _, want := range []string{"codex_migration", "dangerous_rm", "agy_dialog", "agy_dialog", "session_paused", "permission_prompt", "codex_async_question"} {
		got, ok := tr.Of("r")
		if !ok || got.Code != want {
			t.Fatalf("got %+v ok=%v, want %s", got, ok, want)
		}
		switch want {
		case "codex_migration":
			w.migration = nil
		case "dangerous_rm":
			w.rmOpen = false
		case "agy_dialog":
			if w.agyLabel != nil {
				w.agyLabel = nil
			} else {
				w.agyTool = false
			}
		case "session_paused":
			w.paused = false
		case "permission_prompt":
			w.screen = ""
			tr.Observe(context.Background(), run("r", strp("p1")))
			w.async.reasons["r"] = "q"
		case "codex_async_question":
			delete(w.async.reasons, "r")
		}
	}
	if _, ok := tr.Of("r"); ok {
		t.Fatal("every block is gone but a reason is still reported")
	}
}

func TestForgetClearsThePermissionAndTheCodexQuestionOfOneRun(t *testing.T) {
	w := newWorld()
	w.screen = fixture(t, "claude-2.1.287-bash-permission.txt")
	w.async.reasons["r"] = "q"
	w.async.reasons["other"] = "keep"
	tr := w.tracker(t)
	tr.Observe(context.Background(), run("r", strp("p1")))
	tr.Forget("r")
	if _, ok := tr.Of("r"); ok {
		t.Fatal("forgotten run still has a reason")
	}
	if !slices.Equal(w.async.forgot, []string{"r"}) {
		t.Fatalf("codex forgot=%v", w.async.forgot)
	}
	if got, ok := tr.Of("other"); !ok || got.Text != "keep" {
		t.Fatalf("another run lost its reason: %+v %v", got, ok)
	}
}

func TestRunEndDropsEveryEpisodeOfTheRunsThatEnded(t *testing.T) {
	w := newWorld()
	w.screen = fixture(t, "claude-2.1.287-bash-permission.txt")
	w.async.reasons["live"] = "q-live"
	w.async.reasons["ended"] = "q-ended"
	tr := w.tracker(t)
	tr.Observe(context.Background(), run("live", strp("p1")))
	tr.Observe(context.Background(), run("ended", strp("p2")))
	tr.RetainRuns([]string{"live"})
	if got, ok := tr.Of("live"); !ok || got.Code != "permission_prompt" {
		t.Fatalf("live run lost its reason: %+v %v", got, ok)
	}
	if _, ok := tr.Of("ended"); ok {
		t.Fatal("ended run kept a reason")
	}
	if !reflect.DeepEqual(w.async.retained, [][]string{{"live"}}) {
		t.Fatalf("codex retained=%v", w.async.retained)
	}
}
