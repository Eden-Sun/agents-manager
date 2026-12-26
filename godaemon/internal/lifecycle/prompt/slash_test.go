package prompt

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const switchModelDialog = "Switch model?\nYour next response will be slower\n❯ 1. Yes, switch to Claude Opus 5.5\n  2. No, go back\n"
const settledComposer = "Claude Code\n❯\n"

type slashFakes struct {
	t        *testing.T
	store    *db.CoreStore
	memo     []string
	emitted  []db.Message
	turns    []string
	inserted []messages.NewMessage
	statuses []string
	progress []string
	api      []string
	apiErr   error
	unlisted bool
	held     *ports.WindowHeld
	owes     bool
	closed   []string
	codex    func(fields []string) (live.CodexRuntime, error)
}

func (f *slashFakes) PortMode() ports.Mode { return ports.ModeReplay }
func (f *slashFakes) RememberPaneTyped(run ports.RunID) {
	f.memo = append(f.memo, string(run))
}
func (f *slashFakes) ExecutionTarget(_ context.Context, _ Client, run db.Run, _ db.Bot) (string, error) {
	return str(run.PaneID), nil
}
func (f *slashFakes) EmitMessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	f.emitted = append(f.emitted, m)
}
func (f *slashFakes) EmitTurn(_ context.Context, turn ports.TurnID) {
	f.turns = append(f.turns, string(turn))
}
func (f *slashFakes) Insert(ctx context.Context, m messages.NewMessage) (db.Message, error) {
	f.inserted = append(f.inserted, m)
	return db.Message{}, nil
}
func (f *slashFakes) Apply(context.Context, Client, string, live.Settings, *bool, []string, string, string) (live.CodexRuntime, error) {
	return f.codex(nil)
}
func (f *slashFakes) ApplyFastDuringTurn(context.Context, Client, string, live.Settings, *bool) (live.CodexRuntime, error) {
	return f.codex([]string{"fast"})
}
func (f *slashFakes) InterruptForApply(context.Context, Client, string) error { return nil }
func (f *slashFakes) SendResume(context.Context, Client, string) error        { return nil }
func (f *slashFakes) ModelDefaultEffort(context.Context, db.Bot, *string) string {
	return ""
}
func (f *slashFakes) RunningVersion(db.Run) string                 { return "" }
func (f *slashFakes) RetryOnce(context.Context, ports.RunID) error { return nil }
func (f *slashFakes) PersistAndCommit(ctx context.Context, d RuntimeDebt) (string, bool) {
	err := f.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET runtime_model=?, runtime_effort=?, runtime_fast=? WHERE id=?", d.RuntimeModel, d.RuntimeEffort, d.RuntimeFast, d.RunID)
		return err
	})
	if err != nil {
		return err.Error(), false
	}
	return "", true
}
func (f *slashFakes) LaunchRev(bot db.Bot) string { return "rev" }
func (f *slashFakes) EmitBotStatus(_ context.Context, bot ports.BotID) {
	f.statuses = append(f.statuses, string(bot))
}
func (f *slashFakes) Owes(ports.BotID, ports.TurnID) bool { return f.owes }
func (f *slashFakes) CloseTurn(_ context.Context, _ ports.BotID, _ ports.RunID, turn ports.TurnID, note string) error {
	f.closed = append(f.closed, string(turn))
	return nil
}
func (f *slashFakes) WindowHeld(context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	return f.held, nil, nil
}
func (f *slashFakes) ModelUnlisted(context.Context, db.Bot, string, string) bool { return f.unlisted }
func (f *slashFakes) BlockingDialog(string) (string, bool)                       { return "", false }
func (f *slashFakes) IsBusy(string) bool                                         { return false }
func (f *slashFakes) APINativePrompt(_ context.Context, _ ports.BotID, text, _ string) error {
	f.api = append(f.api, text)
	return f.apiErr
}
func (f *slashFakes) ArmProgress(_ context.Context, _ ports.RunID, _ ports.BotID, turn ports.TurnID) {
	f.progress = append(f.progress, string(turn))
}

type slashEnv struct {
	store  *db.CoreStore
	clock  *autoClock
	client *fakeClient
	runs   *fakeRuns
	f      *slashFakes
	s      *Slash
}

