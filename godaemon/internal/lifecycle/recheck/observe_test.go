package recheck

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const flight = "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('t1','c','r','web','in_flight','ok','t');"

func wantFinding(t *testing.T, got Observed, err error, outcome Outcome, reason string) {
	t.Helper()
	if err != nil || got.Finding != (Finding{outcome, reason}) {
		t.Fatalf("got %+v, %v; want %s/%s", got, err, outcome, reason)
	}
}

func TestTheFourTerminalComposersReadIdle(t *testing.T) {
	t.Parallel()
	for kind, screen := range map[string]string{"claude": claudeIdle, "codex": codexIdle, "grok": grokIdle, "agy": agyIdle} {
		e := newEnv(t, kind, herdr.StatusIdle, screen, "")
		got, err := e.observe(t, kind)
		wantFinding(t, got, err, Idle, "empty_composer")
		if got.BackgroundJobs != 0 || got.ScreenSummary != nil {
			t.Fatalf("%s: %+v", kind, got)
		}
		if n := strings.Count(strings.Join(e.client.calls, ","), "pane.get"); n != 2 {
			t.Fatalf("%s: two samples, got %v", kind, e.client.calls)
		}
	}
}

func TestAnOpenTurnIsNeverReadAsIdle(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind   string
		status herdr.AgentStatus
		screen string
		want   Finding
	}{
		{"claude", herdr.StatusIdle, claudeIdle, Finding{TurnOpen, "turn_unconfirmed"}},
		{"claude", herdr.StatusWorking, claudeBusy, Finding{Working, "foreground_activity"}},
		{"claude", herdr.StatusWorking, claudeIdle, Finding{TurnOpen, "turn_unconfirmed"}},
		{"codex", herdr.StatusIdle, codexIdle, Finding{TurnOpen, "turn_unconfirmed"}},
		{"codex", herdr.StatusBlocked, codexIdle, Finding{TurnOpen, "turn_unconfirmed"}},
		{"codex", herdr.StatusWorking, codexBusy, Finding{Working, "foreground_activity"}},
		{"grok", herdr.StatusIdle, grokIdle, Finding{TurnOpen, "turn_unconfirmed"}},
		{"grok", herdr.StatusUnknown, grokIdle, Finding{TurnOpen, "turn_unconfirmed"}},
		{"agy", herdr.StatusIdle, agyIdle, Finding{TurnOpen, "turn_unconfirmed"}},
		{"agy", herdr.StatusIdle, agyBackground, Finding{Background, "background_work"}},
		{"agy", herdr.StatusIdle, agyDead, Finding{Unreadable, "missing_composer"}},
	} {
		e := newEnv(t, c.kind, c.status, c.screen, flight)
		got, err := e.observe(t, c.kind)
		if err != nil || got.Finding != c.want {
			t.Fatalf("%s %s: got %+v, %v; want %+v", c.kind, c.status, got, err, c.want)
		}
	}
}

func TestWithoutIdleEvidenceTheStatusStaysUnconfirmed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind   string
		status herdr.AgentStatus
		screen string
		want   Finding
	}{
		{"codex", herdr.StatusBlocked, codexIdle, Finding{Working, "status_unconfirmed"}},
		{"grok", herdr.StatusUnknown, grokIdle, Finding{Working, "status_unconfirmed"}},
		{"agy", herdr.StatusBlocked, agyIdle, Finding{Working, "status_unconfirmed"}},
		{"claude", herdr.StatusUnknown, claudeIdle, Finding{Working, "status_unconfirmed"}},
		{"claude", herdr.StatusWorking, claudeIdle, Finding{Idle, "empty_composer"}},
		{"claude", herdr.StatusWorking, claudeBusy, Finding{Working, "foreground_activity"}},
	} {
		e := newEnv(t, c.kind, c.status, c.screen, "")
		got, err := e.observe(t, c.kind)
		if err != nil || got.Finding != c.want {
			t.Fatalf("%s %s: got %+v, %v; want %+v", c.kind, c.status, got, err, c.want)
		}
	}
	e := newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "")
	e.obs.Jobs = fakeJobs{}
	got, err := e.observe(t, "claude")
	wantFinding(t, got, err, Working, "status_unconfirmed")
	e.obs.Jobs = fakeJobs{known: map[string]uint32{"r": 2}}
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, Background, "background_work")
	if got.BackgroundJobs != 2 {
		t.Fatalf("jobs %d", got.BackgroundJobs)
	}
	e.obs.Jobs = fakeJobs{known: map[string]uint32{"r": 0}, hook: 3}
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, Background, "background_work")
	if got.BackgroundJobs != 3 {
		t.Fatalf("hook jobs %d", got.BackgroundJobs)
	}
}

