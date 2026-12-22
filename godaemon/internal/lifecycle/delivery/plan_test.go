package delivery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	claudeEmpty = "──────\n❯ \n──────\n  ? for shortcuts\n"
	claudeDraft = "──────\n❯ half typed\n──────\n  ? for shortcuts\n"
	codexEmpty  = "• Done.\n\n\u001b[0m\u001b[1m\u001b[48;2;59;64;76m›\u001b[0m\u001b[48;2;59;64;76m \u001b[0m\u001b[2m\u001b[48;2;59;64;76mAsk Codex to do anything\u001b[0m\u001b[48;2;59;64;76m   \u001b[0m\n\n  gpt-5 · ~/project\n"
)

type autoClock struct {
	ports.Clock
	now int64
}

func (c *autoClock) MonoNow() ports.MonoTime { return ports.MonoTime(c.now) }
func (c *autoClock) Since(t ports.MonoTime) time.Duration {
	return time.Duration(c.now - int64(t))
}
func (c *autoClock) Sleep(_ context.Context, d time.Duration) error { c.now += int64(d); return nil }

type fakePane struct {
	screens []string
	reads   int
	cols    uint32
	colsOK  bool
	bound   bool
	readErr error
}

func (p *fakePane) ReadStyled(context.Context, string, string, uint32) (string, error) {
	if p.readErr != nil {
		return "", p.readErr
	}
	i := min(p.reads, len(p.screens)-1)
	p.reads++
	return p.screens[i], nil
}
func (p *fakePane) PaneSize(context.Context, string) (uint32, bool, error) {
	return p.cols, p.colsOK, nil
}
func (p *fakePane) AgentSessionBound(context.Context, string) bool { return p.bound }

type fakeHost struct {
	pane      Pane
	memo      bool
	typed     bool
	typedErr  error
	hostLocal bool
	hostErr   error
	allowed   bool
	home      string
}

func (h *fakeHost) PaneFor(context.Context, db.Run) (Pane, error) { return h.pane, nil }
func (h *fakeHost) PaneTypedMemo(ports.RunID) bool                { return h.memo }
func (h *fakeHost) PaneTyped(context.Context, ports.RunID) (bool, error) {
	return h.typed, h.typedErr
}
func (h *fakeHost) ProjectHostIsLocal(context.Context, string) (bool, error) {
	return h.hostLocal, h.hostErr
}
func (h *fakeHost) LocalTranscriptAllowed(context.Context, db.Bot, string) bool { return h.allowed }
func (h *fakeHost) CodexHome(context.Context, db.Bot) (string, bool)            { return h.home, h.home != "" }

type fakeStale bool

func (s fakeStale) PaneTargetStale(context.Context, Pane, db.Run) bool { return bool(s) }

type fakeNotices struct{ review, banner int }

func (n *fakeNotices) ObserveHookReview(context.Context, db.Run, string) { n.review++ }
func (n *fakeNotices) ObserveBanner(_ context.Context, _ db.Run, shown bool) {
	if shown {
		n.banner++
	}
}

type fakeResume struct{ err error }

func (r fakeResume) AcceptIfShown(context.Context, db.Run) error { return r.err }

type fakeCwd struct{ err error }

func (c fakeCwd) AnswerIfShown(context.Context, db.Run) (bool, error) { return true, c.err }

type fakeAgy struct {
	dialog string
	refuse string
}

func (a fakeAgy) BlockingDialog(string) (string, bool) { return a.dialog, a.dialog != "" }
func (a fakeAgy) Refuses(ports.RunID, string) (string, bool) {
	return a.refuse, a.refuse != ""
}

func runWithPane() db.Run {
	return db.Run{ID: "r1", PaneID: sp(" %1 ")}
}

func notAttemptedWith(t *testing.T, d *Delivered, reason string, retry bool) {
	t.Helper()
	if d == nil || d.Kind != NotAttempted || d.Reason != reason || d.Retry != retry {
		t.Fatalf("want NotAttempted(%s, retry=%v), got %+v", reason, retry, d)
	}
}