func newSlashEnv(t *testing.T, kind, screenText string, extraSeed ...string) *slashEnv {
	t.Helper()
	store := newStore(t, "UPDATE bots SET kind='"+kind+"' WHERE id='b';"+
		"INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','b','running','idle','pane','test','2026-01-01T00:00:00.000Z');"+strings.Join(extraSeed, ""))
	clock := &autoClock{}
	client := &fakeClient{fence: ports.HostFence{HostID: "local"}, screen: screenText}
	runs := &fakeRuns{client: client}
	f := &slashFakes{t: t, store: store}
	s, err := NewSlash(SlashDeps{Store: store, Locks: appstate.NewBotLocks(), Clock: clock, Runs: runs, Targets: f, Memo: f, Messages: f,
		Codex: f, Debt: f, Status: f, Interrupt: f, Maintenance: f, Agy: f, API: f, Progress: f, Windows: NewLiveApplyWindows(clock), Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	return &slashEnv{store: store, clock: clock, client: client, runs: runs, f: f, s: s}
}

func (e *slashEnv) keys() []string {
	e.client.mu.Lock()
	defer e.client.mu.Unlock()
	var out []string
	for _, k := range e.client.keys {
		out = append(out, strings.Join(k, "+"))
	}
	return out
}

func conflictReason(t *testing.T, err error) string {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		t.Fatalf("want conflict, got %v", err)
	}
	r, _ := lc.Body["reason"].(string)
	return r
}

func TestGrokModelReadbackUsesTheWrappedComposerNotAQuotedFooter(t *testing.T) {
	t.Parallel()
	screen := "  ╰────────────── Grok 4.6 (low) · always-approve ─╯\n\n  ╭────────────────────────────────────────────────╮\n  │ ❯                                              │\n  ╰────────────── Grok\n  4.7 (high) · always-approve ─╯\n"
	m, ok := grokModelFromScreen(screen)
	eq(t, ok && m == "grok-4.7", true, m)
}

const effortMaxSettled = idleScreen

func TestASlashCountsAsSettledOnlyOnTwoIdenticalEmptyComposerReads(t *testing.T) {
	t.Parallel()
	eq(t, ComposerSettled("claude", nil, effortMaxSettled), false)
	s := effortMaxSettled
	eq(t, ComposerSettled("claude", &s, effortMaxSettled), true)
	earlier := strings.Replace(effortMaxSettled, "615330 tokens", "615201 tokens", 1)
	eq(t, ComposerSettled("claude", &earlier, effortMaxSettled), false)
	typing := strings.Replace(effortMaxSettled, "\n❯\n", "\n❯ /effort max\n", 1)
	eq(t, ComposerSettled("claude", &typing, typing), false)
}

func TestGrokEffortAndModel(t *testing.T) {
	t.Parallel()
	high, blank := "high", "  "
	_, ok := LiveSlashCommand("grok", "effort", "HIGH", nil)
	eq(t, ok, false, "/effort 會把 default_reasoning_effort 寫進 GROK_HOME")
	l, _ := LiveSlashCommand("grok", "model", "grok-4.6", &high)
	eq(t, l, "/model grok-4.6 high")
	l, _ = LiveSlashCommand("grok", "model", "grok-4.5", nil)
	eq(t, l, "/model grok-4.5")
	l, _ = LiveSlashCommand("grok", "model", "grok-4.5", &blank)
	eq(t, l, "/model grok-4.5")
}

func TestClaudeModelAndEffort(t *testing.T) {
	t.Parallel()
	high := "high"
	l, _ := LiveSlashCommand("claude", "model", "opus", &high)
	eq(t, l, "/model opus")
	l, _ = LiveSlashCommand("claude", "effort", "MAX", nil)
	eq(t, l, "/effort max")
	l, _ = LiveSlashCommand("agy", "model", "gemini-3.8-flash-high", nil)
	eq(t, l, "/model gemini-3.8-flash-high")
	l, _ = LiveSlashCommand("agy", "effort", "LOW", nil)
	eq(t, l, "/effort low")
	_, ok := LiveSlashCommand("codex", "model", "gpt-5.5", nil)
	eq(t, ok, false)
	_, ok = LiveSlashCommand("codex", "effort", "high", nil)
	eq(t, ok, false)
}

func TestAgyScreenReadbackHandlesStandardAndOrchestratorFooters(t *testing.T) {
	t.Parallel()
	rule := "───────────────────────────────────────────────────────────────"
	flash := "> /model\n  ⎿  Model set to Gemini 3.8 Flash (High)\n" + rule + "\n>\n" + rule + "\n? for shortcuts      Gemini 3.8 Flash · high\n"
	eq(t, agyModelMatchesScreen(flash, "gemini-3.8-flash-high"), true)
	eq(t, agyModelMatchesScreen(flash, "gemini-3.8-flash-low"), false)
	m, ok := agyEffortMatchesScreen(flash, "high")
	eq(t, ok && m == "gemini-3.8-flash-high", true)
	_, ok = agyEffortMatchesScreen(flash, "low")
	eq(t, ok, false)
	orch := "> /model\n  ⎿  Model set to Orchestrator (Argon)\n" + rule + "\n>\n" + rule + "\n  auto · Orchestrator · Gemini 4 Neon · xhigh\n"
	eq(t, agyModelMatchesScreen(orch, "gemini-pro-orchestrator-g1-pro"), true)
	eq(t, agyModelMatchesScreen(orch, "gemini-pro-orchestrator-neon"), false)
	eq(t, agyModelMatchesScreen(orch, "gemini-4-neon-xhigh"), false)
	_, ok = agyEffortMatchesScreen(orch, "xhigh")
	eq(t, ok, false)
	invalid := "> /model\n  ⎿  Invalid model \"gemini-pro-orchestrator-bogus\" (available: gemini-3.8-flash-high)\n" + rule + "\n>\n" + rule + "\n  auto · Orchestrator · Gemini 4 Neon · xhigh\n"
	eq(t, agyModelMatchesScreen(invalid, "gemini-pro-orchestrator-neon"), false)
}

func TestCompactIsOfferedForClaudeCodexAndAgy(t *testing.T) {
	t.Parallel()
	for kind, want := range map[string]bool{"claude": true, "codex": true, "agy": true, "claude-api": true, "openai-api": false, "grok": false} {
		_, ok := CompactSlashCommand(kind)
		eq(t, ok, want, kind)
	}
}

func gateRun(state, status string, pane *string) db.Run {
	return db.Run{ID: "r1", BotID: "b1", State: state, AgentStatus: status, PaneID: pane}
}

func TestOnlyClaudeAndGrokCanLogInFromTheTUI(t *testing.T) {
	t.Parallel()
	for kind, want := range map[string]bool{"claude": true, "grok": true, "codex": false, "": false, "Claude": false} {
		_, ok := LoginSlashCommand(kind)
		eq(t, ok, want, kind)
	}
}

func TestAnIdleRunningPaneIsTypeable(t *testing.T) {
	t.Parallel()
	p := "w1:p1"
	got, why := SlashGate(gateRun("running", "idle", &p), false)
	eq(t, why == SlashOK && got == p, true)
	got, why = SlashGate(gateRun("running", "unknown", &p), false)
	eq(t, why == SlashOK && got == p, true)
}

func TestEachReasonIsReportedSeparately(t *testing.T) {
	t.Parallel()
	p, blank := "w1:p1", "  "
	for _, c := range []struct {
		run    db.Run
		flight bool
		want   SlashBlocked
	}{
		{gateRun("stopped", "idle", &p), false, SlashNotRunning},
		{gateRun("exited", "idle", &p), false, SlashNotRunning},
		{gateRun("running", "working", &p), false, SlashAgentBusy},
		{gateRun("running", "blocked", &p), false, SlashAgentBusy},
		{gateRun("running", "idle", &p), true, SlashTurnInFlight},
		{gateRun("running", "idle", nil), false, SlashNoPane},
		{gateRun("running", "idle", &blank), false, SlashNoPane},
	} {
		_, why := SlashGate(c.run, c.flight)
		eq(t, why, c.want)
	}
}

func TestOnlyACodexFastOnlyChangeGoesInDuringATurn(t *testing.T) {
	t.Parallel()
	p := "w1:p1"
	working := gateRun("running", "working", &p)
	check := func(run db.Run, flight bool, kind string, fields []string, wantPane string, wantDuring bool, wantWhy SlashBlocked) {
		t.Helper()
		pane, during, why := LiveGate(run, flight, kind, fields)
		eq(t, pane == wantPane && during == wantDuring && why == wantWhy, true, kind, fields)
	}
	check(working, true, "codex", []string{"fast"}, p, true, SlashOK)
	check(gateRun("running", "idle", &p), true, "codex", []string{"fast"}, p, true, SlashOK)
	check(gateRun("running", "idle", &p), false, "codex", []string{"fast"}, p, false, SlashOK)
	check(working, true, "codex", []string{"model", "fast"}, "", false, SlashAgentBusy)
	check(working, true, "codex", []string{"effort"}, "", false, SlashAgentBusy)
	check(working, true, "claude", []string{"fast"}, "", false, SlashAgentBusy)
	check(working, true, "grok", []string{"effort"}, "", false, SlashAgentBusy)
	check(gateRun("running", "blocked", &p), false, "codex", []string{"fast"}, "", false, SlashAgentBusy)
	check(gateRun("running", "working", nil), true, "codex", []string{"fast"}, "", false, SlashNoPane)
	check(gateRun("stopped", "working", &p), true, "codex", []string{"fast"}, "", false, SlashNotRunning)
}

func TestTheReasonsAreCheckedInTheOrderTheUserWouldFixThem(t *testing.T) {
	t.Parallel()
	_, why := SlashGate(gateRun("stopped", "working", nil), true)
	eq(t, why, SlashNotRunning)
	_, why = SlashGate(gateRun("running", "working", nil), true)
	eq(t, why, SlashAgentBusy)
	_, why = SlashGate(gateRun("running", "idle", nil), true)
	eq(t, why, SlashTurnInFlight)
}

func TestReasonsAreStableWireKeys(t *testing.T) {
	t.Parallel()
	eq(t, SlashNotRunning.Reason(), "not_running")
	eq(t, SlashAgentBusy.Reason(), "agent_busy")
	eq(t, SlashTurnInFlight.Reason(), "turn_in_flight")
	eq(t, SlashNoPane.Reason(), "no_pane")
}

func TestLiveApplyWindowMatchingLifecycle(t *testing.T) {
	t.Parallel()
	c := &autoClock{}
	w := NewLiveApplyWindows(c)
	eq(t, w.Match("run", c.MonoNow()).Kind, LiveApplyNone)
	line := "/effort xhigh"
	release := w.Enter("run", &line)
	c.Advance(time.Millisecond)
	during := c.MonoNow()
	eq(t, w.Match("run", during).Kind, LiveApplyInProgressOrOverlapped)
	c.Advance(time.Millisecond)
	release()
	c.Advance(time.Millisecond)
	after := c.MonoNow()
	eq(t, w.Match("run", during).Kind, LiveApplyInProgressOrOverlapped)
	m := w.Match("run", after)
	eq(t, m.Kind == LiveApplyRecentTail && m.SentLine != nil && *m.SentLine == line, true)
	eq(t, w.Match("run", after+ports.MonoTime(3*time.Second)).Kind, LiveApplyNone)
}

func TestLiveApplyGuardEarlyDropSetsFinishedAt(t *testing.T) {
	t.Parallel()
	c := &autoClock{}
	w := NewLiveApplyWindows(c)
	release := w.Enter("run", nil)
	eq(t, w.Match("run", c.MonoNow()).Kind, LiveApplyInProgressOrOverlapped)
	c.Advance(time.Millisecond)
	release()
	release()
	c.Advance(time.Millisecond)
	tail := c.MonoNow()
	m := w.Match("run", tail)
	eq(t, m.Kind == LiveApplyRecentTail && m.SentLine == nil, true)
	eq(t, w.Match("run", tail+ports.MonoTime(3*time.Second)).Kind, LiveApplyNone)
}

func TestCompactWithAStaleExpectedRunTypesNothing(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "claude", settledComposer)
	exec(t, e.store, "UPDATE runs SET state='exited', ended_at='t' WHERE id='r'")
	exec(t, e.store, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r2','b','running','idle','pane','2026-01-02T00:00:00.000Z')")
	runA := "r"
	_, err := e.s.Compact(testCtx, "b", &runA)
	eq(t, conflictReason(t, err), "superseded_run")
	eq(t, len(e.client.texts)+e.client.keyCount(), 0, "一個字、一個鍵都沒打")
	exec(t, e.store, "UPDATE runs SET agent_status='working' WHERE id='r2'")
	runB := "r2"
	_, err = e.s.Compact(testCtx, "b", &runB)
	eq(t, conflictReason(t, err), "superseded_run")
	eq(t, len(e.client.texts)+e.client.keyCount(), 0)
}

func TestSyntheticCodexCompactRecordsTheSentCommand(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "codex", "› \n")
	run := "r"
	if _, err := e.s.Compact(testCtx, "b", &run); err != nil {
		t.Fatal(err)
	}
	eq(t, scalarString(t, e.store, "SELECT prompt_text FROM turns WHERE run_id='r' AND status='in_flight'"), "/compact")
	eq(t, scalarString(t, e.store, "SELECT delivery FROM turns WHERE run_id='r' AND status='in_flight'"), "ok")
	eq(t, len(e.f.turns), 1)
	eq(t, len(e.f.progress), 1)
}