func TestAgyLiveStateDecidesBeforeTheScreen(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		state            string
		tasks, pending   uint32
		confirm          bool
		want             Finding
		backgroundOnScan uint32
	}{
		{"tool_use", 0, 0, false, Finding{Working, "foreground_activity"}, 0},
		{"idle", 2, 0, false, Finding{Background, "background_work"}, 2},
		{"idle", 0, 0, true, Finding{Working, "pending_input"}, 0},
		{"idle", 0, 1, false, Finding{Working, "pending_input"}, 0},
	} {
		e := newEnv(t, "agy", herdr.StatusIdle, agyIdle, "")
		e.agy.live["r"] = agybusy.LiveState{AgentState: c.state, TaskCount: c.tasks, PendingInputCount: c.pending, ToolConfirmationPending: c.confirm}
		got, err := e.observe(t, "agy")
		if err != nil || got.Finding != c.want || got.BackgroundJobs != c.backgroundOnScan {
			t.Fatalf("%+v: got %+v, %v", c, got, err)
		}
	}
	e := newEnv(t, "agy", herdr.StatusIdle, agyIdle, flight)
	e.agy.held = true
	got, err := e.observe(t, "agy")
	wantFinding(t, got, err, Working, "foreground_activity")
	e.agy.err = errBoom
	if _, err := e.observe(t, "agy"); !isKind(err, ports.LcUpstream) {
		t.Fatalf("a stored hold that cannot be read is an upstream error: %v", err)
	}
	e = newEnv(t, "agy", herdr.StatusIdle, agyIdle, "")
	e.agy.held, e.agy.err = true, errBoom
	got, err = e.observe(t, "agy")
	wantFinding(t, got, err, Idle, "empty_composer")
	for kind, screen := range map[string]string{"claude": claudeIdle, "codex": codexIdle, "grok": grokIdle} {
		e = newEnv(t, kind, herdr.StatusIdle, screen, flight)
		e.agy.held, e.agy.err = true, errBoom
		got, err = e.observe(t, kind)
		if err != nil || got.Finding != (Finding{TurnOpen, "turn_unconfirmed"}) {
			t.Fatalf("%s: the agy hold is not asked for other kinds: %+v %v", kind, got, err)
		}
	}
}

func TestDraftsAndPermissionPromptsAreReportedAsTheyAre(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "claude", herdr.StatusIdle, claudeDraft, "")
	got, err := e.observe(t, "claude")
	wantFinding(t, got, err, Draft, "unsent_draft")
	e = newEnv(t, "claude", herdr.StatusIdle, claudePermPrompt, "")
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, Blocked, "answerable_prompt")
	for _, d := range []fakeAgyDialogs{{dialog: true}, {help: true}, {survey: true}} {
		e = newEnv(t, "agy", herdr.StatusIdle, agyIdle, "")
		e.obs.Screens = screens(d, nil)
		got, err = e.observe(t, "agy")
		wantFinding(t, got, err, Blocked, "answerable_prompt")
		e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "")
		e.obs.Screens = screens(d, nil)
		got, err = e.observe(t, "claude")
		wantFinding(t, got, err, Idle, "empty_composer")
	}
}

func TestABlankAgyScreenKeepsAnEmptySummary(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "agy", herdr.StatusIdle, "   ", "")
	got, err := e.observe(t, "agy")
	wantFinding(t, got, err, Unreadable, "missing_composer")
	if got.ScreenSummary == nil || len(got.ScreenSummary) != 0 {
		t.Fatalf("summary %#v", got.ScreenSummary)
	}
}

func TestADeadTUIShowsTheLastRowsWithoutControlCharacters(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "agy", herdr.StatusIdle, agyDead, "")
	got, err := e.observe(t, "agy")
	wantFinding(t, got, err, Unreadable, "missing_composer")
	if !slices.Equal(got.ScreenSummary, []string{"Antigravity CLI", "Waiting for the fixture result", "^[[27u"}) {
		t.Fatalf("summary %q", got.ScreenSummary)
	}
	long := strings.Repeat("x", 200)
	rows := TailSummary("a\n\n" + "b\x07c\n  \n" + long + "\n" + "d\ne\nf\n")
	if !slices.Equal(rows, []string{"bc", strings.Repeat("x", 160), "d", "e", "f"}) {
		t.Fatalf("rows %q", rows)
	}
	if TailSummary("") != nil {
		t.Fatal("empty screen has no rows")
	}
}

