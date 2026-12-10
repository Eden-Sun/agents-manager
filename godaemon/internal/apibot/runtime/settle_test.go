package runtime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type scriptStore struct {
	mu       sync.Mutex
	stores   []func() (runner.Outcome, error)
	probes   []func() (runner.Probe, error)
	current  func() (bool, error)
	stored   *core.Stored
	fenced   []core.Pending
	fenceErr error
	storeN   atomic.Int32
	probeN   atomic.Int32
	payloads []core.Payload
}

func (s *scriptStore) Store(_ context.Context, _ runner.TurnKey, _ core.AdapterIdentity, p core.Payload) (runner.Outcome, error) {
	s.mu.Lock()
	s.payloads = append(s.payloads, p)
	n := int(s.storeN.Add(1)) - 1
	s.mu.Unlock()
	if n >= len(s.stores) {
		return runner.Outcome{}, runner.ErrRetryable
	}
	return s.stores[n]()
}

func (s *scriptStore) Probe(context.Context, core.AdapterIdentity, core.Payload) (runner.Probe, error) {
	n := int(s.probeN.Add(1)) - 1
	if n >= len(s.probes) {
		return runner.Probe{Kind: runner.ProbeUnconfirmed}, nil
	}
	return s.probes[n]()
}

func (s *scriptStore) OwnerIsCurrent(context.Context, runner.TurnKey, core.AdapterIdentity) (bool, error) {
	if s.current == nil {
		return true, nil
	}
	return s.current()
}

func (s *scriptStore) Load(context.Context, core.AdapterIdentity) (*core.Stored, error) {
	return s.stored, nil
}

func (s *scriptStore) FenceStale(_ context.Context, item core.Pending) error {
	s.fenced = append(s.fenced, item)
	return s.fenceErr
}

func committedAt(rev int64) func() (runner.Outcome, error) {
	return func() (runner.Outcome, error) {
		return runner.Outcome{Committed: &runner.Committed{SessionRevision: rev}}, nil
	}
}

func fail(err error) func() (runner.Outcome, error) {
	return func() (runner.Outcome, error) { return runner.Outcome{}, err }
}

func ownerOf(s CompletionStore) *CompletionOwner {
	return &CompletionOwner{
		Store: s, Key: runner.TurnKey{BotID: "b", RunID: "r", TurnID: "t"}, Identity: cursorOf().Identity,
		Hooks: SettleHooks{Delay: func(int) time.Duration { return time.Millisecond }},
	}
}

func text(s string) *string { return &s }

func TestSettleCommitsOnTheFirstTryAndPublishesTheCursor(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	store := &scriptStore{stores: []func() (runner.Outcome, error){committedAt(7)}}
	commit := &SessionCommit{Runtime: g.rt, BotID: "b", Identity: cursorOf().Identity}
	got := g.rt.Settle(context.Background(), ownerOf(store), CompletionCompleted, text("hi"), commit)
	if got == nil || !got.Published || got.Committed.SessionRevision != 7 || got.Payload.Outcome() != core.JoinCompleted {
		t.Fatalf("%+v", got)
	}
	cur, ok := g.rt.SessionCursorOf("b")
	if !ok || cur.Revision != 7 {
		t.Fatalf("%+v", cur)
	}
}

func TestSettleDoesNotOverwriteANewerCursor(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	newer := cursorOf()
	newer.Revision = 99
	g.rt.PutSessionCursor(newer)
	store := &scriptStore{stores: []func() (runner.Outcome, error){committedAt(7)}}
	got := g.rt.Settle(context.Background(), ownerOf(store), CompletionCompleted, text("hi"), &SessionCommit{Runtime: g.rt, BotID: "b", Identity: cursorOf().Identity})
	if got == nil || got.Published {
		t.Fatalf("%+v", got)
	}
	if cur, _ := g.rt.SessionCursorOf("b"); cur.Revision != 99 {
		t.Fatal("the newer cursor must survive")
	}
}

func TestSettleRetriesATransientErrorWithoutProof(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	store := &scriptStore{stores: []func() (runner.Outcome, error){fail(runner.ErrRetryable), fail(runner.ErrRetryable), committedAt(2)}}
	var retries atomic.Int32
	o := ownerOf(store)
	o.Hooks.RetryObserved = func(int) { retries.Add(1) }
	if got := g.rt.Settle(context.Background(), o, CompletionCompleted, text("hi"), nil); got == nil || got.Published {
		t.Fatalf("%+v", got)
	}
	if store.storeN.Load() != 3 || retries.Load() != 2 || store.probeN.Load() != 0 {
		t.Fatalf("%d %d %d", store.storeN.Load(), retries.Load(), store.probeN.Load())
	}
}

