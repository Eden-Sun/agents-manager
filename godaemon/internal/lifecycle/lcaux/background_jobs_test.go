package lcaux

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func TestClaudeCountsTheModeLineNotTheTurnSummary(t *testing.T) {
	live := readLifecycleFixture(t, "claude-2.1.281-background-shell.txt")
	if got := ParseBackgroundJobs("claude", live); got != 1 {
		t.Fatalf("live=%d, want 1", got)
	}
	three := strings.ReplaceAll(live, "· 1 shell ·", "· 3 shells ·")
	if got := ParseBackgroundJobs("claude", three); got != 3 {
		t.Fatalf("three=%d, want 3", got)
	}
	done := strings.ReplaceAll(live, "bypass permissions on · 1 shell · ← for agents", "bypass permissions on (shift+tab to cycle) · ← for agents")
	if !strings.Contains(done, "1 shell still running") {
		t.Fatal("precondition: summary line missing")
	}
	if got := ParseBackgroundJobs("claude", done); got != 0 {
		t.Fatalf("done=%d, want 0", got)
	}
	noBg := readLifecycleFixture(t, "claude-2.1.281-no-background-shell.txt")
	if got := ParseBackgroundJobs("claude", noBg); got != 0 {
		t.Fatalf("noBg=%d, want 0", got)
	}
}

func TestABackgroundShellServingAPortIsAServiceNotAJob(t *testing.T) {
	ps := strings.Join([]string{
		"  10     1 -zsh",
		"  11    10 claude --dangerously-skip-permissions",
		"  20    11 /bin/zsh -c source /Users/me/.claude/shell-snapshots/snapshot-zsh-1.sh 2>/dev/null || true && eval 'pnpm dev'",
		"  21    20 node /x/next dev -p 3200",
		"  22    21 node /x/next-server",
		"  30    11 /bin/zsh -c source /Users/me/.claude/shell-snapshots/snapshot-zsh-2.sh 2>/dev/null || true && eval 'scripts/check.sh'",
		"  31    30 bash scripts/check.sh changed",
		"  40     1 /bin/zsh -c source /Users/me/.claude/shell-snapshots/snapshot-zsh-3.sh && eval 'vite'",
		"  41    40 node vite",
	}, "\n") + "\n"
	listening := ListeningPIDs("p22\nf13\np41\nf9\n")
	if got := ServiceShells(ps, listening, 10); got != 1 {
		t.Fatalf("pane 10 services=%d, want 1", got)
	}
	if got := ServiceShells(ps, map[int32]struct{}{}, 10); got != 0 {
		t.Fatalf("no listening=%d, want 0", got)
	}
	if got := ServiceShells(ps, listening, 999); got != 0 {
		t.Fatalf("unknown pane shell=%d, want 0", got)
	}
}

func TestClaudeIgnoresTheSameWordsQuotedInTheConversation(t *testing.T) {
	quoted := "  ⏵⏵ bypass permissions on · 1 shell · ← for agents\n" +
		strings.Repeat("⏺ 一般輸出\n", backgroundBottomLines) +
		"❯\n  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents\n"
	if got := ParseBackgroundJobs("claude", quoted); got != 0 {
		t.Fatalf("quoted=%d, want 0", got)
	}
}

func TestCodexCountsIdleAndWorkingFootersAndClearsAfterStop(t *testing.T) {
	idleBg := readLifecycleFixture(t, "codex-0.157-background-idle-bg.txt")
	workingBg := readLifecycleFixture(t, "codex-0.157-background-working-bg.txt")
	stopped := readLifecycleFixture(t, "codex-0.157-background-stopped.txt")
	if got := ParseBackgroundJobs("codex", idleBg); got != 1 {
		t.Fatalf("idleBg=%d, want 1", got)
	}
	if got := ParseBackgroundJobs("codex", workingBg); got != 2 {
		t.Fatalf("workingBg=%d, want 2", got)
	}
	if got := ParseBackgroundJobs("codex", stopped); got != 0 {
		t.Fatalf("stopped=%d, want 0", got)
	}
	if got := ParseBackgroundJobs("claude", idleBg); got != 0 {
		t.Fatalf("wrong kind=%d, want 0", got)
	}
}

