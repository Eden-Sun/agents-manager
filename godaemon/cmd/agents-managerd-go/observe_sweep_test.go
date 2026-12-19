package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestSweepReadFailureRetainsStateWithoutReadingPanes(t *testing.T) {
	c := sweepCore(t, "")
	ctx := testCtx(t)
	now := time.Now()
	c.bgCounts.Record("r1", 3)
	c.lcObs.compacting.Begin("r1", now)
	c.lcTurn.ledger.OnStatuslineReceived("r1", "2026-10-04T11:05:00.000Z")
	reads := &argReads{}
	c.rt.RunPaneReader = reads
	if err := c.conn.Close(); err != nil {
		t.Fatal(err)
	}
	c.events.runtime.updates.Round(ctx)
	n, known := c.bgCounts.Known("r1")
	_, compacting := c.lcObs.compacting.SinceAt("r1", now)
	if n != 3 || !known || !compacting || c.lcTurn.ledger.StatuslineReceivedAt("r1") == nil || len(reads.got) != 0 {
		t.Fatalf("failed listing: jobs=%d/%v compacting=%v cache=%v reads=%v", n, known, compacting, c.lcTurn.ledger.StatuslineReceivedAt("r1"), reads.got)
	}
}

func TestSweepRetainsOnlyLiveBotInterruptHolds(t *testing.T) {
	c := sweepCore(t, "")
	ctx := testCtx(t)
	for _, id := range []string{"b1", "old-bot"} {
		c.lcRun.stop.NoteUserInterruptOf(ctx, db.Bot{ID: id, Kind: "codex"}, db.Run{BotID: id}, nil)
		if _, held := c.lcRun.stop.HoldOf(id); !held {
			t.Fatalf("fixture failed to establish an interrupt hold for %s", id)
		}
	}
	c.events.runtime.updates.Round(ctx)
	_, active := c.lcRun.stop.HoldOf("b1")
	_, gone := c.lcRun.stop.HoldOf("old-bot")
	if !active || gone {
		t.Fatalf("interrupt holds: live=%v missing=%v", active, gone)
	}
}

