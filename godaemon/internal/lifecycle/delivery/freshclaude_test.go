package delivery

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	freshText    = "Reply with PONG please"
	bootScreen   = "$ claude --dangerously-skip-permissions\n"
	choiceDialog = "Do you want to make this change?\n❯ 1. Yes\n  2. No\n\nEnter to confirm · Esc to cancel\n"
)

type wallClock struct {
	*autoClock
	base     time.Time
	cancelAt time.Duration
	cancel   context.CancelFunc
}

func (c wallClock) Now() time.Time { return c.base.Add(time.Duration(c.now)) }

func (c wallClock) Sleep(ctx context.Context, d time.Duration) error {
	if c.cancel != nil && time.Duration(c.now) >= c.cancelAt {
		c.cancel()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.autoClock.Sleep(ctx, d)
}

type bootingPane struct {
	*livePane
	clock   *autoClock
	drawnAt time.Duration
	before  string
}

func (p bootingPane) ReadStyled(ctx context.Context, pane, source string, lines uint32) (string, error) {
	if time.Duration(p.clock.now) < p.drawnAt {
		return p.before, nil
	}
	return p.livePane.ReadStyled(ctx, pane, source, lines)
}

type statFails struct {
	ports.LocalFS
	err error
}

func (f statFails) Stat(context.Context, string) (fs.FileInfo, error) { return nil, f.err }

type fresh struct {
	*liveRig
	clock *autoClock
	wall  wallClock
	path  string
}

func freshClaude(t *testing.T, age time.Duration) fresh {
	t.Helper()
	lp := wide("claude")
	lp.bound = true
	r := newRig(t, lp)
	r.host.typed = false
	path := r.withTranscript(t)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	lp.onKey = func(_ *livePane, key string) bool {
		if key == "enter" {
			if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		return false
	}
	clock := &autoClock{}
	base := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	wall := wallClock{autoClock: clock, base: base}
	r.s.Clock = wall
	r.run.StartedAt = base.Add(-age).Format(time.RFC3339)
	return fresh{liveRig: r, clock: clock, wall: wall, path: path}
}

func (f fresh) untouched(t *testing.T) {
	t.Helper()
	eq(t, f.lp.count("pane.send_text"), 0, "nothing pasted")
	eq(t, f.lp.count("pane.send_keys"), 0, "no key pressed")
	eq(t, f.lp.count("agent.prompt"), 0, "no agent.prompt")
}

func (f fresh) sentOnce(t *testing.T, d Delivered, pastes int) {
	t.Helper()
	eq(t, d, Delivered{Kind: Submitted}, "proven")
	eq(t, f.lp.count("agent.prompt"), 0, "no agent.prompt")
	eq(t, f.lp.count("pane.send_text"), pastes, "pastes")
	eq(t, len(f.lp.keys), 1, "one submit key")
	got := f.lp.received(t)
	eq(t, len(got) == 1 && got[0] == freshText, true, "received once")
}

func TestAFreshClaudeRunIsTypedAndProvenByATranscriptThatDoesNotExistYet(t *testing.T) {
	f := freshClaude(t, 4*time.Second)
	plan := f.plan(t, freshText)
	eq(t, plan.Kind, PlanType, "typed")
	eq(t, plan.Proof.Kind == ProofTranscript && plan.Proof.AbsentAtBaseline, true, "absent transcript proof")
	f.sentOnce(t, f.execute(t, freshText, plan), 1)
}

func TestAFreshClaudeBoxDrawnAfterFourSecondsGetsThePromptOnce(t *testing.T) {
	f := freshClaude(t, time.Second)
	pane := bootingPane{livePane: f.lp, clock: f.clock, drawnAt: 4 * time.Second, before: bootScreen}
	d, err := f.s.DeliverPrompt(context.Background(), pane, f.run, f.bot, freshText, false, false)
	if err != nil {
		t.Fatal(err)
	}
	f.sentOnce(t, d, 1)
}

func TestABoxThatIsNeverDrawnRefusesAfterABoundedWaitThatDependsOnTheRunsAge(t *testing.T) {
	for _, c := range []struct {
		age  time.Duration
		want time.Duration
	}{{time.Second, youngRunReadyWait}, {youngRunAge, unreadableRetryWait}, {time.Hour, unreadableRetryWait}} {
		f := freshClaude(t, c.age)
		pane := bootingPane{livePane: f.lp, clock: f.clock, drawnAt: time.Hour, before: bootScreen}
		d, err := f.s.DeliverPrompt(context.Background(), pane, f.run, f.bot, freshText, false, false)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, d, not("composer_unreadable", true), "refused")
		eq(t, time.Duration(f.clock.now), c.want, "waited")
		f.untouched(t)
	}
}

func TestADialogOrADraftOnAYoungRunRefusesAtOnce(t *testing.T) {
	for screen, reason := range map[string]string{choiceDialog: "composer_unreadable", claudeDraft: "composer_busy"} {
		f := freshClaude(t, time.Second)
		pane := bootingPane{livePane: f.lp, clock: f.clock, drawnAt: time.Hour, before: screen}
		d, err := f.s.DeliverPrompt(context.Background(), pane, f.run, f.bot, freshText, false, false)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, d, not(reason, true), "refused")
		eq(t, f.clock.now, int64(0), "no waiting")
		f.untouched(t)
	}
}