func TestAnEmptyClaudeBoxIsReadyAndADraftIsBusy(t *testing.T) {
	s := Services{}
	eq(t, s.ComposerReady(context.Background(), runWithPane(), "claude", claudeEmpty) == nil, true, "empty")
	notAttemptedWith(t, s.ComposerReady(context.Background(), runWithPane(), "claude", claudeDraft), "composer_busy", true)
	notAttemptedWith(t, s.ComposerReady(context.Background(), runWithPane(), "claude", "garbage"), "composer_unreadable", true)
}

func TestCodexSecuritySurfacesBlockTypingAndAreReportedToTheObserver(t *testing.T) {
	n := &fakeNotices{}
	s := Services{Notices: n}
	ctx := context.Background()
	notAttemptedWith(t, s.ComposerReady(ctx, runWithPane(), "codex", fixture(t, "codex-0.159.3-security-setup-banner.txt")), CodexBannerReason, true)
	eq(t, n.banner, 1, "banner observed")
	notAttemptedWith(t, s.ComposerReady(ctx, runWithPane(), "codex", fixture(t, "codex-0.169.1-hooks-review.txt")), CodexHookReviewReason, true)
	eq(t, n.review, 1, "review observed")
	notAttemptedWith(t, s.ComposerReady(ctx, runWithPane(), "codex", "• Working\n\n  Queued follow-up inputs\n  ↳ next\n\n› \n  gpt-5 · ~/p\n"), "composer_busy", true)
	eq(t, s.ComposerReady(ctx, runWithPane(), "codex", codexEmpty) == nil, true, "empty codex")
}

func TestAnUnwiredCollaboratorMakesTheBoxUnreadyInsteadOfTyping(t *testing.T) {
	ctx := context.Background()
	notAttemptedWith(t, Services{}.ComposerReady(ctx, runWithPane(), "codex", codexEmpty), "composer_unreadable", true)
	notAttemptedWith(t, Services{}.ComposerReady(ctx, runWithPane(), "agy", "anything"), "composer_unreadable", true)
	notAttemptedWith(t, Services{AgyScreen: fakeAgy{}}.ComposerReady(ctx, runWithPane(), "agy", "anything"), "composer_unreadable", true)
	cold := fixture(t, "claude-2.1.304-cold-resume-unsent-synthetic.txt")
	s := Services{}
	notAttemptedWith(t, s.ComposerReady(ctx, runWithPane(), "claude", cold), ClaudeResumePendingReason, true)
	notAttemptedWith(t, s.ComposerReady(ctx, runWithPane(), "codex", fixture(t, "codex-0.172-cwd-fork-prompt.txt")), CodexCwdPromptReason, true)
}

func TestTheColdResumeMenuIsAcceptedThenTheScreenIsReread(t *testing.T) {
	ctx := context.Background()
	cold := fixture(t, "claude-2.1.304-cold-resume-unsent-synthetic.txt")
	pane := &fakePane{screens: []string{claudeEmpty}}
	s := Services{Resume: fakeResume{}, Host: &fakeHost{pane: pane}}
	eq(t, s.ComposerReady(ctx, runWithPane(), "claude", cold) == nil, true, "accepted")
	s.Resume = fakeResume{err: errors.New("moved")}
	notAttemptedWith(t, s.ComposerReady(ctx, runWithPane(), "claude", cold), ClaudeResumePendingReason, true)
}

func TestAnAgyDialogOrARefusalNamesItsOwnRetryableReason(t *testing.T) {
	ctx := context.Background()
	s := Services{AgyScreen: fakeAgy{dialog: "agy_login_dialog"}, AgyInsert: fakeAgy{}}
	notAttemptedWith(t, s.ComposerReady(ctx, runWithPane(), "agy", "x"), "agy_login_dialog", true)
	s = Services{AgyScreen: fakeAgy{}, AgyInsert: fakeAgy{refuse: "agy_busy"}}
	notAttemptedWith(t, s.ComposerReady(ctx, runWithPane(), "agy", "x"), "agy_busy", true)
}