func TestACodexCompactThatCannotBeRecordedTypesNothing(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "codex", "› \n", "CREATE TRIGGER no_turn BEFORE INSERT ON turns BEGIN SELECT RAISE(ABORT, 'disk'); END;")
	run := "r"
	if _, err := e.s.Compact(testCtx, "b", &run); lcKind(err) != ports.LcUpstream {
		t.Fatal(err)
	}
	eq(t, len(e.client.texts)+e.client.keyCount(), 0)
}

func TestACodexCompactThatWasNotSentLeavesNoTurn(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "codex", "› \n")
	e.client.refuse = true
	run := "r"
	if _, err := e.s.Compact(testCtx, "b", &run); err == nil {
		t.Fatal("want an error")
	}
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns"), int64(0))
	eq(t, len(e.f.turns)+len(e.f.progress), 0)
}

func TestClaudeAPICompactVerifiesIdleAndActiveRun(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "claude-api", "")
	exec(t, e.store, "UPDATE runs SET state='exited' WHERE id='r'")
	_, err := e.s.Compact(testCtx, "b", nil)
	eq(t, err != nil, true)
	exec(t, e.store, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r2','b','running','working','2026-01-02T00:00:00.000Z')")
	_, err = e.s.Compact(testCtx, "b", nil)
	eq(t, err != nil, true)
	exec(t, e.store, "UPDATE runs SET agent_status='idle' WHERE id='r2'")
	out, err := e.s.Compact(testCtx, "b", nil)
	eq(t, err == nil && out.RunID == "r2" && len(e.f.api) == 1, true, err)
}