func TestACancelledContextEndsTheColdStartWait(t *testing.T) {
	f := freshClaude(t, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.wall.cancel, f.wall.cancelAt = cancel, time.Second
	f.s.Clock = f.wall
	pane := bootingPane{livePane: f.lp, clock: f.clock, drawnAt: 4 * time.Second, before: bootScreen}
	d, err := f.s.DeliverPrompt(ctx, pane, f.run, f.bot, freshText, false, false)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, d, not("composer_unreadable", true), "refused")
	eq(t, time.Duration(f.clock.now), time.Second, "stopped at the cancel")
	f.untouched(t)
}

func TestAFirstPasteSwallowedByAFreshClaudeIsPastedOnceMoreAndSubmittedOnce(t *testing.T) {
	f := freshClaude(t, time.Second)
	f.lp.swallowText = true
	f.lp.afterTyped = func(lp *livePane) { lp.swallowText = false }
	f.sentOnce(t, f.deliver(t, freshText), 2)
}

func TestAnyOtherStatErrorOnAFreshTranscriptRefusesBeforeTyping(t *testing.T) {
	f := freshClaude(t, time.Second)
	files := f.s.Files
	f.s.Files = statFails{LocalFS: files, err: fs.ErrPermission}
	eq(t, f.deliver(t, freshText), not("transcript_unreadable", true), "refused at planning")
	f.untouched(t)

	f.s.Files = files
	plan := f.plan(t, freshText)
	f.s.Files = statFails{LocalFS: files, err: fs.ErrPermission}
	eq(t, f.execute(t, freshText, plan), not("transcript_unreadable", true), "refused before typing")
	f.untouched(t)
}

func TestOnlyAFileAbsentAtTheBaselineCountsAsZeroHits(t *testing.T) {
	f := freshClaude(t, time.Second)
	ctx := context.Background()
	plan := f.plan(t, freshText)
	n, err := f.s.Evidence(ctx, "claude", plan.Proof, 0, "", freshText)
	eq(t, n == 0 && err == nil, true, "still absent is zero hits")
	_, err = f.s.Evidence(ctx, "claude", Proof{Kind: ProofTranscript, Format: LogClaude, Path: f.path}, 0, "", freshText)
	eq(t, errors.Is(err, fs.ErrNotExist), true, "a file that vanished is an error")
	if err := os.WriteFile(f.path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ready, refused := f.s.PrepareDelivery(ctx, f.lp, f.run, f.bot, freshText, plan)
	eq(t, refused == nil && !ready.Proof.AbsentAtBaseline && ready.Offset == 3, true, "a file that appeared is an ordinary baseline")
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	existed := plan
	existed.Proof.AbsentAtBaseline = false
	_, refused = f.s.PrepareDelivery(ctx, f.lp, f.run, f.bot, freshText, existed)
	eq(t, *refused, not("transcript_unreadable", true), "gone before typing")
}

func TestAnUnprovenFreshPromptIsRememberedAtOffsetZeroAndNeverRetyped(t *testing.T) {
	f := freshClaude(t, time.Second)
	f.lp.onKey = nil
	f.lp.log = ""
	f.lp.hideEcho = true
	eq(t, f.deliver(t, freshText), unproven("not_proven_submitted"), "unknown")
	eq(t, f.lp.count("pane.send_text"), 1, "one paste")
	eq(t, len(f.lp.keys), 1, "one submit key")
	eq(t, len(f.late.noted), 1, "late proof remembered")
	p := f.late.noted[0]
	eq(t, p.Offset == 0 && p.Baseline == 0 && p.Proof.AbsentAtBaseline && p.Proof.Path == f.path, true, "offset zero on an absent file")
}

func TestAResumedClaudeAndOtherKindsKeepTheirProofAndRoute(t *testing.T) {
	f := freshClaude(t, time.Second)
	f.run.ResumeOutcome = sp("resumed")
	eq(t, f.plan(t, freshText).Proof.Kind, ProofEchoRow, "resumed with no file is not loosened")

	for kind, want := range map[string]PlanKind{
		"claude": PlanType, kinds.MuseClaude: PlanType, "muse": PlanType,
		"codex": PlanAgentPrompt, "agy": PlanAgentPrompt, "grok": PlanAgentPrompt,
	} {
		s := newPlanServices(&fakeHost{hostLocal: false})
		s.AgyScreen, s.AgyInsert = fakeAgy{}, fakeAgy{}
		screen := claudeEmpty
		if kind == "codex" {
			screen = codexEmpty
		}
		plan, refused := s.PlanDelivery(context.Background(), &fakePane{bound: true, screens: []string{screen}}, runWithPane(), db.Bot{Kind: kind}, "hi", false, false)
		if kind == "muse" {
			eq(t, refused != nil || plan.Kind == want, true, kind)
			continue
		}
		eq(t, refused == nil && plan.Kind == want, true, kind)
	}

	for _, kind := range []string{"codex", "agy"} {
		log := f.path + ".absent"
		proof, refused := ChooseProof(context.Background(), f.s.Files, ProofInputs{
			Kind: kind, HostIsLocal: true, FreshRun: true, SessionID: sp("s"), TranscriptPath: &log, WaitedForLog: true,
		}, "hi")
		eq(t, refused == nil && proof.Kind != ProofTranscript, true, kind+" proof is not loosened")
	}
}

func TestAFreshClaudeWithoutSessionStartStillRefusesALongPrompt(t *testing.T) {
	f := freshClaude(t, time.Second)
	f.run.TranscriptPath = nil
	eq(t, f.deliver(t, "first line\nsecond line"), not("transcript_not_ready", true), "refused")
	f.untouched(t)
}