func TestTheStartTimeIsSetOnZeroToNKeptWhileRunningAndClearedOnZero(t *testing.T) {
	const h int64 = 3_600_000
	c := NewBackgroundCounts(nil)
	if !c.RecordAt("r", 0, 0) {
		t.Fatal("first sight (0) must report changed")
	}
	e, ok := c.Entry("r")
	if !ok || e.N != 0 || e.Since != nil || e.Stuck || e.Notified {
		t.Fatalf("unexpected entry=%+v", e)
	}
	if !c.RecordAt("r", 1, 10*h) {
		t.Fatal("0->1 must report changed")
	}
	e, _ = c.Entry("r")
	if e.Since == nil || *e.Since != 10*h {
		t.Fatalf("since=%v, want %d", e.Since, 10*h)
	}
	if !c.RecordAt("r", 2, 10*h+h/2) {
		t.Fatal("1->2 must report changed")
	}
	e, _ = c.Entry("r")
	if e.Since == nil || *e.Since != 10*h {
		t.Fatalf("N->M changed since=%v", e.Since)
	}
	if c.RecordAt("r", 2, 10*h+h/2+1) {
		t.Fatal("unchanged below threshold must not report changed")
	}
	if !c.RecordAt("r", 2, 11*h) {
		t.Fatal("crossing threshold must report changed")
	}
	e, _ = c.Entry("r")
	if !e.Stuck {
		t.Fatal("expected stuck=true")
	}
	if c.RecordAt("r", 2, 11*h+1) {
		t.Fatal("already stuck must not report changed")
	}
	if !c.RecordAt("r", 0, 12*h) {
		t.Fatal("2->0 must report changed")
	}
	e, _ = c.Entry("r")
	if e.N != 0 || e.Since != nil || e.Stuck || e.Notified {
		t.Fatalf("reset entry=%+v", e)
	}
	if !c.RecordAt("r", 1, 13*h) {
		t.Fatal("new segment 0->1 must report changed")
	}
	e, _ = c.Entry("r")
	if e.Since == nil || *e.Since != 13*h || e.Stuck {
		t.Fatalf("new segment entry=%+v", e)
	}
}

func TestStuckNoticeThresholds(t *testing.T) {
	const T = BackgroundStuckAfterSecs * 1000

	c1 := NewBackgroundCounts(nil)
	c1.RecordAt("r", 1, 0)
	if got := c1.TakeNewlyStuck(T - 1); len(got) != 0 {
		t.Fatalf("before threshold got %+v", got)
	}
	if e, _ := c1.Entry("r"); e.Notified {
		t.Fatal("notified should still be false")
	}

	c2 := NewBackgroundCounts(nil)
	c2.RecordAt("r", 1, 0)
	got := c2.TakeNewlyStuck(T)
	if len(got) != 1 || got[0] != (StuckJob{RunID: "r", Since: 0, Count: 1}) {
		t.Fatalf("at threshold got %+v", got)
	}
	if again := c2.TakeNewlyStuck(T + 1000); len(again) != 0 {
		t.Fatalf("same segment should notify once, got %+v", again)
	}
	if e, _ := c2.Entry("r"); !e.Notified || !e.Stuck {
		t.Fatalf("entry=%+v", e)
	}

	c3 := NewBackgroundCounts(nil)
	c3.RecordAt("r", 1, 0)
	if len(c3.TakeNewlyStuck(T)) != 1 {
		t.Fatal("expected 1")
	}
	c3.RecordAt("r", 0, T+1)
	c3.RecordAt("r", 1, T+2)
	if len(c3.TakeNewlyStuck(T+3)) != 0 {
		t.Fatal("new segment before threshold")
	}
	got3 := c3.TakeNewlyStuck(2*T + 2)
	if len(got3) != 1 || got3[0] != (StuckJob{RunID: "r", Since: T + 2, Count: 1}) {
		t.Fatalf("second segment got %+v", got3)
	}

	c4 := NewBackgroundCounts(nil)
	c4.RecordAt("r", 1, 0)
	if len(c4.TakeNewlyStuck(T)) != 1 {
		t.Fatal("expected 1")
	}
	c4.RecordAt("r", 2, T+5)
	if e, _ := c4.Entry("r"); !e.Notified {
		t.Fatal("N->M must keep notified")
	}
	if len(c4.TakeNewlyStuck(T+10)) != 0 {
		t.Fatal("N->M must not re-notify")
	}

	clock := portstest.NewFakeClock(time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC).UnixMilli())
	c5 := NewBackgroundCounts(clock)
	c5.RecordAt("r", 1, clock.NowUnixMS()-T-1000)
	if len(c5.TakeNewlyStuckNow()) != 1 {
		t.Fatal("TakeNewlyStuckNow should trigger once")
	}
	if len(c5.TakeNewlyStuckNow()) != 0 {
		t.Fatal("TakeNewlyStuckNow should not trigger twice")
	}
}

