package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const spawnModel = "claude-opus-5-5"

type spawnEnvelope struct{ hash string }

func (e spawnEnvelope) Hash() string  { return e.hash }
func (e spawnEnvelope) Speed() string { return "standard" }
func (e spawnEnvelope) Model() string { return spawnModel }

type spawnQuote struct{}

func (spawnQuote) Reserve(core.QuotedRequest) (core.ReservationQuote, error) {
	return core.ReservationQuote{ReservedMicrousd: 1000, PricingVersion: "v1"}, nil
}

func (spawnQuote) Settle(core.QuotedRequest, core.Response) (core.UsageQuote, error) {
	speed := "standard"
	return core.UsageQuote{EstimatedMicrousd: 500, ActualSpeed: &speed}, nil
}

type spawnProvider struct {
	mu      sync.Mutex
	replies []core.Response
	gate    chan struct{}
	sends   atomic.Int32
}

func (p *spawnProvider) ID() string                        { return anthropic.ID }
func (p *spawnProvider) Codec() core.Codec                 { return anthropic.Codec{} }
func (p *spawnProvider) Model() string                     { return spawnModel }
func (p *spawnProvider) Effort() string                    { return "high" }
func (p *spawnProvider) OfficialEndpoint() string          { return "https://api.example.invalid" }
func (p *spawnProvider) QuoteProvider() core.QuoteProvider { return spawnQuote{} }
func (p *spawnProvider) LowerEffort(e string) string       { return e }
func (p *spawnProvider) Encode(_ string, system any, transcript []core.Message, _ *core.Response) (core.QuotedRequest, error) {
	sum := sha256.Sum256([]byte(toStr(system) + "|" + strconv.Itoa(len(transcript))))
	return spawnEnvelope{hash: hex.EncodeToString(sum[:])}, nil
}

