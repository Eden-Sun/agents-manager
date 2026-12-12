package live

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func newRelayFixtureAt(t *testing.T, screens ...string) (*Relay, *db.CoreStore, *relayHooks, string) {
	t.Helper()
	store, path := testdb.ShadowStore(t, relaySeed)
	steps := make([]readStep, 0, len(screens))
	for _, s := range screens {
		steps = append(steps, readStep{text: s})
	}
	h := &relayHooks{tui: &scriptedTUI{reads: map[string][]readStep{"pane": steps}}}
	return NewRelay(store, h, appstate.NewBackground()), store, h, path
}

func relayUnreadable(t *testing.T, path, table string) func() {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	exec := func(q string) {
		t.Helper()
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec("PRAGMA foreign_keys=OFF")
	exec("ALTER TABLE " + table + " RENAME TO " + table + "_hidden")
	exec("CREATE VIEW " + table + " AS SELECT * FROM no_such_table")
	return func() {
		exec("DROP VIEW " + table)
		exec("ALTER TABLE " + table + "_hidden RENAME TO " + table)
		exec("PRAGMA foreign_keys=ON")
	}
}

func TestAPaneAddressIsNeverTheRecipientRun(t *testing.T) {
	r, _, _ := newRelayFixture(t)
	got, err := r.Resolve(context.Background(), "s", "pane")
	if err != nil || got != nil {
		t.Fatalf("a pane address alone resolved to %+v (err %v)", got, err)
	}
}

func TestAnAnnounceToADeadPaneOpensNoTurnAndSweeps(t *testing.T) {
	r, store, h := newRelayFixture(t, claudeComposer(""))
	h.gone = true
	run, err := fetchRun(context.Background(), store, "r")
	if err != nil || run == nil {
		t.Fatal(err)
	}
	r.OnResolvedAnnounce(context.Background(), "s", "", relayText, run)
	if n := relayScalar(t, store, "SELECT COUNT(*) FROM turns WHERE run_id='r'"); n != "0" {
		t.Fatalf("turns opened for a dead pane: %s", n)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.events) != 1 || h.events[0] != "sweep" {
		t.Fatalf("events = %v, want the dead pane swept", h.events)
	}
}

func TestAWatchNeverRetriesAgainstAPaneThatIsGone(t *testing.T) {
	r, _, h := newRelayFixture(t, claudeComposer(relayText))
	h.gone = true
	w := relayWatchFor("r", "", time.Now())
	if got := r.Step(context.Background(), w, time.Now().Add(2*NudgeAfter)); got != StepDone {
		t.Fatalf("gone pane: step = %v, want done", got)
	}
	if len(h.tui.keys()) != 0 {
		t.Fatalf("a gone pane got keys: %v", h.tui.keys())
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.events) != 1 || h.events[0] != "exited" {
		t.Fatalf("events = %v, want the run marked exited", h.events)
	}
}

func TestAnEnterThatNeverRedrawsThePaneIsNotRetried(t *testing.T) {
	r, _, h := newRelayFixture(t, claudeComposer(relayText))
	ctx := context.Background()
	w := relayWatchFor("r", "", time.Now())
	at := time.Now()
	if got := r.Step(ctx, w, at); got != StepWaiting {
		t.Fatalf("first look: %v", got)
	}
	at = at.Add(NudgeAfter)
	if got := r.Step(ctx, w, at); got != StepNudged {
		t.Fatalf("held past NudgeAfter: %v, want one Enter", got)
	}
	for range 3 {
		at = at.Add(NudgeAfter)
		if got := r.Step(ctx, w, at); got == StepNudged {
			t.Fatal("the composer did not change: no second Enter")
		}
	}
	if keys := h.tui.keys(); len(keys) != 1 {
		t.Fatalf("keys = %v, want exactly one Enter", keys)
	}
}

func TestAChangedComposerAtTheRecheckGetsNoEnter(t *testing.T) {
	r, _, h := newRelayFixture(t, claudeComposer(relayText), claudeComposer(relayText), claudeComposer("別的草稿"))
	ctx := context.Background()
	w := relayWatchFor("r", "", time.Now())
	at := time.Now()
	r.Step(ctx, w, at)
	at = at.Add(NudgeAfter)
	if got := r.Step(ctx, w, at); got == StepNudged {
		t.Fatal("the composer changed between the candidate and the recheck: no Enter")
	}
	if keys := h.tui.keys(); len(keys) != 0 {
		t.Fatalf("keys = %v", keys)
	}
}

func TestATransientRunReadErrorKeepsTheWatchAlive(t *testing.T) {
	r, _, h, path := newRelayFixtureAt(t, claudeComposer(relayText))
	ctx := context.Background()
	w := relayWatchFor("r", "", time.Now())
	t0 := time.Now()
	restore := relayUnreadable(t, path, "runs")
	if got := r.Step(ctx, w, t0); got != StepWaiting {
		t.Fatalf("unreadable run: %v, want waiting", got)
	}
	if len(h.tui.keys()) != 0 {
		t.Fatal("an unknown state must not press keys")
	}
	restore()
	if got := r.Step(ctx, w, t0.Add(NudgeAfter)); got != StepWaiting {
		t.Fatalf("after recovery: %v, want waiting until the composer holds", got)
	}
	if got := r.Step(ctx, w, t0.Add(2*NudgeAfter)); got != StepNudged {
		t.Fatalf("after recovery, held past NudgeAfter: %v, want one Enter", got)
	}
}

func TestATransientBotReadErrorKeepsTheWatchAlive(t *testing.T) {
	r, _, h, path := newRelayFixtureAt(t, claudeComposer(relayText))
	ctx := context.Background()
	w := relayWatchFor("r", "", time.Now())
	t0 := time.Now()
	restore := relayUnreadable(t, path, "bots")
	if got := r.Step(ctx, w, t0); got != StepWaiting {
		t.Fatalf("unreadable bot: %v, want waiting", got)
	}
	if len(h.tui.keys()) != 0 {
		t.Fatal("an unknown state must not press keys")
	}
	restore()
	if got := r.Step(ctx, w, t0.Add(NudgeAfter)); got != StepWaiting {
		t.Fatalf("after recovery: %v, want waiting until the composer holds", got)
	}
	if got := r.Step(ctx, w, t0.Add(2*NudgeAfter)); got != StepNudged {
		t.Fatalf("after recovery, held past NudgeAfter: %v, want one Enter", got)
	}
	if keys := h.tui.keys(); len(keys) != 1 {
		t.Fatalf("keys = %v, want exactly one Enter", keys)
	}
}

func TestATransientInFlightTurnReadErrorKeepsTheWatchAlive(t *testing.T) {
	r, store, h, path := newRelayFixtureAt(t, claudeComposer(relayText))
	ctx := context.Background()
	turn := openRelayTurn(t, r, store, "s", relayText)
	w := &Watch{RunID: "r", BotID: "b", Text: relayText, TurnID: turn, Started: time.Now(), MayFail: true}
	t0 := time.Now()
	restore := relayUnreadable(t, path, "turns")
	if got := r.Step(ctx, w, t0); got != StepWaiting {
		t.Fatalf("unreadable in-flight turn: %v, want waiting", got)
	}
	if len(h.tui.keys()) != 0 {
		t.Fatal("an unknown state must not press keys")
	}
	restore()
	if got := r.Step(ctx, w, t0.Add(NudgeAfter)); got != StepWaiting {
		t.Fatalf("after recovery: %v, want waiting until the composer holds", got)
	}
	if got := r.Step(ctx, w, t0.Add(2*NudgeAfter)); got != StepNudged {
		t.Fatalf("after recovery, held past NudgeAfter: %v, want one Enter", got)
	}
	if keys := h.tui.keys(); len(keys) != 1 {
		t.Fatalf("keys = %v, want exactly one Enter", keys)
	}
}