func TestTheCwdPromptIsAnsweredThenTheScreenIsReread(t *testing.T) {
	ctx := context.Background()
	fork := fixture(t, "codex-0.172-cwd-fork-prompt.txt")
	pane := &fakePane{screens: []string{codexEmpty}}
	s := Services{Notices: &fakeNotices{}, CwdPrompt: fakeCwd{}, Host: &fakeHost{pane: pane}}
	eq(t, s.ComposerReady(ctx, runWithPane(), "codex", fork) == nil, true, "answered and closed")
	pane.reads, pane.screens = 0, []string{fork}
	notAttemptedWith(t, s.ComposerReady(ctx, runWithPane(), "codex", fork), CodexCwdPromptReason, true)
	s.CwdPrompt = fakeCwd{err: errors.New("moved")}
	notAttemptedWith(t, s.ComposerReady(ctx, runWithPane(), "codex", fork), CodexCwdPromptReason, true)
}

func newPlanServices(h *fakeHost) Services {
	return Services{Clock: &autoClock{}, Files: localfs.New(), Host: h, DeadPanes: fakeStale(false), Notices: &fakeNotices{}}
}

func TestPlanDeliveryRefusesWithoutAPaneOrWithAStalePane(t *testing.T) {
	ctx := context.Background()
	h := &fakeHost{hostLocal: true}
	s := newPlanServices(h)
	_, d := s.PlanDelivery(ctx, &fakePane{}, db.Run{ID: "r1"}, db.Bot{Kind: "claude"}, "hi", false, false)
	notAttemptedWith(t, d, "no_pane_to_type_into", true)
	s.DeadPanes = fakeStale(true)
	_, d = s.PlanDelivery(ctx, &fakePane{}, runWithPane(), db.Bot{Kind: "claude"}, "hi", false, false)
	notAttemptedWith(t, d, "pane_reused", false)
	s.DeadPanes = nil
	_, d = s.PlanDelivery(ctx, &fakePane{}, runWithPane(), db.Bot{Kind: "claude"}, "hi", false, false)
	notAttemptedWith(t, d, "host_unreadable", true)
}

func TestPlanDeliveryUsesAgentPromptOnlyWhenNothingForcesTyping(t *testing.T) {
	ctx := context.Background()
	h := &fakeHost{hostLocal: true}
	s := newPlanServices(h)
	pane := &fakePane{bound: true, screens: []string{claudeEmpty}}
	plan, d := s.PlanDelivery(ctx, pane, runWithPane(), db.Bot{Kind: "grok"}, "hi", false, false)
	eq(t, d == nil && plan.Kind == PlanAgentPrompt && plan.Target == "%1", true, "agent prompt")
	plan, d = s.PlanDelivery(ctx, pane, runWithPane(), db.Bot{Kind: "claude"}, "hi", false, false)
	eq(t, d == nil && plan.Kind == PlanType, true, "fresh claude is typed")

	h.typed = true
	plan, _ = s.PlanDelivery(ctx, pane, runWithPane(), db.Bot{Kind: "claude"}, "hi", false, false)
	eq(t, plan.Kind, PlanType, "typed pane stays typed")
	h.typed, h.typedErr = false, errors.New("db")
	plan, _ = s.PlanDelivery(ctx, pane, runWithPane(), db.Bot{Kind: "claude"}, "hi", false, false)
	eq(t, plan.Kind, PlanType, "unreadable flag assumes typing")
	h.typedErr = nil

	plan, _ = s.PlanDelivery(ctx, pane, runWithPane(), db.Bot{Kind: "claude"}, "hi", true, false)
	eq(t, plan.Kind, PlanType, "force pane")
	run := runWithPane()
	run.ResumeOutcome = sp("resumed")
	plan, _ = s.PlanDelivery(ctx, pane, run, db.Bot{Kind: "claude"}, "hi", false, false)
	eq(t, plan.Kind, PlanType, "resumed claude")
	pane.screens = []string{codexEmpty}
	for _, text := range []string{"cost $5", "ping @bob", "/model"} {
		plan, _ = s.PlanDelivery(ctx, pane, runWithPane(), db.Bot{Kind: "codex"}, text, false, true)
		eq(t, plan.Kind, PlanType, "guarded codex paste "+text)
	}
	pane.bound = false
	pane.screens = []string{claudeEmpty}
	plan, _ = s.PlanDelivery(ctx, pane, runWithPane(), db.Bot{Kind: "claude"}, "hi", false, false)
	eq(t, plan.Kind, PlanType, "unbound agent")
}