func (p *spawnProvider) Send(ctx context.Context, _ core.Transport, _ core.QuotedRequest, _ func(core.StreamProgress)) (core.Response, error) {
	p.sends.Add(1)
	if p.gate != nil {
		select {
		case <-p.gate:
		case <-ctx.Done():
			return core.Response{}, &core.APIError{Code: core.CodeTransportUnknown}
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.replies) == 0 {
		return core.Response{}, &core.APIError{Code: core.CodeTransportUnknown}
	}
	r := p.replies[0]
	p.replies = p.replies[1:]
	return r, nil
}

func (p *spawnProvider) RunningCostMicrousd(core.StreamProgress) *int64 { return nil }
func (p *spawnProvider) UsageProblem(core.QuotedRequest, core.Response) *string {
	return nil
}
func (p *spawnProvider) DefinitiveRejection(error) bool { return false }
func (p *spawnProvider) InvalidContentReason(core.Response, *core.State) *string {
	return nil
}
func (p *spawnProvider) CheckpointMatchesModel(*core.State) bool { return true }

func toStr(v any) string {
	s, _ := v.(string)
	return s
}

func answer(text string) core.Response {
	return core.Response{ID: "msg_1", Model: spawnModel, Content: []any{map[string]any{"type": "text", "text": text}}, StopReason: "end_turn", Usage: map[string]any{"input_tokens": 1, "output_tokens": 1}}
}

type noTools struct{}

func (noTools) Execute(context.Context, core.ToolCall) (string, bool) { return "ok", true }

type spawnPorts struct {
	g         *rig
	provider  *spawnProvider
	system    string
	verify    bool
	admitErr  error
	planErr   error
	failed    atomic.Int32
	sameConv  bool
	existing  string
	prove     func() (SessionCursor, error)
	events    *eventLog
	prompt    string
	openai    bool
	attaches  []Attachment
	model     string
	maxCalls  int
	timeoutS  uint64
	plannedFn func()
}

func newSpawnPorts(g *rig, p *spawnProvider) *spawnPorts {
	return &spawnPorts{g: g, provider: p, system: "sys", verify: true, sameConv: true, events: &eventLog{}, prompt: "hello", model: spawnModel, maxCalls: 10, timeoutS: 600}
}

func (s *spawnPorts) Plan(context.Context, FullKey, bool) (TurnPlan, error) {
	if s.planErr != nil {
		return TurnPlan{}, s.planErr
	}
	if s.plannedFn != nil {
		s.plannedFn()
	}
	return TurnPlan{
		OpenAI: s.openai, Model: s.model, SystemText: s.system, Prompt: s.prompt, Attachments: s.attaches,
		Limits: runner.Limits{MaxCheckpointBytes: 1 << 20, MaxTurnMicrousd: 1_000_000, MaxRequestsPerHour: 100},
		HTTP:   runner.HTTPConfig{Endpoint: "https://api.example.invalid/v1/messages", Key: runner.FixedKey("fixture-not-a-real-key"), MaxResponseBytes: 1 << 20},
		Tools:  noTools{}, MaxCalls: s.maxCalls, TurnTimeoutSecs: s.timeoutS, NewProvider: func() (core.Provider, error) { return s.provider, nil },
	}, nil
}

func (s *spawnPorts) VerifyProof(context.Context, *Finalized) bool { return s.verify }

func (s *spawnPorts) SameConversation(context.Context, string, FullKey, bool) (bool, error) {
	return s.sameConv, nil
}

func (s *spawnPorts) ExistingSessionOwner(context.Context, string) (string, bool, error) {
	return s.existing, s.existing != "", nil
}

func (s *spawnPorts) ProveNativeResume(context.Context, string, string, string) (SessionCursor, error) {
	return s.prove()
}

func (s *spawnPorts) AdmitNativeDelivery(context.Context, FullKey) error { return s.admitErr }

func (s *spawnPorts) FailPendingTurn(context.Context, FullKey, error) error {
	s.failed.Add(1)
	return stop.APIUpstream
}

func (s *spawnPorts) Events() runner.Events         { return s.events }
func (s *spawnPorts) Clock() ports.Clock            { return portstest.NewFakeClock(1_700_000_000_000) }
func (s *spawnPorts) Progress() runner.ProgressSink { return nil }

func (g *rig) waitJoined(k FullKey) JoinState {
	g.t.Helper()
	var st JoinState
	waitFor(g.t, "join", func() bool {
		g.rt.mu.Lock()
		rec, ok := g.rt.controls[k]
		g.rt.mu.Unlock()
		if !ok {
			return false
		}
		st = rec.joined.get()
		return st.Joined()
	})
	return st
}

func (g *rig) waitFinalized(k FullKey) {
	g.t.Helper()
	waitFor(g.t, "finalized", func() bool {
		g.rt.mu.Lock()
		defer g.rt.mu.Unlock()
		rec, ok := g.rt.controls[k]
		return ok && rec.ownerExited
	})
}

func TestSpawnRunsAFreshTurnToACommittedAnswerAndPublishesTheCursor(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	prov := &spawnProvider{replies: []core.Response{answer("the answer")}}
	p := newSpawnPorts(g, prov)
	if err := g.rt.Spawn(context.Background(), p, key); err != nil {
		t.Fatal(err)
	}
	if st := g.waitJoined(key); !st.JoinedOK() || st.completion != CompletionCompleted {
		t.Fatalf("%d %v %+v", st.completion, st.err, g.rt.TakeNotes(key))
	}
	g.waitFinalized(key)
	if g.scalar("SELECT content FROM messages WHERE turn_id='t' AND role='assistant'") != "the answer" {
		t.Fatal("the answer must be committed")
	}
	if g.scalar("SELECT state FROM api_bot_join_receipts WHERE turn_id='t'") != "applied" {
		t.Fatal("receipt")
	}
	cur, ok := g.rt.SessionCursorOf("b")
	if !ok || cur.Identity.TurnID != "t" || cur.Identity.Generation != 1 {
		t.Fatalf("%+v", cur)
	}
	g.rt.mu.Lock()
	proof := g.rt.controls[key].finalized
	g.rt.mu.Unlock()
	if proof == nil || proof.Revision != cur.Revision {
		t.Fatalf("a clean completion must leave a same-run proof: %+v", proof)
	}
}

func TestSpawnRefusesASecondTurnWhileTheFirstIsStillRunning(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	prov := &spawnProvider{replies: []core.Response{answer("a")}, gate: make(chan struct{})}
	p := newSpawnPorts(g, prov)
	if err := g.rt.Spawn(context.Background(), p, key); err != nil {
		t.Fatal(err)
	}
	err := g.rt.Spawn(context.Background(), p, FullKey{BotID: "b", RunID: "r", TurnID: "t2"})
	if !errors.Is(err, stop.APIBusy) {
		t.Fatalf("%v", err)
	}
	close(prov.gate)
	g.waitJoined(key)
}

func TestSpawnAContinuationTurnRequiresAVerifiedProofAndTheSameCursor(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	prov := &spawnProvider{replies: []core.Response{answer("one"), answer("two")}}
	p := newSpawnPorts(g, prov)
	if err := g.rt.Spawn(context.Background(), p, key); err != nil {
		t.Fatal(err)
	}
	g.waitFinalized(key)
	g.turn("t2", "in_flight", "ok")
	k2 := FullKey{BotID: "b", RunID: "r", TurnID: "t2"}
	p.verify = false
	if err := g.rt.Spawn(context.Background(), p, k2); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("an unverified proof must stay busy: %v", err)
	}
	p.verify = true
	p.sameConv = false
	if err := g.rt.Spawn(context.Background(), p, k2); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("a different conversation must stay busy: %v", err)
	}
	p.sameConv = true
	if err := g.rt.Spawn(context.Background(), p, k2); err != nil {
		t.Fatal(err)
	}
	g.waitJoined(k2)
	g.waitFinalized(k2)
	cur, _ := g.rt.SessionCursorOf("b")
	if cur.Identity.TurnID != "t2" || cur.Identity.Generation != 1 || cur.Identity.SessionID == "" {
		t.Fatalf("same run keeps the session and generation: %+v", cur)
	}
	if g.rt.ControlCount() != 1 {
		t.Fatal("the prior control record must be replaced")
	}
}

