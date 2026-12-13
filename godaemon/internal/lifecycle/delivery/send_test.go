package delivery

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeTypist struct {
	box        string
	echoes     []string
	sent       []string
	keys       []string
	waits      []string
	prompts    []string
	waitHit    bool
	waitErr    error
	rows       *uint32
	dropSends  int
	eatEnters  int
	keepTail   int
	notCurrent bool
}

func (f *fakeTypist) ReadStyled(context.Context, string, string, uint32) (string, error) {
	var b strings.Builder
	for _, e := range f.echoes {
		b.WriteString("❯ " + e + "\n\n")
	}
	b.WriteString("──────\n❯ " + f.box + "\n──────\n  ? for shortcuts\n")
	return b.String(), nil
}
func (f *fakeTypist) PaneSize(context.Context, string) (uint32, bool, error) { return 80, true, nil }
func (f *fakeTypist) AgentSessionBound(context.Context, string) bool         { return true }
func (f *fakeTypist) SendText(_ context.Context, _, text string) error {
	f.sent = append(f.sent, text)
	if f.dropSends > 0 {
		f.dropSends--
		return nil
	}
	if f.keepTail > 0 {
		text = text[len(text)-f.keepTail:]
	}
	f.box += text
	return nil
}
func (f *fakeTypist) SendKeys(_ context.Context, _ string, keys []string) error {
	f.keys = append(f.keys, strings.Join(keys, " "))
	switch keys[0] {
	case "Enter":
		if f.eatEnters > 0 {
			f.eatEnters--
			return nil
		}
		f.echoes = append(f.echoes, f.box)
		f.box = ""
	case "ctrl+c":
		f.box = ""
	}
	return nil
}
func (f *fakeTypist) WaitForOutput(_ context.Context, _, _ string, _ uint32, needle string, _ time.Duration) (bool, error) {
	f.waits = append(f.waits, needle)
	return f.waitHit, f.waitErr
}
func (f *fakeTypist) ViewportRows(context.Context, string) (*uint32, error) { return f.rows, nil }
func (f *fakeTypist) Prompt(_ context.Context, _, text string, _ time.Duration) error {
	f.prompts = append(f.prompts, text)
	return nil
}
func (f *fakeTypist) Current(context.Context) bool { return !f.notCurrent }

type fakeMarker struct{ err error }

func (fakeMarker) RememberPaneTyped(ports.RunID)                     {}
func (m fakeMarker) SetPaneTyped(context.Context, ports.RunID) error { return m.err }

type fakeLate struct {
	cleared int
	noted   []LatePending
}

func (l *fakeLate) Clear(ports.RunID) { l.cleared++ }
func (l *fakeLate) Remember(_ context.Context, _ ports.RunID, p LatePending) error {
	l.noted = append(l.noted, p)
	return nil
}

type fakeGuard string

func (g fakeGuard) FinalAgentPromptGuard(context.Context, Typist, db.Run, db.Bot, string) (string, bool) {
	return string(g), g != ""
}

func sendServices(late *fakeLate) Services {
	s := newPlanServices(&fakeHost{})
	s.Marker = fakeMarker{}
	s.Late = late
	s.Guard = fakeGuard("")
	return s
}