func TestAgyCompactRefusesNonEmptyComposerAndSendsWhenEmpty(t *testing.T) {
	t.Parallel()
	box := func(row string) string {
		return "Antigravity CLI 1.5.14\n────────────────────────────────────────\n" + row + "\n────────────────────────────────────────\n? for shortcuts\n"
	}
	e := newSlashEnv(t, "agy", box("> draft in progress"))
	run := "r"
	_, err := e.s.Compact(testCtx, "b", &run)
	eq(t, conflictReason(t, err), "composer_busy")
	eq(t, len(e.client.texts), 0)
	e.client.setScreen(box(">"))
	if _, err := e.s.Compact(testCtx, "b", &run); err != nil {
		t.Fatal(err)
	}
	eq(t, e.client.texts[len(e.client.texts)-1], "/compact")
}

func (e *slashEnv) agyScreen(above, footer string) string {
	return "Antigravity CLI 1.5.14\n" + above + "────────────────────────────────────────\n>\n────────────────────────────────────────\n" + footer + "\n"
}

func TestAgyLiveModelAndEffortVerifyFooterGuardAccountListAndProtectOrchestrator(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "agy", "")
	exec(t, e.store, "UPDATE runs SET runtime_model='gemini-3.8-flash-medium' WHERE id='r'")
	exec(t, e.store, "UPDATE bots SET model='gemini-4-neon-medium' WHERE id='b'")
	e.f.unlisted = true
	e.client.setScreen(e.agyScreen("", "  Gemini 3.8 Flash · medium"))
	eq(t, str(e.s.ApplyLiveSetting(testCtx, "b", []string{"model"})), "agy_model_not_in_account_list")
	eq(t, len(e.client.texts), 0)
	e.f.unlisted = false

	exec(t, e.store, "UPDATE bots SET model='gemini-3.8-flash-high' WHERE id='b'")
	e.client.setScreen(e.agyScreen("> /model\n  ⎿  Model set to Gemini 3.8 Flash (High)\n", "  Gemini 3.8 Flash · high"))
	eq(t, e.s.ApplyLiveSetting(testCtx, "b", []string{"model"}) == nil, true)
	eq(t, e.client.texts[len(e.client.texts)-1], "/model gemini-3.8-flash-high")
	eq(t, scalarString(t, e.store, "SELECT runtime_model FROM runs WHERE id='r'"), "gemini-3.8-flash-high")

	exec(t, e.store, "UPDATE bots SET effort='low' WHERE id='b'")
	e.client.setScreen(e.agyScreen("> /effort\n  ⎿  Effort set to low\n", "  Gemini 3.8 Flash · low"))
	eq(t, e.s.ApplyLiveSetting(testCtx, "b", []string{"effort"}) == nil, true)
	eq(t, e.client.texts[len(e.client.texts)-1], "/effort low")
	eq(t, scalarString(t, e.store, "SELECT runtime_model FROM runs WHERE id='r'"), "gemini-3.8-flash-low")
	eq(t, scalarString(t, e.store, "SELECT runtime_effort FROM runs WHERE id='r'"), "low")

	exec(t, e.store, "UPDATE bots SET model='gemini-pro-orchestrator-g1-pro' WHERE id='b'")
	e.client.setScreen(e.agyScreen("> /model\n  ⎿  Model set to Orchestrator (Argon)\n", "  auto · Orchestrator · Gemini 4 Neon · xhigh"))
	eq(t, e.s.ApplyLiveSetting(testCtx, "b", []string{"model"}) == nil, true)
	eq(t, scalarString(t, e.store, "SELECT runtime_model FROM runs WHERE id='r'"), "gemini-pro-orchestrator-g1-pro")

	exec(t, e.store, "UPDATE bots SET model='gemini-4-neon-xhigh' WHERE id='b'")
	e.client.setScreen(e.agyScreen("", "  auto · Orchestrator · Gemini 4 Neon · xhigh"))
	eq(t, str(e.s.ApplyLiveSetting(testCtx, "b", []string{"model"})), "agy_model_readback_mismatch")
	eq(t, scalarString(t, e.store, "SELECT runtime_model FROM runs WHERE id='r'"), "gemini-pro-orchestrator-g1-pro")
}