func TestSpawnIsRefusedWhileAnExplicitRetireQuarantineIsActive(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.rt.mu.Lock()
	g.rt.quarantine["b"] = &tag{}
	g.rt.mu.Unlock()
	if err := g.rt.Spawn(context.Background(), newSpawnPorts(g, &spawnProvider{}), key); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatalf("%v", err)
	}
}

func TestSpawnPropagatesPlanErrorsAndTakesNoSideEffects(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	p := newSpawnPorts(g, &spawnProvider{})
	p.planErr = stop.APIIdentityMismatch
	if err := g.rt.Spawn(context.Background(), p, key); !errors.Is(err, stop.APIIdentityMismatch) {
		t.Fatalf("%v", err)
	}
	if g.rt.ControlCount() != 0 || g.scalar("SELECT count(*) FROM api_bot_sessions") != "0" {
		t.Fatal("a refused spawn must not write")
	}
}

func TestSpawnMapsTheModelFailureToAFailedTurnWithAStableReason(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	prov := &spawnProvider{}
	p := newSpawnPorts(g, prov)
	if err := g.rt.Spawn(context.Background(), p, key); err != nil {
		t.Fatal(err)
	}
	st := g.waitJoined(key)
	if st.completion != CompletionFailed {
		t.Fatalf("%+v", st)
	}
	g.waitFinalized(key)
	if g.scalar("SELECT status FROM turns WHERE id='t'") != "failed" || g.scalar("SELECT outcome FROM api_bot_join_receipts WHERE turn_id='t'") != "failed" {
		t.Fatal("a failed model call must settle a failure receipt")
	}
}