func TestClaude21329AndAgyFooterBackgrounds(t *testing.T) {
	running := "● [16:16:01] cd … && scripts/check.sh changed running\n\nGemini 4 Hydrogen · medium · 1 task(s) · /tasks"
	if got := ParseBackgroundJobs("agy", running); got != 1 {
		t.Fatalf("agy running=%d, want 1", got)
	}
	if got := ParseBackgroundJobs("agy", "Gemini 4 Hydrogen · medium · 3 tasks · /tasks"); got != 3 {
		t.Fatalf("agy 3=%d", got)
	}
	if got := ParseBackgroundJobs("agy", "Gemini 4 Hydrogen · medium · 1 task · /tasks"); got != 1 {
		t.Fatalf("agy 1=%d", got)
	}
	if got := ParseBackgroundJobs("agy", "Gemini 4 Hydrogen · medium · 0 task(s) · /tasks"); got != 0 {
		t.Fatalf("agy 0=%d", got)
	}
	if got := ParseBackgroundJobs("agy", "Gemini 4 Hydrogen · medium · /tasks"); got != 0 {
		t.Fatalf("agy /tasks only=%d", got)
	}
	if got := ParseBackgroundJobs("agy", "● [16:16:01] cd … && scripts/check.sh changed running"); got != 0 {
		t.Fatalf("agy no footer=%d", got)
	}

	combined := []struct {
		line string
		want uint32
	}{
		{"⏵⏵ bypass permissions on · 1 background task · ← for agents", 1},
		{"⏵⏵ bypass permissions on · 2 background tasks · ← for agents", 2},
		{"⏵⏵ bypass permissions on · 1 monitor · ← for agents", 1},
		{"⏵⏵ bypass permissions on · 3 monitors · ← for agents", 3},
		{"⏵⏵ bypass permissions on · 1 shell, 1 monitor · ← for agents", 2},
		{"⏵⏵ bypass permissions on · 2 shells, 3 monitors · ← for agents", 5},
		{"⏵⏵ bypass permissions on · 1 background agent · ← for agents", 1},
		{"⏵⏵ bypass permissions on · 2 background agents · ← for agents", 2},
		{"⏵⏵ bypass permissions on · 1 background dynamic workflow · ← for agents", 1},
		{"⏵⏵ bypass permissions on · 1 scheduled task · ← for agents", 1},
		{"⏵⏵ bypass permissions on · ◇ 1 cloud session · ← for agents", 1},
		{"⏵⏵ bypass permissions on · 1 shell · ← for agents", 1},
		{"⏵⏵ bypass permissions on · 4 shells · ← for agents", 4},
		{"⏵⏵ bypass permissions on · 2 shells, 1 artifact comment monitor · ← for agents", 2},
		{"⏵⏵ bypass permissions on · 1 artifact comment monitor · ← for agents", 0},
		{"⏵⏵ bypass permissions on · 2 artifact comment monitors · ← for agents", 0},
		{"⏵⏵ bypass permissions on · 1 artifact comment monitor(s) · ← for agents", 0},
	}
	for _, tc := range combined {
		got, ok := claudeShells(tc.line)
		if !ok || got != tc.want {
			t.Errorf("claudeShells(%q) = (%d,%v), want (%d,true)", tc.line, got, ok, tc.want)
		}
	}

	screenArtifactOnly := "  ⏵⏵ bypass permissions on · 1 shell · ← for agents\n  ⏵⏵ bypass permissions on · 1 artifact comment monitor · ← for agents\n"
	if got := ParseBackgroundJobs("claude", screenArtifactOnly); got != 0 {
		t.Fatalf("screenArtifactOnly=%d, want 0", got)
	}
	screenArtifactMixed := "  ⏵⏵ bypass permissions on · 2 shells, 1 artifact comment monitor · ← for agents\n"
	if got := ParseBackgroundJobs("claude", screenArtifactMixed); got != 2 {
		t.Fatalf("screenArtifactMixed=%d, want 2", got)
	}
	screenGenericMonitor := "  ⏵⏵ bypass permissions on · 1 monitor · ← for agents\n"
	if got := ParseBackgroundJobs("claude", screenGenericMonitor); got != 1 {
		t.Fatalf("screenGenericMonitor=%d, want 1", got)
	}

	ignored := []string{
		"✻ Brewed for 1m 15s · done 1:36 PM · 1 shell still running",
		"✻ done · 2 background tasks still running",
		"Ran 1 shell command",
		"⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents",
		"⏸ manual mode on · ← for agents",
	}
	for _, line := range ignored {
		if got, ok := claudeShells(line); ok {
			t.Errorf("claudeShells(%q) = (%d,true), want false", line, got)
		}
	}

	screen := "✻ Task completed\n────────────────────────────────\n>\n────────────────────────────────\n  main | my-bot | claude-3-7-sonnet | 98% left\n  ⏵⏵ bypass permissions on · 2 background tasks · ← for agents\n"
	if got := ParseBackgroundJobs("claude", screen); got != 2 {
		t.Fatalf("screen=%d, want 2", got)
	}
	screenMixed := "✻ Task completed\n────────────────────────────────\n>\n────────────────────────────────\n  main | my-bot | claude-3-7-sonnet | 98% left\n  ⏵⏵ bypass permissions on · 1 shell, 2 monitors · ← for agents\n"
	if got := ParseBackgroundJobs("claude", screenMixed); got != 3 {
		t.Fatalf("screenMixed=%d, want 3", got)
	}
}