func modelApplyEnv(t *testing.T, field string) *slashEnv {
	e := newSlashEnv(t, "claude", settledComposer)
	if field == "model" {
		exec(t, e.store, "UPDATE bots SET model='claude-opus-5-5' WHERE id='b'")
		exec(t, e.store, "UPDATE runs SET runtime_model='claude-sonnet-4-5' WHERE id='r'")
	} else {
		exec(t, e.store, "UPDATE bots SET effort='max' WHERE id='b'")
		exec(t, e.store, "UPDATE runs SET runtime_effort='low' WHERE id='r'")
	}
	return e
}

func TestUnreadableConfirmationReadsNeverWriteTheRequestedRuntimeValue(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ field, column, old, command string }{
		{"model", "runtime_model", "claude-sonnet-4-5", "/model claude-opus-5-5"},
		{"effort", "runtime_effort", "low", "/effort max"},
	} {
		e := modelApplyEnv(t, c.field)
		e.s.afterEnter = func(string) {
			e.client.setScreen(switchModelDialog)
			e.client.setRefuse(true)
		}
		reason := e.s.ApplyLiveSetting(testCtx, "b", []string{c.field})
		eq(t, reason != nil && strings.HasPrefix(*reason, "slash_send_failed"), true, str(reason))
		eq(t, scalarString(t, e.store, "SELECT "+c.column+" FROM runs WHERE id='r'"), c.old)
		eq(t, e.client.texts[len(e.client.texts)-1], c.command)
		keys := e.keys()
		eq(t, keys[len(keys)-1], "Enter")
		for _, k := range keys {
			eq(t, k != "1" && k != "Escape", true)
		}
	}
}