func deliver(t *testing.T, s Services, f *fakeTypist, text string) Delivered {
	t.Helper()
	d, err := s.DeliverPrompt(context.Background(), f, runWithPane(), db.Bot{Kind: "claude"}, text, true, false)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestATypedPromptIsPressedOnceAndProvenByItsEchoRow(t *testing.T) {
	late := &fakeLate{}
	f := &fakeTypist{}
	d := deliver(t, sendServices(late), f, "hello there")
	eq(t, d.Kind, Submitted, "kind")
	eq(t, strings.Join(f.keys, ","), "Enter", "keys")
	eq(t, len(f.sent), 1, "one paste")
	eq(t, late.cleared, 1, "stale late proof cleared")
}

func TestAnEnterThatDidNotLandGetsExactlyOneMore(t *testing.T) {
	f := &fakeTypist{eatEnters: 1}
	d := deliver(t, sendServices(&fakeLate{}), f, "hello there")
	eq(t, d.Kind, Submitted, "kind")
	eq(t, strings.Join(f.keys, ","), "Enter,Enter", "keys")

	late := &fakeLate{}
	f = &fakeTypist{eatEnters: 9}
	d = deliver(t, sendServices(late), f, "hello there")
	eq(t, d, Delivered{Kind: Unproven, Reason: "still_in_box"}, "still stuck")
	eq(t, len(f.keys), 2, "never a third Enter")
	eq(t, len(late.noted), 0, "text still in the box is the nudge's job")
}

func TestAPasteThatNeverArrivedIsPastedOnceMore(t *testing.T) {
	f := &fakeTypist{dropSends: 1}
	d := deliver(t, sendServices(&fakeLate{}), f, "hello there")
	eq(t, d.Kind, Submitted, "kind")
	eq(t, len(f.sent), 2, "repasted")

	f = &fakeTypist{dropSends: 9}
	d = deliver(t, sendServices(&fakeLate{}), f, "hello there")
	eq(t, d, Delivered{Kind: Unproven, Reason: "nothing_typed"}, "gives up")
	eq(t, len(f.sent), 2, "at most one repaste")
	eq(t, len(f.keys), 0, "no Enter into an empty box")
}

func TestAClippedHeadIsClearedInsteadOfSent(t *testing.T) {
	rows := uint32(60)
	f := &fakeTypist{keepTail: 10, rows: &rows}
	d := deliver(t, sendServices(&fakeLate{}), f, "the head of this paste is lost here")
	eq(t, d, Delivered{Kind: NotAttempted, Reason: "paste_truncated", Retry: true}, "result")
	eq(t, strings.Join(f.keys, ","), "ctrl+c", "never Enter")
}

func TestABusyBoxTypesNothingAndSoDoesAnUnwritableFlag(t *testing.T) {
	f := &fakeTypist{box: "half typed"}
	d := deliver(t, sendServices(&fakeLate{}), f, "hello")
	eq(t, d, Delivered{Kind: NotAttempted, Reason: "composer_busy", Retry: true}, "busy")
	s := sendServices(&fakeLate{})
	s.Marker = fakeMarker{err: errors.New("db")}
	f.box = ""
	d = deliver(t, s, f, "hello")
	eq(t, d.Reason, "pane_typed_unwritable", "unwritable")
	eq(t, len(f.sent)+len(f.keys), 0, "no keystroke")
}

func TestTypingWaitsForTheEchoAndFallsBackToTheFixedSettle(t *testing.T) {
	for _, c := range []struct {
		hit  bool
		err  error
		cost time.Duration
	}{{true, nil, 0}, {false, nil, TypeSettleMS * time.Millisecond}, {false, errors.New("no method"), TypeSettleMS * time.Millisecond}} {
		s := sendServices(&fakeLate{})
		f := &fakeTypist{waitHit: c.hit, waitErr: c.err}
		before := s.Clock.MonoNow()
		if err := s.awaitTyped(context.Background(), f, "%1", "hello there"); err != nil {
			t.Fatal(err)
		}
		eq(t, s.Clock.Since(before), c.cost, "settle")
		eq(t, len(f.waits), 1, "waited")
	}
	f := &fakeTypist{}
	s := sendServices(&fakeLate{})
	if err := s.awaitTyped(context.Background(), f, "%1", strings.Repeat("a", FoldedPasteChars+1)); err != nil {
		t.Fatal(err)
	}
	eq(t, len(f.waits), 0, "folded paste skips the wait")
}

func TestTheAgentPromptRouteIsFencedAndHandsOver(t *testing.T) {
	ctx := context.Background()
	ready := Ready{Kind: PlanAgentPrompt, Target: "%1"}
	s := sendServices(&fakeLate{})
	for _, c := range []struct {
		guard      PromptGuard
		notCurrent bool
		want       string
	}{{fakeGuard("dialog_open"), false, "dialog_open"}, {fakeGuard(""), true, "host_changed"}, {nil, false, "host_unreadable"}} {
		s.Guard = c.guard
		f := &fakeTypist{notCurrent: c.notCurrent}
		d, err := s.TypePrepared(ctx, f, runWithPane(), db.Bot{Kind: "claude"}, "hi", ready)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, d.Reason, c.want, "reason")
		eq(t, len(f.prompts), 0, "nothing sent")
	}
	s.Guard = fakeGuard("")
	f := &fakeTypist{}
	d, _ := s.TypePrepared(ctx, f, runWithPane(), db.Bot{Kind: "claude"}, "hi", ready)
	eq(t, d.Kind, Handed, "handed")
	eq(t, len(f.prompts), 1, "sent")
	d, _ = s.TypePrepared(ctx, f, runWithPane(), db.Bot{Kind: "claude"}, "hi", Ready{})
	eq(t, d.Kind, NotAttempted, "zero Ready sends nothing")
	eq(t, len(f.prompts), 1, "still one")
}