func TestMovingScreensAndCompactionAreWork(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "codex", herdr.StatusIdle, codexIdle, "")
	second := paneOf("codex", herdr.StatusIdle, codexIdle)
	second.screen.Revision = 2
	e.client.states = append(e.client.states, second)
	got, err := e.observe(t, "codex")
	wantFinding(t, got, err, Working, "activity_changed")
	e = newEnv(t, "agy", herdr.StatusIdle, agyIdle, "")
	e.client.states = append(e.client.states, paneOf("agy", herdr.StatusWorking, agyIdle))
	got, err = e.observe(t, "agy")
	wantFinding(t, got, err, Working, "activity_changed")
	comp := compacting.New()
	comp.Begin("r", time.Now())
	e = newEnv(t, "codex", herdr.StatusIdle, codexIdle, "")
	e.obs.Screens = screens(fakeAgyDialogs{}, comp)
	got, err = e.observe(t, "codex")
	wantFinding(t, got, err, Working, "foreground_activity")
}

func TestAPaneThatIsGoneOrNotOursIsNotRead(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "")
	e.client.states[0].info = nil
	got, err := e.observe(t, "claude")
	wantFinding(t, got, err, PaneGone, "pane_gone")

	e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "UPDATE runs SET pane_id='' WHERE id='r';")
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, PaneGone, "pane_gone")
	if len(e.client.calls) != 0 {
		t.Fatalf("calls %v", e.client.calls)
	}

	e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "UPDATE runs SET native_session_id='session-1' WHERE id='r';")
	grok := "grok"
	e.client.states[0].agent = &herdr.AgentInfo{Agent: &grok, PaneID: "p1", TerminalID: strp("another-terminal"), AgentStatus: herdr.StatusWorking,
		AgentSession: []byte(`{"agent":"grok","kind":"id","value":"another-session"}`)}
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, Unreadable, "pane_identity_unconfirmed")

	e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "")
	e.client.states[0].agent.TerminalID = nil
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, Unreadable, "pane_identity_unconfirmed")
	if slices.Contains(e.client.calls, "pane.read") || got.ScreenSummary != nil {
		t.Fatalf("read a pane with a missing identity: %v %+v", e.client.calls, got)
	}

	e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "")
	e.client.states = append(e.client.states, paneState{})
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, Working, "activity_changed")

	e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "")
	e.client.states[0].info.PaneID = "p2"
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, Unreadable, "pane_identity_unconfirmed")
	if slices.Contains(e.client.calls, "pane.read") {
		t.Fatalf("read a pane that herdr reports under another id: %v", e.client.calls)
	}

	e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "")
	other := paneOf("claude", herdr.StatusIdle, claudeIdle)
	other.info.PaneID = "p2"
	e.client.states = append(e.client.states, other)
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, Unreadable, "pane_identity_unconfirmed")

	e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "")
	e.client.states[0].agent.PaneID = "p2"
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, Unreadable, "pane_identity_unconfirmed")
}