func TestSpawnInterruptTurnEndsTheRunnerAsAUserInterruption(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	prov := &spawnProvider{replies: []core.Response{answer("late")}, gate: make(chan struct{})}
	p := newSpawnPorts(g, prov)
	if err := g.rt.Spawn(context.Background(), p, key); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "send", func() bool { return prov.sends.Load() == 1 })
	g.exec("UPDATE runs SET state='running' WHERE id='r'")
	done := make(chan error, 1)
	go func() { _, err := g.rt.InterruptTurn(context.Background(), key); done <- err }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("interrupt must return")
	}
	st := g.waitJoined(key)
	if st.completion != CompletionFailed {
		t.Fatalf("%+v", st)
	}
}

func TestSpawnNativeAdmitsDeliveryBeforeTheRunnerStarts(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	prov := &spawnProvider{replies: []core.Response{answer("native")}}
	p := newSpawnPorts(g, prov)
	if err := g.rt.SpawnNative(context.Background(), p, key); err != nil {
		t.Fatal(err)
	}
	if st := g.waitJoined(key); st.completion != CompletionCompleted {
		t.Fatalf("%+v", st)
	}
	g.waitFinalized(key)
	if g.scalar("SELECT content FROM messages WHERE turn_id='t' AND role='assistant'") != "native" {
		t.Fatal("native answer")
	}
}

func TestSpawnNativeWithAFailedDeliveryCommitCancelsBeforeAnyModelCall(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	prov := &spawnProvider{replies: []core.Response{answer("never")}}
	p := newSpawnPorts(g, prov)
	p.admitErr = errors.New("db")
	if err := g.rt.SpawnNative(context.Background(), p, key); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatalf("%v", err)
	}
	if prov.sends.Load() != 0 {
		t.Fatal("no model call without a committed delivery")
	}
	if g.rt.ControlCount() != 0 || g.rt.RegistryActive("r") {
		t.Fatal("the unstarted runner must leave no control behind")
	}
	if g.scalar("SELECT count(*) FROM messages WHERE role='assistant'") != "0" {
		t.Fatal("an unaccepted native turn must not settle")
	}
}

func TestSpawnNativeIsClosedBeforeTheStartupGateOpens(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.rt.gate.state.Store(gatePending)
	if err := g.rt.SpawnNative(context.Background(), newSpawnPorts(g, &spawnProvider{}), key); !errors.Is(err, stop.APIUpstream) {
		t.Fatalf("%v", err)
	}
}

func TestSpawnNativeProviderInitFailureFailsThePendingTurn(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	p := newSpawnPorts(g, &spawnProvider{})
	wrapped := &failingProviderPorts{spawnPorts: p}
	if err := g.rt.SpawnNative(context.Background(), wrapped, key); !errors.Is(err, stop.APIUpstream) || p.failed.Load() != 1 {
		t.Fatalf("%v %d", err, p.failed.Load())
	}
}

type failingProviderPorts struct{ *spawnPorts }

func (f *failingProviderPorts) Plan(ctx context.Context, k FullKey, n bool) (TurnPlan, error) {
	plan, err := f.spawnPorts.Plan(ctx, k, n)
	plan.NewProvider = func() (core.Provider, error) { return nil, &runner.ProviderInitError{Reason: "init", ID: "x"} }
	return plan, err
}

func TestResumeAcrossRunsBumpsTheGenerationAfterProvingContinuity(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.session("t", 4, settledCheckpoint)
	g.exec("UPDATE turns SET status='completed' WHERE id='t'")
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r2','b','stopped',?)", t0)
	g.exec("UPDATE runs SET state='exited' WHERE id='r'")
	g.exec("DELETE FROM runs WHERE id='r2'")
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r2','b','running',?)", t0)
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('n','c','r2','web','in_flight','ok',?)", t0)
	p := newSpawnPorts(g, &spawnProvider{replies: []core.Response{answer("resumed")}})
	p.existing = "r"
	p.prove = func() (SessionCursor, error) {
		return SessionCursor{Identity: core.AdapterIdentity{SessionID: "s", BotID: "b", RunID: "r", TurnID: "t", Generation: 1}, Revision: 4}, nil
	}
	k := FullKey{BotID: "b", RunID: "r2", TurnID: "n"}
	if err := g.rt.Spawn(context.Background(), p, k); err != nil {
		t.Fatal(err)
	}
	g.waitJoined(k)
	g.waitFinalized(k)
	cur, _ := g.rt.SessionCursorOf("b")
	if cur.Identity.RunID != "r2" || cur.Identity.Generation != 2 || cur.Identity.SessionID != "s" {
		t.Fatalf("%+v", cur)
	}
}