func TestSendPiecesGuardAgyShortcutsAndCodexSlashLines(t *testing.T) {
	eq(t, strings.Join(SendPieces("agy", "?help"), "|"), "\x1b[200~?\x1b[201~|help", "agy")
	eq(t, strings.Join(SendPieces("agy", "?為何 x ≤ 5"), "|"), "\x1b[200~?為何 x ≤ 5\x1b[201~", "agy leading ? with non-ascii")
	eq(t, len(SendPieces("agy", "!")), 1, "lone char")
	eq(t, SendPieces("claude", "?help")[0], "?help", "claude")
	eq(t, SendPieces("codex", "/a\nb")[0], " /a\nb", "codex slash")
	eq(t, SendPieces("codex", "/model")[0], "/model", "one line")
}

const codexDraft = "這是隔離的測試。\n第二行 $AM_OUTBOX"
const codexDraftScreen = "› 這是隔離的測試。\n  第二行 $AM_OUTBOX\n\n  gpt-5 · /tmp/x\n"

func TestCodexCompletionMenusAreDetectedOnlyAboveTheLiveComposer(t *testing.T) {
	for _, popup := range []string{
		"no matches\n\n  \x1b[2menter insert · esc close\x1b[0m\n\n",
		"  Mentions\n  path\n  no matches\n\n  enter/tab insert · esc close · ↑/↓ select · ←/→ filter\n\n",
	} {
		eq(t, CodexCompletionOpen(popup+codexDraftScreen), true, popup)
	}
	eq(t, CodexCompletionOpen(codexDraftScreen), false, "plain draft")
	eq(t, ComposerStillHolds("codex", codexDraftScreen, codexDraft), true, "holds")
}

func TestAgySurveyAndShortcutScreens(t *testing.T) {
	survey := "How's the CLI experience so far?\n[1] Good [2] Fine [3] Bad\n[0] Skip\n? for shortcuts\n"
	eq(t, agyscreen.FeedbackSurveyOpen(survey), true, "open")
	eq(t, agyscreen.FeedbackSurveyOpen(survey+"> typed\n"), false, "scrolled past")
	help := "Keyboard shortcuts\n  a\nkeyboard: esc close\n"
	eq(t, agyscreen.ShortcutsHelpOpen(help), true, "help")
	eq(t, agyscreen.ShortcutsHelpOpen("Keyboard shortcuts\n"), false, "quoted")
	eq(t, ClaudeSurveyTakesDigits("codex", "1", ""), false, "claude only")
}

func TestOnlyATranscriptProofIsKeptAsASentProof(t *testing.T) {
	ctx := context.Background()
	log := writeLog(t, "")
	sent, ok := SentProofOf(Ready{Proof: Proof{Kind: ProofTranscript, Format: LogClaude, Path: log}}, "hi")
	eq(t, ok, true, "transcript")
	eq(t, sendServices(&fakeLate{}).Shows(ctx, sent), false, "not there yet")
	_, ok = SentProofOf(Ready{Proof: Proof{Kind: ProofEchoRow}}, "hi")
	eq(t, ok, false, "echo row scrolls away")
}