func TestUnreadableRereadBeforeAnswerDoesNotPressYes(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "claude", switchModelDialog)
	e.s.beforeConfirm = func(string) { e.client.setRefuse(true) }
	eq(t, e.s.sendSlashLine(testCtx, e.client, "pane", "/model claude-opus-5-5") != nil, true)
	eq(t, strings.Join(e.keys(), ","), "Enter")
}

func TestUnreadableReadAfterAnswerIsUnknownAndIsNotCleanedUpWithEscape(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "claude", switchModelDialog)
	e.s.afterAnswer = func(string) { e.client.setRefuse(true) }
	eq(t, e.s.sendSlashLine(testCtx, e.client, "pane", "/model claude-opus-5-5") != nil, true)
	eq(t, strings.Join(e.keys(), ","), "Enter,1")
}

func TestAnUnsettledComposerDoesNotWriteRuntimeModel(t *testing.T) {
	t.Parallel()
	e := modelApplyEnv(t, "model")
	e.client.setScreen("Claude Code\nworking on a task\n")
	eq(t, e.s.ApplyLiveSetting(testCtx, "b", []string{"model"}) != nil, true)
	eq(t, scalarString(t, e.store, "SELECT runtime_model FROM runs WHERE id='r'"), "claude-sonnet-4-5")
}

func TestAnUnreadableSettleReadDoesNotWriteRuntimeModel(t *testing.T) {
	t.Parallel()
	e := modelApplyEnv(t, "model")
	e.s.beforeSettle = func(string) { e.client.setRefuse(true) }
	eq(t, e.s.ApplyLiveSetting(testCtx, "b", []string{"model"}) != nil, true)
	eq(t, scalarString(t, e.store, "SELECT runtime_model FROM runs WHERE id='r'"), "claude-sonnet-4-5")
}