func TestResumeProviderInitFailureWithdrawsTheProvenCursor(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.session("t", 4, settledCheckpoint)
	g.exec("UPDATE turns SET status='completed' WHERE id='t'")
	g.exec("UPDATE runs SET state='exited' WHERE id='r'")
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r2','b','running',?)", t0)
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('n','c','r2','web','in_flight','ok',?)", t0)
	p := newSpawnPorts(g, &spawnProvider{})
	p.existing = "r"
	p.prove = func() (SessionCursor, error) {
		return SessionCursor{Identity: core.AdapterIdentity{SessionID: "s", BotID: "b", RunID: "r", TurnID: "t", Generation: 1}, Revision: 4}, nil
	}
	k := FullKey{BotID: "b", RunID: "r2", TurnID: "n"}
	if err := g.rt.Spawn(context.Background(), &failingProviderPorts{spawnPorts: p}, k); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatalf("%v", err)
	}
	if cur, ok := g.rt.SessionCursorOf("b"); ok {
		t.Fatalf("the recovered cursor must be withdrawn: %+v", cur)
	}
}

func TestContinuationProviderInitFailureStaysBusyAndKeepsTheCursor(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	p := newSpawnPorts(g, &spawnProvider{replies: []core.Response{answer("one")}})
	if err := g.rt.Spawn(context.Background(), p, key); err != nil {
		t.Fatal(err)
	}
	g.waitFinalized(key)
	before, _ := g.rt.SessionCursorOf("b")
	g.turn("t2", "in_flight", "ok")
	k2 := FullKey{BotID: "b", RunID: "r", TurnID: "t2"}
	if err := g.rt.Spawn(context.Background(), &failingProviderPorts{spawnPorts: p}, k2); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("%v", err)
	}
	if cur, ok := g.rt.SessionCursorOf("b"); !ok || cur != before {
		t.Fatalf("an in-memory cursor is not withdrawn: %+v", cur)
	}
}

func TestResumeIsUnconfirmedWhenContinuityCannotBeProven(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	p := newSpawnPorts(g, &spawnProvider{})
	p.existing = "other"
	p.prove = func() (SessionCursor, error) { return SessionCursor{}, stop.APIUnconfirmed }
	if err := g.rt.Spawn(context.Background(), p, key); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatalf("%v", err)
	}
	if _, ok := g.rt.SessionCursorOf("b"); ok {
		t.Fatal("no cursor from an unproven resume")
	}
	if g.rt.runs.size() != 0 || g.rt.bots.size() != 0 {
		t.Fatal("every gate must be released")
	}
}

func TestInstructionUpdateMarkerIsDetectedOnlyForTheLatestFreshText(t *testing.T) {
	t.Parallel()
	fresh := "new rules"
	updated := []core.Message{{Role: "user", Content: []any{map[string]any{"type": "text", "text": instructionsUpdatedPrefix + fresh}}}}
	if !alreadyUpdatedWith(updated, fresh) {
		t.Fatal("exact block marker")
	}
	stale := []core.Message{{Role: "user", Content: instructionsUpdatedPrefix + "old rules\n\nhi"}}
	if alreadyUpdatedWith(stale, fresh) {
		t.Fatal("an older update must not satisfy a newer text")
	}
	withPrompt := []core.Message{{Role: "user", Content: instructionsUpdatedPrefix + fresh + "\n\nhi"}}
	if !alreadyUpdatedWith(withPrompt, fresh) {
		t.Fatal("string marker with prompt")
	}
	if alreadyUpdatedWith([]core.Message{{Role: "assistant", Content: "x"}}, fresh) {
		t.Fatal("no marker")
	}
}