func TestSettleProvesAnAmbiguousCommitWithoutStoringAgain(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	store := &scriptStore{
		stores: []func() (runner.Outcome, error){fail(runner.ErrAmbiguous)},
		probes: []func() (runner.Probe, error){func() (runner.Probe, error) {
			return runner.Probe{Kind: runner.ProbeApplied, Committed: &runner.Committed{SessionRevision: 4}}, nil
		}},
	}
	got := g.rt.Settle(context.Background(), ownerOf(store), CompletionCompleted, text("hi"), nil)
	if got == nil || got.Committed.SessionRevision != 4 || store.storeN.Load() != 1 {
		t.Fatalf("%+v stores=%d", got, store.storeN.Load())
	}
}

func TestSettleRetriesOnceWhenTheProofSaysNothingWasCommitted(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	store := &scriptStore{
		stores: []func() (runner.Outcome, error){fail(runner.ErrAmbiguous), committedAt(3)},
		probes: []func() (runner.Probe, error){func() (runner.Probe, error) { return runner.Probe{Kind: runner.ProbePending}, nil }},
	}
	if got := g.rt.Settle(context.Background(), ownerOf(store), CompletionCompleted, text("hi"), nil); got == nil || store.storeN.Load() != 2 {
		t.Fatalf("%+v stores=%d", got, store.storeN.Load())
	}
}

func TestSettlePollsReadOnlyUntilTheProofReturns(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	unconfirmed := func() (runner.Probe, error) { return runner.Probe{Kind: runner.ProbeUnconfirmed}, nil }
	probeErr := func() (runner.Probe, error) { return runner.Probe{}, errors.New("db down") }
	store := &scriptStore{
		stores: []func() (runner.Outcome, error){fail(runner.ErrAmbiguous)},
		probes: []func() (runner.Probe, error){unconfirmed, probeErr, func() (runner.Probe, error) {
			return runner.Probe{Kind: runner.ProbeApplied, Committed: &runner.Committed{SessionRevision: 5}}, nil
		}},
	}
	got := g.rt.Settle(context.Background(), ownerOf(store), CompletionCompleted, text("hi"), nil)
	if got == nil || got.Committed.SessionRevision != 5 || store.storeN.Load() != 1 || store.probeN.Load() != 3 {
		t.Fatalf("%+v stores=%d probes=%d", got, store.storeN.Load(), store.probeN.Load())
	}
}

func TestSettleFencesAStaleReceiptAndStops(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	item := core.Pending{}
	store := &scriptStore{
		stores:   []func() (runner.Outcome, error){fail(runner.ErrAmbiguous)},
		probes:   []func() (runner.Probe, error){func() (runner.Probe, error) { return runner.Probe{Kind: runner.ProbeStale, Stale: &item}, nil }},
		fenceErr: errors.New("db"),
	}
	if got := g.rt.Settle(context.Background(), ownerOf(store), CompletionCompleted, text("hi"), nil); got != nil || len(store.fenced) != 1 {
		t.Fatalf("%+v %d", got, len(store.fenced))
	}
}

func TestSettleStopsWhenTheOutcomeIsFenced(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	store := &scriptStore{stores: []func() (runner.Outcome, error){func() (runner.Outcome, error) { return runner.Outcome{Fenced: true}, nil }}}
	if got := g.rt.Settle(context.Background(), ownerOf(store), CompletionCompleted, text("hi"), nil); got != nil {
		t.Fatal("fenced")
	}
}

func TestSettleExitsRecoveryWhenTheOwnerIsGone(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	pending := core.Pending{}
	store := &scriptStore{
		current: func() (bool, error) { return false, nil },
		stored:  &core.Stored{Item: pending, State: core.ReceiptPending},
	}
	if got := g.rt.Settle(context.Background(), ownerOf(store), CompletionCompleted, text("hi"), nil); got != nil {
		t.Fatal("owner ended")
	}
	if len(store.fenced) != 1 || store.storeN.Load() != 1 {
		t.Fatalf("fenced=%d stores=%d", len(store.fenced), store.storeN.Load())
	}
	ambiguous := &scriptStore{
		stores:  []func() (runner.Outcome, error){fail(runner.ErrAmbiguous)},
		current: func() (bool, error) { return false, nil },
	}
	if got := g.rt.Settle(context.Background(), ownerOf(ambiguous), CompletionCompleted, text("hi"), nil); got != nil {
		t.Fatal("owner ended after an unproven commit")
	}
}