func TestAReadableClosedConfirmationAndSettledComposerCanBeApplied(t *testing.T) {
	t.Parallel()
	e := modelApplyEnv(t, "model")
	e.client.setScreen(switchModelDialog)
	e.s.afterAnswer = func(string) { e.client.setScreen(settledComposer) }
	eq(t, e.s.ApplyLiveSetting(testCtx, "b", []string{"model"}) == nil, true)
	eq(t, scalarString(t, e.store, "SELECT runtime_model FROM runs WHERE id='r'"), "claude-opus-5-5")
	eq(t, len(e.f.statuses), 1)
}

func TestAClosedModelSwitchConfirmationDoesNotGetAStaleOne(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "claude", "Switch model?\nYour next response will be slower\n❯ 1. Yes, switch\n  2. No, go back\n")
	e.s.beforeConfirm = func(string) { e.client.setScreen(settledComposer) }
	if err := e.s.sendSlashLine(testCtx, e.client, "pane", "/login"); err != nil {
		t.Fatal(err)
	}
	eq(t, strings.Join(e.keys(), ","), "Enter")
}

func TestTypingTextIntoThePaneMarksItSoLaterPromptsAreTyped(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "claude", settledComposer)
	if _, err := e.s.SendTextRecorded(testCtx, "b", "併送一句", true, nil, false); err != nil {
		t.Fatal(err)
	}
	eq(t, scalarInt(t, e.store, "SELECT pane_typed FROM runs WHERE id='r'"), int64(1))
	eq(t, len(e.f.memo), 1)
}

const noPaneTyped = "CREATE TRIGGER no_pane_typed BEFORE UPDATE OF pane_typed ON runs BEGIN SELECT RAISE(ABORT, 'disk hiccup'); END;"

func TestTextIsNotTypedWhenPaneTypedCannotBeRecorded(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "claude", settledComposer, noPaneTyped)
	_, err := e.s.SendTextRecorded(testCtx, "b", "不要打", true, nil, false)
	var lc *ports.LcError
	eq(t, errors.As(err, &lc) && lc.Kind == ports.LcUpstream, true, err)
	eq(t, len(e.client.texts)+e.client.keyCount(), 0, "寫不進去就不打")
}

func inFlightTurn(t *testing.T, store *db.CoreStore) {
	exec(t, store, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at) VALUES ('t','c','r','web','in_flight','ok','跑一次測試','t')")
}

func TestARecordedSupplementIsAUserMessageOnTheInFlightTurn(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "claude", settledComposer)
	inFlightTurn(t, e.store)
	m, err := e.s.SendTextRecorded(testCtx, "b", "順便看一下 log", true, nil, true)
	if err != nil || m == nil {
		t.Fatalf("%v %v", m, err)
	}
	eq(t, m.Role == "user" && m.Source == "web" && str(m.SentVia) == "supplement", true)
	eq(t, scalarString(t, e.store, "SELECT turn_id || '|' || content || '|' || sent_via FROM messages WHERE role='user'"), "t|順便看一下 log|supplement")
	eq(t, len(e.client.texts), 1)
	eq(t, len(e.f.emitted) == 1 && e.f.emitted[0].ID == m.ID, true)
	m, err = e.s.SendTextRecorded(testCtx, "b", "1", true, nil, false)
	eq(t, m == nil && err == nil, true)
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages WHERE role='user'"), int64(1))
}

func TestASupplementWithoutAnInFlightTurnIsNotRecorded(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "claude", settledComposer)
	m, err := e.s.SendTextRecorded(testCtx, "b", "閒著", true, nil, true)
	eq(t, m == nil && err == nil, true)
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages WHERE role='user'"), int64(0))
}

func TestASupplementThatWasNotTypedIsNotRecorded(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "claude", settledComposer, noPaneTyped)
	inFlightTurn(t, e.store)
	_, err := e.s.SendTextRecorded(testCtx, "b", "沒打進去", true, nil, true)
	eq(t, err != nil, true)
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages WHERE role='user'"), int64(0))
}

func TestLoginGateAndType(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "claude", settledComposer)
	out, err := e.s.Login(testCtx, "b")
	eq(t, err == nil && out.Command == "/login" && out.RunID == "r", true, err)
	exec(t, e.store, "UPDATE runs SET agent_status='working' WHERE id='r'")
	_, err = e.s.Login(testCtx, "b")
	eq(t, conflictReason(t, err), "agent_busy")
	e2 := newSlashEnv(t, "codex", settledComposer)
	_, err = e2.s.Login(testCtx, "b")
	var lc *ports.LcError
	eq(t, errors.As(err, &lc) && lc.Kind == ports.LcBadValue && lc.Body["error"] == "login_unsupported", true)
	eq(t, len(e2.client.texts), 0)
}