func TestUserContentShapesPerProvider(t *testing.T) {
	t.Parallel()
	base := TurnPlan{SystemText: "sys", Prompt: "hi"}
	if got := userContent(base, false); got != "hi" {
		t.Fatalf("%v", got)
	}
	blocks, ok := userContent(base, true).([]any)
	if !ok || len(blocks) != 2 {
		t.Fatalf("anthropic update is two text blocks, got %v", blocks)
	}
	openai := base
	openai.OpenAI = true
	if got := userContent(openai, true); got != instructionsUpdatedPrefix+"sys\n\nhi" {
		t.Fatalf("openai update is one string, got %v", got)
	}
	withFile := base
	withFile.Attachments = []Attachment{{MIME: "application/pdf", Bytes: []byte("x")}, {MIME: "image/png", Bytes: []byte("y")}}
	files, _ := userContent(withFile, false).([]any)
	if len(files) != 3 || files[0].(map[string]any)["type"] != "document" || files[1].(map[string]any)["type"] != "image" || files[2].(map[string]any)["type"] != "text" {
		t.Fatalf("%v", files)
	}
}

func TestSpawnFailingAfterTheHandoverRestoresThePreviousOwner(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	p := newSpawnPorts(g, &spawnProvider{replies: []core.Response{answer("one"), answer("three")}})
	if err := g.rt.Spawn(context.Background(), p, key); err != nil {
		t.Fatal(err)
	}
	g.waitFinalized(key)
	before := g.scalar("SELECT owner_turn_id||'/'||generation||'/'||revision||'/'||checkpoint_json FROM api_bot_sessions")
	g.turn("t2", "in_flight", "pending")
	p.openai, p.attaches = true, []Attachment{{}}
	if err := g.rt.Spawn(context.Background(), p, FullKey{BotID: "b", RunID: "r", TurnID: "t2"}); !errors.Is(err, stop.APIUpstream) {
		t.Fatalf("%v", err)
	}
	if after := g.scalar("SELECT owner_turn_id||'/'||generation||'/'||revision||'/'||checkpoint_json FROM api_bot_sessions"); after != before {
		t.Fatalf("the session must be back at its previous owner:\n%s\n%s", before, after)
	}
	if got := g.scalar("SELECT status||'|'||delivery||'|'||start_error FROM turns WHERE id='t2'"); got != "failed|failed|api_spawn_failed" {
		t.Fatalf("the pending turn must be failed: %s", got)
	}
	p.openai, p.attaches = false, nil
	g.turn("t3", "in_flight", "ok")
	k3 := FullKey{BotID: "b", RunID: "r", TurnID: "t3"}
	if err := g.rt.Spawn(context.Background(), p, k3); err != nil {
		t.Fatalf("the next turn of the run must start: %v", err)
	}
	if st := g.waitJoined(k3); !st.JoinedOK() || st.completion != CompletionCompleted {
		t.Fatalf("%d %v", st.completion, st.err)
	}
}

func TestSpawnFailingAfterAFreshSessionRemovesIt(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	p := newSpawnPorts(g, &spawnProvider{replies: []core.Response{answer("one")}})
	p.openai, p.attaches = true, []Attachment{{}}
	g.exec("UPDATE turns SET delivery='pending' WHERE id='t'")
	if err := g.rt.Spawn(context.Background(), p, key); !errors.Is(err, stop.APIUpstream) {
		t.Fatalf("%v", err)
	}
	if g.scalar("SELECT count(*) FROM api_bot_sessions") != "0" || g.scalar("SELECT status FROM turns WHERE id='t'") != "failed" {
		t.Fatal("the unused session must be removed and the turn failed")
	}
	g.turn("t2", "in_flight", "ok")
	p.openai, p.attaches = false, nil
	k2 := FullKey{BotID: "b", RunID: "r", TurnID: "t2"}
	if err := g.rt.Spawn(context.Background(), p, k2); err != nil {
		t.Fatalf("a later turn must start a session: %v", err)
	}
	if st := g.waitJoined(k2); !st.JoinedOK() || st.completion != CompletionCompleted {
		t.Fatalf("%d %v", st.completion, st.err)
	}
}