func TestOnlyTheSecondSampleChangingIsStillActivity(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*paneState, *env){
		"format":   func(p *paneState, _ *env) { p.screen.Format = "ansi" },
		"text":     func(p *paneState, _ *env) { p.screen.Text = agyIdle + "\n" },
		"revision": func(p *paneState, _ *env) { p.screen.Revision = 2 },
		"status":   func(p *paneState, _ *env) { p.info.AgentStatus = status(herdr.StatusWorking) },
		"live state": func(_ *paneState, e *env) {
			e.obs.AfterFirstSample = func(context.Context, string) {
				e.agy.mu.Lock()
				defer e.agy.mu.Unlock()
				e.agy.live["r"] = agybusy.LiveState{AgentState: "idle"}
			}
		},
	} {
		e := newEnv(t, "agy", herdr.StatusIdle, agyIdle, "")
		second := paneOf("agy", herdr.StatusIdle, agyIdle)
		mutate(&second, e)
		e.client.states = append(e.client.states, second)
		got, err := e.observe(t, "agy")
		if err != nil || got.Finding != (Finding{Working, "activity_changed"}) {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	e := newEnv(t, "agy", herdr.StatusIdle, agyIdle, "")
	e.agy.live["r"] = agybusy.LiveState{AgentState: "idle"}
	e.client.states = append(e.client.states, paneOf("agy", herdr.StatusIdle, agyIdle))
	got, err := e.observe(t, "agy")
	wantFinding(t, got, err, Idle, "empty_composer")
}

func TestPaneIdentityMatchesTheRunsTerminalAndSession(t *testing.T) {
	t.Parallel()
	sess := func(v string) []byte { return []byte(`{"kind":"id","value":"` + v + `"}`) }
	for _, c := range []struct {
		name       string
		runTerm    *string
		runSession *string
		agent      herdr.AgentInfo
		want       bool
	}{
		{"terminal only", strp("t"), nil, herdr.AgentInfo{PaneID: "p1", TerminalID: strp("t")}, true},
		{"terminal differs", strp("t"), nil, herdr.AgentInfo{PaneID: "p1", TerminalID: strp("u")}, false},
		{"terminal and session agree", strp("t"), strp("s"), herdr.AgentInfo{PaneID: "p1", TerminalID: strp("t"), AgentSession: sess("s")}, true},
		{"terminal agrees, session differs", strp("t"), strp("s"), herdr.AgentInfo{PaneID: "p1", TerminalID: strp("t"), AgentSession: sess("x")}, false},
		{"terminal agrees, agent has no session", strp("t"), strp("s"), herdr.AgentInfo{PaneID: "p1", TerminalID: strp("t")}, true},
		{"session only", nil, strp("s"), herdr.AgentInfo{PaneID: "p1", AgentSession: sess("s")}, true},
		{"session only, none on agent", nil, strp("s"), herdr.AgentInfo{PaneID: "p1"}, false},
		{"neither", nil, nil, herdr.AgentInfo{PaneID: "p1", TerminalID: strp("t")}, false},
		{"other pane", strp("t"), nil, herdr.AgentInfo{PaneID: "p2", TerminalID: strp("t")}, false},
	} {
		a := c.agent
		if got := identityMatches(&a, dbRun(c.runTerm, c.runSession), "p1"); got != c.want {
			t.Fatalf("%s: %v", c.name, got)
		}
	}
	if identityMatches(nil, dbRun(strp("t"), nil), "p1") {
		t.Fatal("no agent")
	}
}

func TestAnIncompleteScreenIsNotDiagnosed(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*herdr.PaneRead){
		"truncated":  func(r *herdr.PaneRead) { r.Truncated = true },
		"scrollback": func(r *herdr.PaneRead) { r.Source = "recent" },
		"other pane": func(r *herdr.PaneRead) { r.PaneID = "p2" },
		"format":     func(r *herdr.PaneRead) { r.Format = "html" },
	} {
		e := newEnv(t, "codex", herdr.StatusIdle, codexIdle, "")
		mutate(&e.client.states[0].screen)
		got, err := e.observe(t, "codex")
		if err != nil || got.Finding != (Finding{Unreadable, "incomplete_screen"}) || got.ScreenSummary != nil {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
	}
	e := newEnv(t, "codex", herdr.StatusIdle, codexIdle, "")
	e.client.states[0].screen.Format = "ansi"
	got, err := e.observe(t, "codex")
	wantFinding(t, got, err, Idle, "empty_composer")
}

func isKind(err error, kind ports.LcErrorKind) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == kind
}

func isUnavailable(err error) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == ports.LcUnavailable && lc.Body["error"] == "recheck_host_unavailable" && lc.Body["retryable"] == true
}

func isTargetChanged(err error) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == ports.LcConflict && lc.Body["reason"] == "recheck_target_changed"
}

func TestAFailedReadIsUnavailableAndAMovedTargetIsAConflict(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "claude", herdr.StatusIdle, claudeIdle, flight)
	e.client.readErr = errBoom
	if _, err := e.observe(t, "claude"); !isUnavailable(err) {
		t.Fatalf("read error: %v", err)
	}
	e.obs.Clients = fakeClients{err: errBoom}
	if _, err := e.observe(t, "claude"); !isUnavailable(err) {
		t.Fatalf("client error: %v", err)
	}
	for _, kind := range []ports.LcErrorKind{ports.LcConflict, ports.LcForbidden} {
		e.obs.Clients = fakeClients{err: &ports.LcError{Kind: kind}}
		if _, err := e.observe(t, "claude"); !isKind(err, kind) {
			t.Fatalf("%s must pass through: %v", kind, err)
		}
	}
	e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "")
	e.client.current = false
	if _, err := e.observe(t, "claude"); !isTargetChanged(err) {
		t.Fatalf("stale fence: %v", err)
	}
	for _, q := range []string{"UPDATE runs SET terminal_id='other' WHERE id='r'", "UPDATE runs SET terminal_id=NULL WHERE id='r'",
		"UPDATE runs SET pane_id='p9' WHERE id='r'", "UPDATE runs SET pane_id=NULL WHERE id='r'",
		"UPDATE runs SET state='stopping' WHERE id='r'", "UPDATE runs SET state='exited' WHERE id='r'", "DELETE FROM runs WHERE id='r'"} {
		for _, when := range []string{"before the read", "while reading"} {
			e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "")
			run := e.run(t)
			if when == "before the read" {
				e.exec(t, q)
			} else {
				e.obs.AfterFirstSample = func(context.Context, string) { e.exec(t, q) }
			}
			if _, err := e.obs.Observe(context.Background(), Bot{ID: "b", Kind: "claude"}, run); !isTargetChanged(err) {
				t.Fatalf("%s %s: %v", q, when, err)
			}
		}
	}
	e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "")
	e.obs.AfterFirstSample = func(context.Context, string) { e.exec(t, "UPDATE runs SET agent_status='working' WHERE id='r'") }
	got, err := e.observe(t, "claude")
	wantFinding(t, got, err, Idle, "empty_composer")
	e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, "")
	e.obs.SampleGap, e.obs.ReadDeadline = time.Second, 20*time.Millisecond
	if _, err := e.observe(t, "claude"); !isUnavailable(err) {
		t.Fatalf("read deadline: %v", err)
	}
}

