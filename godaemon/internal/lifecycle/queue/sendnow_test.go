package queue

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func status(v string) *string {
	return ptr(`{"version":"` + v + ` (Claude Code)","model_name":"Opus"}`)
}

type verdict struct {
	mode    Mode
	refusal Refusal
}

func gate(kind string, statusJSON *string, running string, on, launched bool) verdict {
	var v *string
	if running != "" {
		v = &running
	}
	mode, refusal := Gate(kind, statusJSON, v, on, launched)
	return verdict{mode, refusal}
}

func ok(m Mode) verdict    { return verdict{mode: m} }
func no(r Refusal) verdict { return verdict{refusal: r} }
func eq(t *testing.T, got, want verdict) {
	t.Helper()
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestTheSendNowKeyStartsAtTheVersionThatShippedIt(t *testing.T) {
	for v, want := range map[string]Refusal{"2.1.275": Allowed, "2.1.280": Allowed, "2.2.0": Allowed, "2.1.274": CliTooOld, "2.1.9": CliTooOld} {
		if got := Supported("claude", status(v)); got != want {
			t.Fatal(v, got)
		}
	}
}

func TestOnlyClaudeHasTheKey(t *testing.T) {
	for _, kind := range []string{"codex", "grok", "shell"} {
		if Supported(kind, status("2.1.275")) != UnsupportedKind {
			t.Fatal(kind)
		}
	}
}

func TestAnUnknownVersionIsNeverAssumedNewEnough(t *testing.T) {
	for _, s := range []*string{nil, ptr("{}"), ptr("not json"), ptr(`{"version":"unknown"}`)} {
		if Supported("claude", s) != VersionUnknown {
			t.Fatal(s)
		}
	}
}

func TestEveryRefusalSaysWhyInBothForms(t *testing.T) {
	for r := UnsupportedKind; r <= AgyWaitingOnBackground; r++ {
		if !strings.HasPrefix(r.Code(), "send_now_") || r.Message() == "" {
			t.Fatal(r)
		}
	}
	if !strings.Contains(CliTooOld.Message(), SendNowMinVersion) || !strings.Contains(CodexTooOld.Message(), CodexMinVersion) || !strings.Contains(CodexRestartNeeded.Message(), "重啟這顆 bot") {
		t.Fatal("message")
	}
}

func TestCodexSteersOnlyWithTheCanaryOnAndANewEnoughVersion(t *testing.T) {
	g := func(on bool, v string) verdict { return gate("codex", nil, v, on, true) }
	eq(t, g(false, "0.159.0"), no(UnsupportedKind))
	eq(t, g(false, ""), no(UnsupportedKind))
	for _, v := range []string{"0.159.0", "0.159.1", "0.160.0"} {
		eq(t, g(true, v), ok(CodexSteer))
	}
	eq(t, g(true, "0.158.9"), no(CodexTooOld))
	eq(t, g(true, "0.155.1"), no(CodexTooOld))
	eq(t, g(true, ""), no(CodexVersionUnknown))
	eq(t, g(true, "garbage"), no(CodexVersionUnknown))
}

func TestACodexRunLaunchedWithoutTheFlagNeedsARestartOnlyWhileTheCanaryIsOn(t *testing.T) {
	for _, v := range []string{"0.164.0", "0.158.0", ""} {
		eq(t, gate("codex", nil, v, true, false), no(CodexRestartNeeded))
		eq(t, gate("codex", nil, v, false, false), no(UnsupportedKind))
		eq(t, gate("codex", nil, v, false, true), no(UnsupportedKind))
	}
	eq(t, gate("codex", nil, "0.164.0", true, true), ok(CodexSteer))
}

func TestAgySteersOnlyWithTheFlagALaunchedRunAndANewEnoughVersion(t *testing.T) {
	g := func(on, launched bool, v string) verdict { return gate("agy", nil, v, on, launched) }
	eq(t, g(false, true, "1.5.25"), no(UnsupportedKind))
	eq(t, g(false, false, ""), no(UnsupportedKind))
	eq(t, g(true, false, "1.5.25"), no(AgyRestartNeeded))
	for _, v := range []string{"1.5.25", "1.5.25.1", "1.5.26"} {
		eq(t, g(true, true, v), ok(AgySteer))
	}
	eq(t, g(true, true, "1.5.24"), no(AgyTooOld))
	eq(t, g(true, true, "1.4.7"), no(AgyTooOld))
	eq(t, g(true, true, ""), no(AgyVersionUnknown))
	eq(t, g(true, true, "garbage"), no(AgyVersionUnknown))
	if !strings.Contains(AgyTooOld.Message(), AgyMinVersion) || !strings.Contains(AgyRestartNeeded.Message(), "--settings") {
		t.Fatal("message")
	}
}

func TestClaudeSteersFrom2_1_281AndKeepsTheInterruptBeforeIt(t *testing.T) {
	g := func(v string) verdict { return gate("claude", status(v), "", false, false) }
	eq(t, g("2.1.274"), no(CliTooOld))
	eq(t, g("2.1.275"), ok(ClaudeKey))
	eq(t, g("2.1.280"), ok(ClaudeKey))
	for _, v := range []string{"2.1.281", "2.1.336", "2.2.0"} {
		eq(t, g(v), ok(ClaudeSteer))
	}
	eq(t, gate("claude", nil, "", false, false), no(VersionUnknown))
	eq(t, gate("claude", ptr("{}"), "", true, true), no(VersionUnknown))
}

func TestTheCodexFlagChangesNothingForOtherKinds(t *testing.T) {
	for _, on := range []bool{false, true} {
		for _, launched := range []bool{false, true} {
			eq(t, gate("claude", status("2.1.275"), "0.159.0", on, launched), ok(ClaudeKey))
			eq(t, gate("claude", status("2.1.336"), "0.159.0", on, launched), ok(ClaudeSteer))
			eq(t, gate("claude", status("2.1.274"), "", on, launched), no(CliTooOld))
			for _, kind := range []string{"grok", "shell"} {
				eq(t, gate(kind, nil, "0.159.0", on, launched), no(UnsupportedKind))
			}
		}
	}
}

func TestQueuedScreenHints(t *testing.T) {
	if !ScreenHasQueued("● Bash(sleep 600)\n  ⎿  Running…\n\n  Press up to edit queued messages\n╭────╮") || ScreenHasQueued("● Bash(sleep 600)\n╭────╮") || ScreenHasQueued("") {
		t.Fatal("queued")
	}
	if !ScreenOffersSendNow("❯ 補充\n  ctrl+enter to send now\n") || ScreenOffersSendNow("❯ Press up to edit queued messages") {
		t.Fatal("hint")
	}
}

type pane struct {
	screen string
	sent   []string
}

func (p *pane) ClientForRun(context.Context, db.Run) (RunClient, error) { return "c", nil }
func (p *pane) ReadVisible(context.Context, RunClient, string, int) (string, error) {
	return p.screen, nil
}
func (p *pane) ExecutionTarget(context.Context, RunClient, db.Run, db.Bot) (string, error) {
	return "target", nil
}
func (p *pane) AgentSendKeys(_ context.Context, _ RunClient, _ string, keys []string) error {
	p.sent = append(p.sent, keys...)
	return nil
}

func TestSendQueuedNowOnlyPressesWhenSomethingIsQueued(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET status_json=?", *status("2.1.300"))
	p := &pane{screen: "idle"}
	var conflict *ConflictError
	if err := e.s.SendQueuedNow(context.Background(), p, "b", nil); !errors.As(err, &conflict) || conflict.Reason != "nothing_queued" || p.sent != nil {
		t.Fatal(err)
	}
	if err := e.s.SendQueuedNow(context.Background(), p, "b", ptr("other")); !errors.As(err, &conflict) || conflict.Reason != "run mismatch" {
		t.Fatal(err)
	}
	p.screen = "Press up to edit queued messages"
	if err := e.s.SendQueuedNow(context.Background(), p, "b", ptr("r")); err != nil || !slices.Equal(p.sent, []string{"ctrl+x", "ctrl+s"}) {
		t.Fatal(err, p.sent)
	}
	e.exec("UPDATE runs SET status_json=NULL")
	p.sent = nil
	if err := e.s.SendQueuedNow(context.Background(), p, "b", nil); !errors.As(err, &conflict) || conflict.Reason != "send_now_unsupported" || p.sent != nil {
		t.Fatal(err)
	}
	guard, free := e.locks.TryLockBot("b")
	if !free {
		t.Fatal("lock leaked")
	}
	guard.Unlock()
}

type sendFake struct {
	typing    Typing
	typingErr error
	keys      []error
	landed    []Landed
	retry     bool
	confirm   Delivered
	confirmed error
	commit    error
	settled   error
	owes      bool
	presses   int
	log       []string
}

func (s *sendFake) PrepareDelivery(context.Context, RunClient, db.Run, db.Bot, string, Plan, bool) (Ready, *Delivered) {
	return "ready", nil
}
func (s *sendFake) TypeDeliveryText(context.Context, RunClient, db.Run, db.Bot, string, Ready) (Typing, error) {
	return s.typing, s.typingErr
}
func (s *sendFake) PressSubmit(context.Context, RunClient, Typed) error {
	s.presses++
	return s.keys[s.presses-1]
}
func (s *sendFake) RetrySubmitReady(context.Context, RunClient, string, string, Typed) (bool, error) {
	return s.retry, nil
}
func (s *sendFake) SendNowLanded(context.Context, RunClient, db.Run, db.Bot, string, Typed) Landed {
	return s.landed[s.presses-1]
}
func (s *sendFake) ConfirmSendNow(context.Context, RunClient, db.Run, db.Bot, string, Typed) (Delivered, error) {
	return s.confirm, s.confirmed
}

type shown struct{}

func (shown) Shows(context.Context) bool { return true }

func (s *sendFake) SentProofOf(Typed, string) SentProof { return shown{} }
func (s *sendFake) UnconfirmedSendNow(ports.BotID, ports.RunID, ports.TurnID, SentProof) {
	s.log = append(s.log, "unconfirmed")
}
func (s *sendFake) SendNowInterrupted(context.Context, ports.BotID, ports.RunID, ports.TurnID, ports.TurnID) error {
	s.log = append(s.log, "interrupted")
	return s.commit
}
func (s *sendFake) OweDelivery(ports.BotID, ports.TurnID, *DeliveryRecord, string) {
	s.log = append(s.log, "owe")
}
func (s *sendFake) SettleLocked(_ context.Context, _ ports.BotID, evidence stop.Evidence) error {
	if evidence != stop.EvidenceNothing {
		return errBoom
	}
	return s.settled
}
func (s *sendFake) Owes(ports.BotID, ports.TurnID) bool { return s.owes }

func TestTheInterruptedTurnIsOnlyClosedOnceTheKeyIsKnownToWork(t *testing.T) {
	typed := Typing{Typed: "typed"}
	lost := errBoom
	refused := &herdr.HerdrError{Code: "nope"}
	for _, c := range []struct {
		name    string
		f       sendFake
		kind    SendNowKind
		reason  string
		presses int
		log     []string
	}{
		{"key ok", sendFake{typing: typed, keys: []error{nil}}, SendNowInterrupted, "", 1, []string{"interrupted"}},
		{"typing refused", sendFake{typingErr: refused}, SendNowNotAttempted, "", 0, nil},
		{"typing unanswered", sendFake{typingErr: lost}, SendNowNotSent, "typing_unanswered", 0, nil},
		{"submitted early", sendFake{typing: Typing{Done: Delivered{Kind: Submitted}}}, SendNowUnknown, "submitted_before_key", 0, []string{"unconfirmed"}},
		{"not in box", sendFake{typing: Typing{Done: Delivered{Kind: Unproven}}}, SendNowNotSent, "typed_but_not_in_box", 0, nil},
		{"key refused", sendFake{typing: typed, keys: []error{refused}}, SendNowNotSent, "herdr_refused_key", 1, nil},
		{"key retried", sendFake{typing: typed, keys: []error{lost, nil}, landed: []Landed{{Kind: LandedNo}}, retry: true}, SendNowInterrupted, "", 2, []string{"interrupted"}},
		{"key never lands", sendFake{typing: typed, keys: []error{lost, lost}, landed: []Landed{{Kind: LandedNo}, {Kind: LandedNo}}, retry: true}, SendNowNotSent, "key_did_not_land", 2, nil},
		{"composer unconfirmed", sendFake{typing: typed, keys: []error{lost}, landed: []Landed{{Kind: LandedNo}}}, SendNowUnknown, "retry_composer_unconfirmed", 1, []string{"unconfirmed"}},
		{"key unanswered", sendFake{typing: typed, keys: []error{lost}, landed: []Landed{{Kind: LandedUnknown}}}, SendNowUnknown, "key_unanswered", 1, []string{"unconfirmed"}},
		{"commit settled later", sendFake{typing: typed, keys: []error{nil}, commit: lost}, SendNowInterrupted, "", 1, []string{"interrupted", "owe"}},
		{"commit still owed", sendFake{typing: typed, keys: []error{nil}, commit: lost, owes: true}, SendNowUncommitted, "", 1, []string{"interrupted", "owe"}},
	} {
		e := newEnv(t)
		guard, _ := e.locks.LockBot(context.Background(), "b")
		f := c.f
		out, err := SendNow{Services: &f, Interruption: &f}.Deliver(context.Background(), guard, "c", db.Run{ID: "r"}, db.Bot{ID: "b"}, "x", nil, db.Turn{ID: "old"}, "new")
		guard.Unlock()
		if err != nil || out.Kind != c.kind || out.Reason != c.reason || f.presses != c.presses || !slices.Equal(f.log, c.log) {
			t.Fatal(c.name, out, err, f.presses, f.log)
		}
	}
}

func TestSteerNeverClosesTheRunningTurn(t *testing.T) {
	typed := Typing{Typed: "typed"}
	for _, c := range []struct {
		name string
		f    sendFake
		want Delivered
	}{
		{"unproven becomes unverified", sendFake{typing: typed, keys: []error{nil}, confirm: Delivered{Kind: Unproven, Reason: "not_proven_submitted"}}, Delivered{Kind: Unverified}},
		{"confirm failed", sendFake{typing: typed, keys: []error{nil}, confirmed: errBoom}, Delivered{Kind: Unproven, Reason: "send_now_unconfirmed"}},
		{"typing refused", sendFake{typingErr: &herdr.HerdrError{}}, Delivered{Kind: NotAttempted, Reason: "pane_send_refused", Retry: true}},
		{"typing unanswered", sendFake{typingErr: errBoom}, Delivered{Kind: Unproven, Reason: "typing_unanswered"}},
		{"key refused", sendFake{typing: typed, keys: []error{&herdr.HerdrError{}}}, Delivered{Kind: NotAttempted, Reason: "herdr_refused_key", Retry: true, InBox: true}},
		{"key unknown", sendFake{typing: typed, keys: []error{errBoom}, landed: []Landed{{Kind: LandedUnknown}}}, Delivered{Kind: Unproven, Reason: "key_unanswered"}},
		{"submitted early", sendFake{typing: Typing{Done: Delivered{Kind: Submitted}}}, Delivered{Kind: Unproven, Reason: "submitted_before_key"}},
	} {
		e := newEnv(t)
		guard, _ := e.locks.LockBot(context.Background(), "b")
		f := c.f
		got, err := SendNow{Services: &f, Interruption: &f}.SteerDelivery(context.Background(), guard, "c", db.Run{ID: "r"}, db.Bot{ID: "b"}, "x", nil)
		guard.Unlock()
		if err != nil || got != c.want || f.log != nil {
			t.Fatal(c.name, got, err, f.log)
		}
	}
	other := newEnv(t)
	guard, _ := other.locks.LockBot(context.Background(), "someone-else")
	defer guard.Unlock()
	if _, err := (SendNow{}).SteerDelivery(context.Background(), guard, "c", db.Run{}, db.Bot{ID: "b"}, "x", nil); !errors.Is(err, ErrBotLockNotHeld) {
		t.Fatal(err)
	}
}