func TestPlanDeliveryTypesWithTheChosenProofAndNeverGuessesTheHost(t *testing.T) {
	ctx := context.Background()
	h := &fakeHost{hostLocal: false}
	s := newPlanServices(h)
	pane := &fakePane{screens: []string{claudeEmpty}, cols: 80, colsOK: true}
	plan, d := s.PlanDelivery(ctx, pane, runWithPane(), db.Bot{Kind: "claude"}, "hello", false, false)
	eq(t, d == nil && plan.Kind == PlanType && plan.Pane == "%1" && plan.Submit == SubmitEnter, true, "typed plan")
	eq(t, plan.Proof.Kind, ProofEchoRow, "remote one-liner uses the echo row")
	h.hostErr = errors.New("db")
	_, d = s.PlanDelivery(ctx, pane, runWithPane(), db.Bot{Kind: "claude"}, "hello", false, false)
	notAttemptedWith(t, d, "host_unreadable", true)
}

func TestPlanDeliveryDropsADisallowedLocalTranscriptAndFallsBack(t *testing.T) {
	ctx := context.Background()
	log := writeLog(t, "{}")
	h := &fakeHost{hostLocal: true, allowed: false}
	s := newPlanServices(h)
	pane := &fakePane{screens: []string{claudeEmpty}, cols: 80, colsOK: true}
	run := runWithPane()
	run.TranscriptPath, run.NativeSessionID = &log, sp("s1")
	plan, d := s.PlanDelivery(ctx, pane, run, db.Bot{Kind: "claude", InjectHooks: 1}, "hello", true, false)
	eq(t, d == nil && plan.Proof.Kind == ProofEchoRow, true, "disallowed path falls to the echo row")
	h.allowed = true
	plan, _ = s.PlanDelivery(ctx, pane, run, db.Bot{Kind: "claude", InjectHooks: 1}, "hello", true, false)
	eq(t, plan.Proof.Kind, ProofTranscript, "allowed path is the proof")
}

func TestPlanDeliveryRereadsAnUnreadableBoxForAWhileThenGivesUp(t *testing.T) {
	ctx := context.Background()
	h := &fakeHost{hostLocal: false}
	s := newPlanServices(h)
	pane := &fakePane{screens: []string{"blank", "blank", claudeEmpty}, cols: 80, colsOK: true}
	plan, d := s.PlanDelivery(ctx, pane, runWithPane(), db.Bot{Kind: "claude"}, "hello", true, false)
	eq(t, d == nil && plan.Kind == PlanType, true, "recovered")
	eq(t, pane.reads, 3, "two rereads")

	pane = &fakePane{screens: []string{"blank"}, cols: 80, colsOK: true}
	_, d = s.PlanDelivery(ctx, pane, runWithPane(), db.Bot{Kind: "claude"}, "hello", true, false)
	notAttemptedWith(t, d, "composer_unreadable", true)
	eq(t, pane.reads, 9, "initial read plus eight polls in 1.6s")

	pane = &fakePane{readErr: errors.New("gone")}
	_, d = s.PlanDelivery(ctx, pane, runWithPane(), db.Bot{Kind: "claude"}, "hello", true, false)
	notAttemptedWith(t, d, "composer_unreadable", true)
}

func TestARefusedPlanIsTheZeroPlanAndNeverAnAgentPrompt(t *testing.T) {
	eq(t, Plan{}.Kind, PlanNone, "zero value")
	eq(t, PlanNone != PlanAgentPrompt && PlanNone != PlanType, true, "distinct")
	h := &fakeHost{hostLocal: true}
	s := newPlanServices(h)
	plan, d := s.PlanDelivery(context.Background(), &fakePane{}, db.Run{ID: "r1"}, db.Bot{Kind: "claude"}, "hi", false, false)
	eq(t, d != nil, true, "refused")
	eq(t, plan.Kind, PlanNone, "refused plan is PlanNone")
	eq(t, plan.SubmittingWith(SubmitSendNow).Kind, PlanNone, "submitting_with leaves it alone")
}