func TestHookActivityWinsOverTheScreen(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "claude", herdr.StatusIdle, claudeIdle, flight+"INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at) VALUES('h1','b','claude','http','{}','t');")
	got, err := e.observe(t, "claude")
	wantFinding(t, got, err, Working, "hook_activity")

	e = newEnv(t, "claude", herdr.StatusIdle, claudeIdle, flight)
	e.obs.AfterFirstSample = func(ctx context.Context, run string) {
		e.exec(t, "INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at,processed_at) VALUES('h2','b','claude','http','{}','a','b')")
	}
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, Working, "hook_activity")
	pending, err := HookPending(context.Background(), e.store, "b")
	if err != nil || pending {
		t.Fatalf("processed hooks are not pending: %v %v", pending, err)
	}
	e.obs.AfterFirstSample = nil
	got, err = e.observe(t, "claude")
	wantFinding(t, got, err, TurnOpen, "turn_unconfirmed")
}

func TestObserveConstantsPinned(t *testing.T) {
	t.Parallel()
	if SampleGap != 1250*time.Millisecond || ReadDeadline != 20*time.Second {
		t.Fatal("constants")
	}
}

func TestAgyBusyScreensDisambiguateCancelFooter(t *testing.T) {
	const busy = "> Reply only OK.\n⣷ Generating...\n" + agyRule + "\n>\n" + agyRule + "\nesc to cancel    auto · Gemini Neon · low\n"
	const spinner = "⠋ Antigravity CLI"
	for _, c := range []struct {
		title, screen string
		want          Outcome
	}{
		{spinner, busy, Working},
		{spinner, strings.Replace(busy, "esc to cancel", "  esc to cancel", 1), Working},
		{spinner, "Do you want to proceed?\n" + busy, Blocked},
		{"", busy, Working},
		{"⠋ My custom title", busy, Working},
		{"⚑ 1 needs you · ⠋ Antigravity CLI", busy, Working},
		{spinner, "Question 1/1: Which color?\n> 1. Red\n2. Blue\n3. Write-in...\n↑/↓ Navigate · enter Select · esc Skip\nesc to cancel", Blocked},
		{spinner, "Run this command?\n> 1. Yes, run command\n2. No, cancel\nesc to cancel", Blocked},
		{spinner, agyIdle, Idle},
	} {
		e := newEnv(t, "agy", herdr.StatusIdle, c.screen, "")
		if err := json.Unmarshal([]byte(`{"pane_id":"p1","workspace_id":"w","tab_id":"t","agent_status":"idle","terminal_title":"`+c.title+`"}`), e.client.states[0].info); err != nil {
			t.Fatal(err)
		}
		got, err := e.observe(t, "agy")
		if err != nil || got.Finding.Outcome != c.want {
			t.Errorf("%q %q: got %+v, %v, want %s", c.title, c.screen, got, err, c.want)
		}
	}
	for _, pair := range [][2]string{{agyIdle, busy}, {busy, "esc to cancel    auto · Gemini Neon · low"}} {
		e := newEnv(t, "agy", herdr.StatusWorking, pair[0], "")
		e.client.states = append(e.client.states, paneOf("agy", herdr.StatusWorking, pair[1]))
		got, err := e.observe(t, "agy")
		wantFinding(t, got, err, Blocked, "answerable_prompt")
	}
}