func TestWiredStatuslineOnlyWritesTheOwningRunsRuntimeModel(t *testing.T) {
	w := l12Core(t, `
UPDATE bots SET model='opus' WHERE id='b';
UPDATE runs SET native_session_id='old-session', state='stopped', runtime_model='claude-opus-4-8' WHERE id='r';
INSERT INTO runs (id,bot_id,state,agent_status,pane_id,herdr_session,native_session_id,started_at,runtime_model)
VALUES ('new-run','b','running','idle','%2','default','new-session','2026-12-12T01:00:00.000Z','claude-opus-4-8');
`)
	ctx := testCtx(t)
	models := func() []string {
		return l12Rows(t, w.core, "SELECT runtime_model FROM runs ORDER BY started_at")
	}
	submit := func(run, session string) {
		t.Helper()
		err := w.events.in.HookProcessor.ProcessFor(ctx, hookrecv.HookBody{
			BotID: "b", Provider: "claude", RunID: &run,
			Payload: map[string]any{"hook_event_name": "StatusLine", "session_id": session, "model": map[string]any{"id": "claude-sonnet-5-5"}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	before := activeRun(t, w.core, "new-run")
	submit("r", "old-session")
	if got := activeRun(t, w.core, "new-run"); !reflect.DeepEqual(got, before) {
		t.Fatalf("stale statusline changed the current run: model=%v status=%v", got.RuntimeModel, got.StatusJSON)
	}
	l12Want(t, "runtime models after stale statusline", models(), "claude-opus-4-8", "claude-opus-4-8")
	submit("new-run", "new-session")
	l12Want(t, "runtime models after current statusline", models(), "claude-opus-4-8", "claude-sonnet-5-5")
	l12Want(t, "configured model", l12Rows(t, w.core, "SELECT model FROM bots WHERE id='b'"), "opus")
}

func TestWiredBackgroundJobConsumersUseHookEvidenceAndFallBackAfterRestart(t *testing.T) {
	const positive = "❯ \n  ⏵⏵ bypass permissions on · 2 background tasks · ← for agents"
	for _, tc := range []struct {
		name, screen string
		hook, want   uint32
	}{
		{"positive hook with clear screen", "", 1, 1},
		{"empty hook with busy screen", positive, 0, 0},
		{"busy screen with no hook snapshot", positive, 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := l12Core(t, "")
			c := w.core
			ctx := testCtx(t)
			run := activeRun(t, c, "r")
			tasks := []any{}
			if tc.hook == 1 {
				tasks = append(tasks, map[string]any{"id": "fixture-task", "type": "agent", "status": "running"})
			}
			c.lcObs.background.OnStop(ctx, run, map[string]any{"background_tasks": tasks})
			if tc.name == "busy screen with no hook snapshot" {
				w = l12Restart(t, w)
				c = w.core
				run = activeRun(t, c, "r")
			}
			reads := &argReads{text: tc.screen}
			c.rt.RunPaneReader = reads
			c.events.in.ObserveRunScreen(ctx, run, "claude", tc.screen)
			if n, known := c.bgCounts.Known("r"); !known || n != tc.want {
				t.Errorf("sweep jobs=%d/%v, want %d", n, known, tc.want)
			}
			if n, known := c.lcRun.peers.ReadBackgroundJobs(ctx, run, "claude"); !known || n != tc.want {
				t.Errorf("run jobs=%d/%v, want %d", n, known, tc.want)
			}
			if n, known := c.sup.w.Account.BackgroundJobsKnown("r"); !known || n != tc.want {
				t.Errorf("supervisor jobs=%d/%v, want %d", n, known, tc.want)
			}
			if n, known := c.api.relay.deps.Background.Known("r"); !known || n != int(tc.want) {
				t.Errorf("relay jobs=%d/%v, want %d", n, known, tc.want)
			}
		})
	}
}

const codexSweepChanged = "  gpt-5.6-luna max · /fixture · Context 43% used · 5h 12% left\n"
const codexSweepUnchanged = "  gpt-5.6-luna high · /fixture · Context 43% used · 5h 12% left\n"

func TestCodexSweepRuntimeRequiresChangedHintCurrentRunAndReadablePane(t *testing.T) {
	for _, tc := range []struct {
		name, hint, want string
		stale, readError bool
		reads            int
	}{
		{"changed", codexSweepChanged, "max", false, false, 1},
		{"unchanged", codexSweepUnchanged, "high", false, false, 0},
		{"stale", codexSweepChanged, "high", true, false, 0},
		{"unreadable", codexSweepChanged, "high", false, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := shadowCore(t, nil)
			seedRunningBot(t, c)
			apibotExec(t, c, "UPDATE bots SET kind='codex', managed_by='child' WHERE id='b1'")
			apibotExec(t, c, "UPDATE runs SET native_session_id='fixture-session', runtime_model='gpt-5.6-luna',runtime_effort='high',runtime_fast=0 WHERE id='r1'")
			run := activeRun(t, c, "r1")
			if tc.stale {
				apibotExec(t, c, "UPDATE runs SET state='stopped' WHERE id='r1'")
				apibotExec(t, c, "INSERT INTO runs (id,bot_id,state,agent_status,pane_id,herdr_session,started_at,runtime_model,runtime_effort,runtime_fast) VALUES ('r2','b1','running','idle','new-pane','am','later','gpt-5.6-luna','high',0)")
			}
			reads := &argReads{text: codexSweepChanged}
			if tc.readError {
				reads.err = errors.New("fixture pane unavailable")
			}
			c.rt.RunPaneReader = reads
			c.events.in.ObserveRunScreen(testCtx(t), run, "codex", tc.hint)
			want := []string{tc.want}
			if tc.stale {
				want = append(want, "high")
			}
			l12Want(t, "runtime effort", l12Rows(t, c, "SELECT runtime_effort FROM runs ORDER BY id"), want...)
			if len(reads.got) != tc.reads || tc.reads == 1 && reads.got[0] != "b1/am/p1/visible/60" {
				t.Fatalf("visible reads=%v, want %d", reads.got, tc.reads)
			}
		})
	}
}

type observeSweepRollout struct {
	ports.TranscriptAccess
	path     string
	sessions []ports.SessionID
}

func (r *observeSweepRollout) LocalCodexRolloutPath(_ context.Context, bot ports.BotID, session ports.SessionID) (string, bool, error) {
	r.sessions = append(r.sessions, session)
	return r.path, bot == "b" && session == "fixture-session", nil
}

func TestCodexSweepUsesTheLiveSessionForPromptCacheAfterSessionIsMissing(t *testing.T) {
	w := l12Core(t, "UPDATE bots SET kind='codex' WHERE id='b';")
	w.pane.SetAgent(ports.HerdrAgentInfo{Name: "%1", PaneID: "%1", Kind: "codex", AgentSession: &ports.HerdrAgentSession{Value: "fixture-session"}})
	path := filepath.Join(w.shadowRoot, "rollout-fixture-session.jsonl")
	line := `{"timestamp":"2026-12-12T00:00:03.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":30000,"cached_input_tokens":25000,"output_tokens":400},"last_token_usage":{"input_tokens":30000,"cached_input_tokens":25000,"output_tokens":400},"model_context_window":100000}}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	rollout := &observeSweepRollout{path: path}
	w.rt.Transcripts = rollout
	run := activeRun(t, w.core, "r")
	w.events.in.ObserveRunScreen(testCtx(t), run, "codex", "")
	if pct, ok := w.lcTurn.ledger.PromptCache().CodexContextPct("r"); !ok || pct != 30 ||
		!reflect.DeepEqual(rollout.sessions, []ports.SessionID{"fixture-session"}) {
		t.Fatalf("cache=%v/%v rollout sessions=%v", pct, ok, rollout.sessions)
	}
}

func TestWiredCodexIdleBindBacksOffAndResetsWhenATurnStartsOrWorkingObserved(t *testing.T) {
	w := l12Core(t, "UPDATE bots SET kind='codex' WHERE id='b'; UPDATE runs SET adopted=1, terminal_id='term-1', native_session_id=NULL WHERE id='r';")
	term := "term-1"
	w.pane.SetAgent(ports.HerdrAgentInfo{Name: "%1", PaneID: "%1", Kind: "codex", Status: "idle", TerminalID: &term})
	gets := 0
	w.pane.onAgent = func() { gets++ }
	ctx := testCtx(t)

	bind := func() (db.Run, bool) {
		return (pollFallback{w.core}).BindIdleCodexSession(ctx, activeRun(t, w.core, "r"))
	}

	if _, ok := bind(); ok || gets != 1 {
		t.Fatalf("initial bind: ok=%v gets=%d", ok, gets)
	}
	w.clock.pass(30 * time.Second)
	if _, ok := bind(); ok || gets != 2 {
		t.Fatalf("at 30s: ok=%v gets=%d", ok, gets)
	}
	w.clock.pass(30 * time.Second)
	if _, ok := bind(); ok || gets != 2 {
		t.Fatalf("at +30s (inside 1m backoff): ok=%v gets=%d", ok, gets)
	}

	w.events.in.Observers.ObserveAgentStatus("r", "working")
	kind := "id"
	w.pane.SetAgent(ports.HerdrAgentInfo{Name: "%1", PaneID: "%1", Kind: "codex", Status: "working", TerminalID: &term, AgentSession: &ports.HerdrAgentSession{Kind: &kind, Value: "session-after-working"}})
	bound, ok := bind()
	if !ok || bound.NativeSessionID == nil || *bound.NativeSessionID != "session-after-working" || gets != 3 {
		t.Fatalf("after working reset: ok=%v native=%v gets=%d", ok, bound.NativeSessionID, gets)
	}
}

type sweepStyledReader struct {
	ports.StyledRunPaneReader
	calls  []string
	screen string
}

func (r *sweepStyledReader) ReadStyledRunPane(_ context.Context, bot ports.BotID, session *ports.SessionID, pane string, source ports.PaneReadSource, lines uint32) (*string, error) {
	sess := ""
	if session != nil {
		sess = *session
	}
	r.calls = append(r.calls, fmt.Sprintf("%s/%s/%s/%s/%d", bot, sess, pane, source, lines))
	return &r.screen, nil
}

func TestClaudeSweepReadsStyledOnceOnlyForANonemptyComposer(t *testing.T) {
	c := shadowCore(t, nil)
	seedRunningBot(t, c)
	ctx := testCtx(t)
	run := activeRun(t, c, "r1")
	rule := strings.Repeat("─", 40)
	line := "review the fixture"
	reader := &sweepStyledReader{screen: rule + "\n\x1b[38;5;8m❯\x1b[0m \x1b[2m" + line + "\x1b[0m\n" + rule + "\n  fixture | pt\n"}
	c.rt.StyledPaneReader = reader
	c.events.in.ObserveRunScreen(ctx, run, "claude", rule+"\n❯ \n"+rule+"\n  fixture | pt\n")
	l12Want(t, "empty composer reads", reader.calls)
	c.events.in.ObserveRunScreen(ctx, run, "claude", rule+"\n❯ "+line+"\n"+rule+"\n  fixture | pt\n")
	l12Want(t, "nonempty composer reads", reader.calls, "b1/am/p1/visible/80")
	if got, ok := c.api.suggest.store.Of("r1"); !ok || got != line {
		t.Fatalf("suggestion=%q/%v", got, ok)
	}
}