func TestSettleKeepsRetryingWhileTheOwnerLookupFails(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	store := &scriptStore{
		stores:  []func() (runner.Outcome, error){fail(runner.ErrRetryable), committedAt(1)},
		current: func() (bool, error) { return false, errors.New("db") },
	}
	if got := g.rt.Settle(context.Background(), ownerOf(store), CompletionCompleted, text("hi"), nil); got == nil {
		t.Fatal("a failed owner lookup must not end recovery")
	}
}

func TestSettleUsesAFailureReceiptWhenThereIsNoVisibleText(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	for name, tc := range map[string]struct {
		joined Completion
		text   *string
	}{"failed": {CompletionFailed, text("x")}, "cancelled": {CompletionCancelled, nil}, "missing text": {CompletionCompleted, nil}} {
		store := &scriptStore{stores: []func() (runner.Outcome, error){committedAt(1)}}
		got := g.rt.Settle(context.Background(), ownerOf(store), tc.joined, tc.text, nil)
		if got == nil || got.Payload.Outcome() != core.JoinFailed {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestSettleFailsClosedOnOversizedFinalText(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	big := string(make([]byte, core.MaxTextBytes+1))
	store := &scriptStore{stores: []func() (runner.Outcome, error){committedAt(1)}}
	if got := g.rt.Settle(context.Background(), ownerOf(store), CompletionCompleted, &big, nil); got != nil || store.storeN.Load() != 0 {
		t.Fatal("an oversized reply must never reach storage")
	}
}

func TestRetryDelayIsBoundedAndDoesNotOverflow(t *testing.T) {
	t.Parallel()
	cases := map[int]time.Duration{1: 25 * time.Millisecond, 2: 25 * time.Millisecond, 3: time.Second, 4: 2 * time.Second, 8: 30 * time.Second, 9: 30 * time.Second, 1 << 30: 30 * time.Second}
	for failures, want := range cases {
		if got := RetryDelayFor(failures); got != want {
			t.Errorf("%d: %v want %v", failures, got, want)
		}
	}
}

func TestShutdownInterruptsTheBackoffWithoutAdvancingTime(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	store := &scriptStore{}
	o := ownerOf(store)
	o.Hooks.Delay = func(int) time.Duration { return time.Hour }
	observed := make(chan struct{}, 1)
	o.Hooks.RetryObserved = func(int) { observed <- struct{}{} }
	done := make(chan *Settled, 1)
	go func() { done <- g.rt.Settle(context.Background(), o, CompletionCompleted, text("hi"), nil) }()
	<-observed
	g.shutdown()
	select {
	case got := <-done:
		if got != nil {
			t.Fatal("shutdown must not forge a commit")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the backoff must be interruptible")
	}
}

func TestBackoffReleasesEveryGateSoAStopCanWin(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	store := &scriptStore{}
	o := ownerOf(store)
	o.Hooks.Delay = func(int) time.Duration { return time.Hour }
	observed := make(chan struct{}, 1)
	o.Hooks.RetryObserved = func(int) { observed <- struct{}{} }
	commit := &SessionCommit{Runtime: g.rt, BotID: "b", Identity: cursorOf().Identity}
	go g.rt.Settle(context.Background(), o, CompletionCompleted, text("hi"), commit)
	<-observed
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	release, err := g.rt.AdmissionGate(ctx, RunKey{"b", "r"})
	if err != nil {
		t.Fatalf("the admission gate must be free during backoff: %v", err)
	}
	release()
	g.shutdown()
}

func TestSettleHoldsTheAdmissionGateWhileStoring(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	entered, proceed := make(chan struct{}), make(chan struct{})
	store := &scriptStore{stores: []func() (runner.Outcome, error){func() (runner.Outcome, error) {
		close(entered)
		<-proceed
		return committedAt(1)()
	}}}
	commit := &SessionCommit{Runtime: g.rt, BotID: "b", Identity: cursorOf().Identity}
	done := make(chan struct{})
	go func() {
		g.rt.Settle(context.Background(), ownerOf(store), CompletionCompleted, text("hi"), commit)
		close(done)
	}()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := g.rt.AdmissionGate(ctx, RunKey{"b", "r"}); err == nil {
		t.Fatal("storage must run under the run admission gate")
	}
	close(proceed)
	<-done
}

type eventLog struct {
	mu  sync.Mutex
	log []string
}

func (e *eventLog) add(s string)                                                 { e.mu.Lock(); e.log = append(e.log, s); e.mu.Unlock() }
func (e *eventLog) EmitMessageAdded(_ context.Context, bot string, m db.Message) { e.add("message") }
func (e *eventLog) EmitTurn(context.Context, string)                             { e.add("turn") }
func (e *eventLog) BotStatusChanged(context.Context, string) error               { e.add("status"); return nil }

func TestOwnerOnJoinedEmitsAfterCommitAndRetainsAProofOnlyForACleanPublishedJoin(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	events := &eventLog{}
	text := make(chan string, 1)
	text <- "answer"
	store := &scriptStore{stores: []func() (runner.Outcome, error){committedAt(6)}}
	o := ownerOf(store)
	o.FinalText = text
	commit := &SessionCommit{Runtime: g.rt, BotID: "b", Identity: o.Identity}
	proof := g.rt.OwnerOnJoined(context.Background(), OwnerEnv{Store: g.store, Events: events}, o, commit)(CompletionCompleted)
	if proof == nil || proof.Revision != 6 || proof.Identity != o.Identity {
		t.Fatalf("%+v", proof)
	}
	if len(events.log) < 2 || events.log[0] != "turn" {
		t.Fatalf("%v", events.log)
	}
}

func TestOwnerOnJoinedGivesNoProofForACancelledJoin(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	store := &scriptStore{stores: []func() (runner.Outcome, error){committedAt(6)}}
	o := ownerOf(store)
	closed := make(chan string)
	close(closed)
	o.FinalText = closed
	commit := &SessionCommit{Runtime: g.rt, BotID: "b", Identity: o.Identity}
	if proof := g.rt.OwnerOnJoined(context.Background(), OwnerEnv{Store: g.store, Events: &eventLog{}}, o, commit)(CompletionCancelled); proof != nil {
		t.Fatal("a cancelled join is not a clean same-run handover")
	}
}

func TestOwnerOnJoinedGivesNoProofWhenTheCursorWasNotPublished(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	other := cursorOf()
	other.Revision = 50
	g.rt.PutSessionCursor(other)
	store := &scriptStore{stores: []func() (runner.Outcome, error){committedAt(6)}}
	o := ownerOf(store)
	closed := make(chan string)
	close(closed)
	o.FinalText = closed
	commit := &SessionCommit{Runtime: g.rt, BotID: "b", Identity: o.Identity}
	if proof := g.rt.OwnerOnJoined(context.Background(), OwnerEnv{Store: g.store, Events: &eventLog{}}, o, commit)(CompletionFailed); proof != nil {
		t.Fatal("an unpublished cursor means no proof")
	}
}

func TestPublishOnlyOnJoinedPublishesTheStoredRevisionAndNeverAfterShutdown(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	id := core.AdapterIdentity{SessionID: "s", BotID: "b", RunID: "r", TurnID: "t", Generation: 1}
	g.exec("INSERT INTO api_bot_sessions(id,bot_id,generation,owner_run_id,owner_turn_id,revision,checkpoint_json,created_at,updated_at,expires_at) VALUES('s','b',1,'r','t',8,'{}','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z','2999-01-01T00:00:00.000Z')")
	commit := SessionCommit{Runtime: g.rt, BotID: "b", Identity: id}
	g.rt.PublishOnlyOnJoined(context.Background(), g.store, commit, nil)(CompletionCompleted)
	if cur, ok := g.rt.SessionCursorOf("b"); !ok || cur.Revision != 8 {
		t.Fatalf("%+v %v", cur, ok)
	}
	g2 := newRig(t, nil)
	g2.shutdown()
	g2.rt.PublishOnlyOnJoined(context.Background(), g2.store, SessionCommit{Runtime: g2.rt, BotID: "b", Identity: id}, nil)(CompletionCompleted)
	if _, ok := g2.rt.SessionCursorOf("b"); ok {
		t.Fatal("no publish after shutdown")
	}
}