func TestCodexDuringTurnFastOnlyApplies(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "codex", settledComposer)
	exec(t, e.store, "UPDATE runs SET agent_status='working' WHERE id='r'")
	exec(t, e.store, "UPDATE bots SET fast=1 WHERE id='b'")
	var got []string
	e.f.codex = func(f []string) (live.CodexRuntime, error) {
		got = f
		return live.CodexRuntime{Model: "gpt-5.5", Fast: true}, nil
	}
	eq(t, e.s.ApplyLiveSetting(testCtx, "b", []string{"fast"}) == nil, true)
	eq(t, len(got) == 1 && got[0] == "fast", true)
	eq(t, scalarInt(t, e.store, "SELECT runtime_fast FROM runs WHERE id='r'"), int64(1))
	eq(t, str(e.s.ApplyLiveSetting(testCtx, "b", []string{"model"})), "slash_gate: agent_busy")
}

func TestNewSlashRefusesNilDeps(t *testing.T) {
	t.Parallel()
	_, err := NewSlash(SlashDeps{})
	eq(t, errors.Is(err, ErrMissingDeps), true)
}

func TestAnUnreadableGrokStartupEffortScreenDoesNotSendOrMarkRuntime(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "grok", "__READ_ERROR__")
	exec(t, e.store, "UPDATE bots SET effort='high' WHERE id='b'")
	exec(t, e.store, "UPDATE runs SET runtime_effort='low' WHERE id='r'")
	e.client.setRefuse(true)
	bot := fetchBot(t, e.store, "b")
	eq(t, e.s.ApplyGrokStartupEffort(testCtx, bot, "r", "pane", e.client), nil)
	eq(t, len(e.client.texts)+e.client.keyCount(), 0)
	eq(t, scalarString(t, e.store, "SELECT runtime_effort FROM runs WHERE id='r'"), "low")
}

func TestCompactLockedRechecksUnderTheCallersGuard(t *testing.T) {
	t.Parallel()
	e := newSlashEnv(t, "claude", settledComposer)
	exec(t, e.store, "UPDATE runs SET state='exited', ended_at='t' WHERE id='r'")
	exec(t, e.store, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r2','b','running','idle','pane','2026-01-02T00:00:00.000Z')")
	guard, err := appstate.NewBotLocks().LockBot(testCtx, "b")
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Unlock()
	runA := "r"
	_, err = e.s.CompactLocked(testCtx, guard, "b", &runA)
	eq(t, conflictReason(t, err), "superseded_run")
	_, err = e.s.CompactLocked(testCtx, nil, "b", &runA)
	eq(t, lcKind(err), ports.LcNotFound)
	other, err := appstate.NewBotLocks().LockBot(testCtx, "other")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Unlock()
	released, err := appstate.NewBotLocks().LockBot(testCtx, "b")
	if err != nil {
		t.Fatal(err)
	}
	released.Unlock()
	runB := "r2"
	for _, g := range []ports.BotLockGuard{other, released} {
		_, err = e.s.CompactLocked(testCtx, g, "b", &runB)
		eq(t, lcKind(err), ports.LcUpstream)
	}
	eq(t, len(e.client.texts)+e.client.keyCount(), 0)
	if _, err := e.s.CompactLocked(testCtx, guard, "b", &runB); err != nil {
		t.Fatalf("the bot's own held lock compacts: %v", err)
	}
	if len(e.client.texts)+e.client.keyCount() == 0 {
		t.Fatal("the own-lock path must reach the pane")
	}
}

func TestAGrokStartNeverTypesEffortWhateverTheFrameShows(t *testing.T) {
	t.Parallel()
	const high = "  ╭──────────────────────────────────────────╮\n  │ ❯                                        │\n  ╰──────────────── Grok 4.6 (high) · always-approve ─╯\n"
	const medium = "  ╭──────────────────────────────────────────╮\n  │ ❯                                        │\n  ╰──────────────── Grok 4.6 (medium) · always-approve ─╯\n"
	for _, c := range []struct {
		screen string
		effort *string
	}{{high, ptr("medium")}, {medium, ptr("medium")}, {high, nil}} {
		e := newSlashEnv(t, "grok", c.screen)
		exec(t, e.store, "UPDATE bots SET effort=? WHERE id='b'", c.effort)
		bot := fetchBot(t, e.store, "b")
		eq(t, e.s.ApplyGrokStartupEffort(testCtx, bot, "r", "pane", e.client), nil)
		eq(t, len(e.client.texts)+e.client.keyCount(), 0)
	}
}