type stubOverlay struct {
	turnErrKind   *string
	blockedReason any
	agyWaiting    any
}

func (stubOverlay) ComposerWarning(string) bool              { return true }
func (o stubOverlay) AgyWaiting(*string, string, uint32) any { return o.agyWaiting }
func (stubOverlay) HookDetails(string) (any, any)            { return nil, nil }
func (o stubOverlay) BlockedReason(string) any               { return o.blockedReason }
func (stubOverlay) PromptSuggestion(string, *string) any     { return nil }
func (stubOverlay) CompactingSince(string, time.Time) any    { return nil }
func (o stubOverlay) TurnErrorKind(string) *string           { return o.turnErrKind }

type shellHerdrWrapper struct {
	*portstest.FakeHerdrPort
	shell ports.HerdrPaneShell
}

func (w shellHerdrWrapper) PaneShell(context.Context, ports.HostFence, ports.SessionID, string) (ports.HerdrPaneShell, error) {
	return w.shell, nil
}

func TestRunJSONAndRetainRunsAndServices(t *testing.T) {
	clock := portstest.NewFakeClock(time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC).UnixMilli())
	counts := NewBackgroundCounts(clock)
	counts.RecordAt("run-1", 2, clock.NowUnixMS()-4000*1000)
	counts.RecordAt("run-old", 1, clock.NowUnixMS())
	counts.RetainRuns([]string{"run-1"})
	if _, ok := counts.Known("run-old"); ok {
		t.Fatal("run-old should be dropped")
	}

	realRun := db.NewRun("run-1", "b1", "running", "2026-10-02T11:00:00.000Z")
	realRun.Adopted = 1
	realRun.AgentStatus = "blocked"
	realRun.StatusJSON = strPtr(`{"waiting":true}`)
	realRun.TurnError = strPtr("quota exceeded")
	id := "run-1"
	got, err := RunJSON(counts, clock, stubOverlay{
		turnErrKind:   strPtr("quota"),
		blockedReason: "permission",
		agyWaiting:    map[string]any{"tasks": 2},
	}, realRun, &id)
	if err != nil {
		t.Fatal(err)
	}
	if _, hasPascal := got["AgentStatus"]; hasPascal {
		t.Fatalf("db.Run must serialize as snake_case, got PascalCase keys: %+v", got)
	}
	if got["agent_status"] != "blocked" || got["bot_id"] != "b1" {
		t.Fatalf("unexpected snake_case fields: agent_status=%v bot_id=%v", got["agent_status"], got["bot_id"])
	}
	if reason, ok := got["identity_recovery_reason"].(*string); !ok || reason == nil || *reason != "missing_instance_identity" {
		t.Fatalf("identity_recovery_reason=%v", got["identity_recovery_reason"])
	}
	if got["composer_unreadable"] != true || got["background_stuck"] != true {
		t.Fatalf("unexpected flags: %+v", got)
	}
	if got["blocked_reason"] != "permission" {
		t.Fatalf("blocked_reason=%v, want permission", got["blocked_reason"])
	}
	if aw, ok := got["agy_waiting"].(map[string]any); !ok || aw["tasks"] != 2 {
		t.Fatalf("agy_waiting=%v", got["agy_waiting"])
	}
	if kind, ok := got["turn_error_kind"].(*string); !ok || kind == nil || *kind != "quota" {
		t.Fatalf("turn_error_kind=%v", got["turn_error_kind"])
	}

	ctx := context.Background()
	store := openTestCoreStore(t, "")
	seedProjectBotConv(t, store, "p1", "/tmp/p1", "b1", "bot1", "claude", "user", nil, nil)
	shellPID := int64(10)
	herdrPort := shellHerdrWrapper{
		FakeHerdrPort: portstest.NewFakeHerdrPort(nil),
		shell:         ports.HerdrPaneShell{ShellPID: &shellPID},
	}
	hostRun := portstest.NewFakeHostRuntime(nil)
	hostRun.SetFence("local", ports.HostFence{HostID: "local", Generation: 1})
	hostRun.SetRunSession("run-1", "am")
	execPort := portstest.NewFakeHostExecPort(nil)
	script := psArgsCmd + "; echo '" + listenMark + "'; lsof -nP -iTCP -sTCP:LISTEN -Fp 2>/dev/null; true"
	execPort.SetExecResult(script, ports.ExecResult{
		Stdout: "  10 1 -zsh\n  20 10 /bin/zsh -c source /x/.claude/shell-snapshots/snapshot-zsh-1.sh\n  21 20 node dev\n" + listenMark + "\np21\n",
	})
	svc := Services(ctx, ServicesDeps{
		Store:    store,
		Herdr:    herdrPort,
		HostRun:  hostRun,
		HostExec: execPort,
	}, db.Run{ID: "run-1", BotID: "b1"}, "pane-1")
	if svc != 1 {
		t.Fatalf("Services=%d, want 1", svc)
	}
}

func TestAnyToInt64ReadsJSONNumbersLikeRustAsI64(t *testing.T) {
	for raw, want := range map[string]int64{
		"42":                  42,
		"-7":                  -7,
		"1.0":                 0,
		"1e3":                 0,
		"9223372036854775808": 0,
	} {
		v, err := serdejson.DecodeAny(raw)
		if err != nil {
			t.Fatalf("DecodeAny(%q): %v", raw, err)
		}
		if got := anyToInt64(v); got != want {
			t.Errorf("anyToInt64(%s) = %d, want %d", raw, got, want)
		}
	}
}
