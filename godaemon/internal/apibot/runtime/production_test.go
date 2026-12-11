package runtime

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type refusingHTTP struct{ calls atomic.Int32 }

func (*refusingHTTP) PortMode() ports.Mode { return ports.ModeReplay }

func (h *refusingHTTP) RoundTrip(*http.Request) (*http.Response, error) {
	h.calls.Add(1)
	return nil, errors.New("no network in tests")
}

type fakeEnv struct {
	limits     *TurnLimits
	refusal    string
	toolsErr   error
	key        runner.KeySource
	agentMD    string
	agentErr   error
	search     bool
	fetch      bool
	attachErr  error
	attachRead []string
	toolCalls  int
	opened     int
	closed     atomic.Int32
}

type closingTools struct {
	noTools
	env *fakeEnv
}

func (c *closingTools) Close() error {
	c.env.closed.Add(1)
	return nil
}

func (e *fakeEnv) Limits(context.Context, bool) (*TurnLimits, string) { return e.limits, e.refusal }

func (e *fakeEnv) Tools(context.Context, db.Bot, db.Project, TurnLimits) (runner.Tools, error) {
	e.toolCalls++
	if e.toolsErr != nil {
		return nil, e.toolsErr
	}
	e.opened++
	return &closingTools{env: e}, nil
}

func (e *fakeEnv) KeySource(bool) runner.KeySource { return e.key }

func (e *fakeEnv) AgentMD(context.Context, db.Project) (string, error) {
	return e.agentMD, e.agentErr
}

func (e *fakeEnv) ConfigWebTools(context.Context, db.Bot) (bool, bool) { return e.search, e.fetch }

func (e *fakeEnv) ReadAttachment(_ context.Context, id string) (string, []byte, error) {
	e.attachRead = append(e.attachRead, id)
	if e.attachErr != nil {
		return "", nil, e.attachErr
	}
	return "image/png", []byte("bytes-" + id), nil
}

func testLimits() *TurnLimits {
	return &TurnLimits{
		MaxAPICallsPerTurn: 20, MaxRequestsPerHour: 7, TurnTimeoutSecs: 1800, MaxOutputTokens: 8192, MaxCheckpointBytes: 1 << 20,
		CommandTimeoutSecs: 60, MaxToolOutputBytes: 65536, MaxTurnCostMicrousd: 5_000_000, CompactAtInputTokens: 150_000,
		ClearToolUsesAtInputTokens: 100_000, ClearToolUsesKeep: 3, ClearToolUsesClearAtLeast: 5000,
	}
}

type prodRig struct {
	*rig
	env    *fakeEnv
	events *eventLog
	sink   *portstest.FakeEventSink
	http   *refusingHTTP
	prod   *Production
}

func newProdRig(t *testing.T) *prodRig { return newProdRigOn(t, nil) }

func newProdRigOn(t *testing.T, store *db.CoreStore) *prodRig {
	t.Helper()
	g := newRig(t, func(c *Config) {
		if store != nil {
			c.Store = store
		}
	})
	if store != nil {
		g.store = store
	}
	g.exec("UPDATE bots SET effort='high', model='claude-opus-5-5' WHERE id='b'")
	g.exec("UPDATE turns SET prompt_text='do the thing' WHERE id='t'")
	pr := &prodRig{rig: g, env: &fakeEnv{limits: testLimits(), key: runner.FixedKey("fixture-not-a-real-key"), agentMD: "# 專案說明"},
		events: &eventLog{}, sink: portstest.NewFakeEventSink(nil), http: &refusingHTTP{}}
	prod, err := NewProduction(ProductionDeps{Runtime: g.rt, Store: g.store, Clock: portstest.NewFakeClock(1_700_000_000_000), HTTP: pr.http, Events: pr.events, Sink: pr.sink, Env: pr.env})
	if err != nil {
		t.Fatal(err)
	}
	pr.prod = prod
	return pr
}

func (pr *prodRig) ports() *turnPorts { return &turnPorts{p: pr.prod} }

func TestNewProductionRefusesAnyMissingDependency(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	full := pr.prod.d
	for name, strip := range map[string]func(*ProductionDeps){
		"runtime": func(d *ProductionDeps) { d.Runtime = nil },
		"store":   func(d *ProductionDeps) { d.Store = nil },
		"clock":   func(d *ProductionDeps) { d.Clock = nil },
		"http":    func(d *ProductionDeps) { d.HTTP = nil },
		"events":  func(d *ProductionDeps) { d.Events = nil },
		"sink":    func(d *ProductionDeps) { d.Sink = nil },
		"env":     func(d *ProductionDeps) { d.Env = nil },
	} {
		d := full
		strip(&d)
		if _, err := NewProduction(d); !errors.Is(err, ErrProductionNotReady) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestProductionPlanBuildsTheTurnFromTheDurableRows(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	pr.exec("UPDATE runs SET agent_name='am-api-1' WHERE id='r'")
	pr.exec("UPDATE turns SET cache_ttl_secs=3600, queue_class='relay' WHERE id='t'")
	tp := pr.ports()
	plan, err := tp.Plan(context.Background(), key, false)
	if err != nil {
		t.Fatal(err)
	}
	if plan.OpenAI || plan.Model != "claude-opus-5-5" || plan.Prompt != "do the thing" || plan.MaxCalls != 20 || plan.TurnTimeoutSecs != 1800 {
		t.Fatalf("%+v", []any{plan.OpenAI, plan.Model, plan.Prompt, plan.MaxCalls, plan.TurnTimeoutSecs})
	}
	for _, want := range []string{"bubblewrap", "# 專案說明", "名稱是 `am-api-1`", "`/workspace` 就是主機上的 `/test`"} {
		if !strings.Contains(plan.SystemText, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	if plan.Limits.MaxCheckpointBytes != 1<<20 || plan.Limits.MaxTurnMicrousd != 5_000_000 || plan.Limits.MaxRequestsPerHour != 7 {
		t.Fatalf("%+v", plan.Limits)
	}
	if plan.HTTP.Endpoint != anthropic.OfficialEndpoint || plan.HTTP.MaxResponseBytes != 1<<20 || plan.HTTP.Timeout.Seconds() != 1800 || plan.HTTP.Key == nil {
		t.Fatalf("%v", plan.HTTP)
	}
	provider, err := plan.NewProvider()
	if err != nil || provider.OfficialEndpoint() != anthropic.OfficialEndpoint {
		t.Fatalf("%v %v", provider, err)
	}
	if pr.http.calls.Load() != 0 {
		t.Fatal("planning must not touch the network")
	}
	if tp.path != "/test" || tp.botCwd != nil || !tp.planned {
		t.Fatalf("%+v", tp)
	}
}

func TestProductionPlanExemptsUserTurnsFromTheHourlyFuseUnlessScheduled(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	plan, err := pr.ports().Plan(context.Background(), key, false)
	if err != nil || plan.Limits.MaxRequestsPerHour != 0 {
		t.Fatalf("a user turn is never rate limited: %v %+v", err, plan.Limits)
	}
	store, path := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("INSERT INTO schedule_attempts(occurrence_id,attempt_no,turn_id,outcome,outcome_summary,finished_at) VALUES('o',1,'t','success','',?)", t0); err != nil {
		t.Fatal(err)
	}
	pr = newProdRigOn(t, store)
	plan, err = pr.ports().Plan(context.Background(), key, false)
	if err != nil || plan.Limits.MaxRequestsPerHour != 7 {
		t.Fatalf("a scheduled turn keeps the fuse: %v %+v", err, plan.Limits)
	}
}

func TestProductionPlanRefusesAnIdentityThatNoLongerMatches(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]string{
		"deleted bot":     "UPDATE bots SET deleted_at='2026-01-02T00:00:00.000Z' WHERE id='b'",
		"cli kind":        "UPDATE bots SET kind='claude' WHERE id='b'",
		"deleted project": "UPDATE projects SET deleted_at='2026-01-02T00:00:00.000Z' WHERE id='p'",
		"handed off":      "UPDATE projects SET handed_off_to='elsewhere' WHERE id='p'",
		"stopped run":     "UPDATE runs SET state='stopped' WHERE id='r'",
		"blank prompt":    "UPDATE turns SET prompt_text='  ' WHERE id='t'",
		"settled turn":    "UPDATE turns SET status='completed' WHERE id='t'",
	} {
		pr := newProdRig(t)
		pr.exec(mutate)
		if _, err := pr.ports().Plan(context.Background(), key, false); !errors.Is(err, stop.APIIdentityMismatch) {
			t.Errorf("%s: %v", name, err)
		}
		if pr.env.toolCalls != 0 {
			t.Errorf("%s: tools were built for a turn that must be refused", name)
		}
	}
}

func TestProductionPlanFailsClosedWhenADependencyIsUnavailable(t *testing.T) {
	t.Parallel()
	for name, breakIt := range map[string]func(*prodRig){
		"limits disabled": func(pr *prodRig) { pr.env.limits, pr.env.refusal = nil, "api_bot_disabled" },
		"no tools":        func(pr *prodRig) { pr.env.toolsErr = errors.New("sandbox unavailable") },
		"no effort":       func(pr *prodRig) { pr.exec("UPDATE bots SET effort=NULL WHERE id='b'") },
		"bad model":       func(pr *prodRig) { pr.exec("UPDATE bots SET model='not-a-model' WHERE id='b'") },
		"no key source":   func(pr *prodRig) { pr.env.key = nil },
		"no instructions": func(pr *prodRig) { pr.env.agentErr = errors.New("instructions unavailable") },
		"unreadable attachment": func(pr *prodRig) {
			pr.env.attachErr = errors.New("unknown attachment")
			pr.attach(`[{"id":"a1","name":"x.png","mime":"image/png","size":3,"path":"/x.png"}]`)
		},
	} {
		pr := newProdRig(t)
		breakIt(pr)
		if _, err := pr.ports().Plan(context.Background(), key, true); !errors.Is(err, stop.APIUpstream) {
			t.Errorf("%s: %v", name, err)
		}
		if got := int(pr.env.closed.Load()); got != pr.env.opened {
			t.Errorf("%s: opened %d tool sets, closed %d", name, pr.env.opened, got)
		}
	}
}

func TestProductionPlanHandsItsToolsToTheCallerOnlyOnSuccess(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	plan, err := pr.ports().Plan(context.Background(), key, false)
	if err != nil || pr.env.opened != 1 || pr.env.closed.Load() != 0 {
		t.Fatalf("a planned turn keeps its tools open: %v opened %d closed %d", err, pr.env.opened, pr.env.closed.Load())
	}
	CloseTools(plan.Tools)
	if pr.env.closed.Load() != 1 {
		t.Fatal("CloseTools must reach the tool set")
	}
}

func TestProductionSpawnClosesTheToolsWhenTheTurnEnds(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	if err := pr.prod.Spawn(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	pr.waitJoined(key)
	if pr.env.opened != 1 || pr.env.closed.Load() != 1 {
		t.Fatalf("opened %d closed %d after the turn joined", pr.env.opened, pr.env.closed.Load())
	}
}

func TestProductionSpawnClosesTheToolsWhenItFailsAfterPlanning(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	pr.exec("UPDATE bots SET kind='openai-api', model='gpt-6.2-sol' WHERE id='b'")
	pr.attach(`[{"id":"a1","name":"x.png","mime":"image/png","size":3,"path":"/x.png"}]`)
	if err := pr.prod.Spawn(context.Background(), key); !errors.Is(err, stop.APIUpstream) {
		t.Fatalf("an openai turn with attachments must be refused after planning: %v", err)
	}
	if pr.env.opened != 1 || pr.env.closed.Load() != 1 {
		t.Fatalf("opened %d closed %d after a refused spawn", pr.env.opened, pr.env.closed.Load())
	}
}

func (pr *prodRig) attach(json string) {
	pr.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,attachments_json,created_at) VALUES('u1','c','t','user','hi','web',?,?)", json, t0)
}

func TestProductionPlanReadsAttachmentsForClaudeAndOnlyCountsThemForOpenAI(t *testing.T) {
	t.Parallel()
	two := `[{"id":"a1","name":"x.png","mime":"image/png","size":3,"path":"/x.png"},{"id":"a2","name":"y.png","mime":"image/png","size":3,"path":"/y.png"}]`
	pr := newProdRig(t)
	pr.attach(two)
	plan, err := pr.ports().Plan(context.Background(), key, false)
	if err != nil || len(plan.Attachments) != 2 || string(plan.Attachments[1].Bytes) != "bytes-a2" || plan.Attachments[0].MIME != "image/png" {
		t.Fatalf("%v %d", err, len(plan.Attachments))
	}
	if strings.Join(pr.env.attachRead, ",") != "a1,a2" {
		t.Fatalf("%v", pr.env.attachRead)
	}

	pr = newProdRig(t)
	pr.attach(`[{"id":"a1"}]`)
	plan, err = pr.ports().Plan(context.Background(), key, false)
	if err != nil || len(plan.Attachments) != 0 {
		t.Fatalf("a list the Rust daemon could not decode counts as no attachments: %v %d", err, len(plan.Attachments))
	}

	pr = newProdRig(t)
	pr.exec("UPDATE bots SET kind='openai-api', model='gpt-6.2-sol' WHERE id='b'")
	pr.attach(two)
	plan, err = pr.ports().Plan(context.Background(), key, false)
	if err != nil || !plan.OpenAI || len(plan.Attachments) != 2 || len(pr.env.attachRead) != 0 {
		t.Fatalf("%v %+v %v", err, plan.OpenAI, pr.env.attachRead)
	}
	if plan.HTTP.Endpoint != openai.OfficialEndpoint || plan.Limits.AutoLowerEffortTurnCostMicrousd != nil {
		t.Fatalf("%v", plan.HTTP)
	}
}

func TestProductionPlanPrefersTheRuntimePolicyOverTheConfiguredWebTools(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	pr.env.search, pr.env.fetch = true, false
	pr.exec(`UPDATE bots SET runtime_override_json='{"web_search":false,"web_fetch":true}' WHERE id='b'`)
	plan, err := pr.ports().Plan(context.Background(), key, false)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := plan.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	request, err := provider.Encode("high", plan.SystemText, []core.Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	envelope, ok := request.(interface{ Options() core.Options })
	if !ok {
		t.Fatalf("%T", request)
	}
	if got := envelope.Options(); got.WebSearch || !got.WebFetch {
		t.Fatalf("the bot override must win over the configured tools: %+v", got)
	}
}

func TestProductionSameConversationAcceptsAPendingDeliveryOnlyForANativeTurn(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	pr.exec("UPDATE turns SET status='completed' WHERE id='t'")
	pr.turn("t2", "in_flight", "pending")
	tp, k2 := pr.ports(), FullKey{BotID: "b", RunID: "r", TurnID: "t2"}
	if same, err := tp.SameConversation(context.Background(), "t", k2, false); err != nil || same {
		t.Fatalf("%v %v", same, err)
	}
	if same, err := tp.SameConversation(context.Background(), "t", k2, true); err != nil || !same {
		t.Fatalf("%v %v", same, err)
	}
	pr.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b2','p','bot2','claude-api','fake2',?)", t0)
	pr.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES('c2','b2',?)", t0)
	pr.exec("UPDATE turns SET conversation_id='c2' WHERE id='t2'")
	if same, err := tp.SameConversation(context.Background(), "t", k2, true); err != nil || same {
		t.Fatalf("another conversation must not continue the proof: %v %v", same, err)
	}
}

func TestProductionExistingSessionOwnerReportsTheLiveSessionRow(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	tp := pr.ports()
	if run, exists, err := tp.ExistingSessionOwner(context.Background(), "b"); err != nil || exists || run != "" {
		t.Fatalf("%q %v %v", run, exists, err)
	}
	pr.session("t", 3, "{}")
	if run, exists, err := tp.ExistingSessionOwner(context.Background(), "b"); err != nil || !exists || run != "r" {
		t.Fatalf("%q %v %v", run, exists, err)
	}
	pr.exec("UPDATE api_bot_sessions SET retired_at=? WHERE id='s'", t0)
	if _, exists, err := tp.ExistingSessionOwner(context.Background(), "b"); err != nil || exists {
		t.Fatalf("a retired session is not an owner: %v %v", exists, err)
	}
}

func TestProductionAdmitNativeDeliveryCommitsOnlyThePlannedPendingTurn(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	pr.exec("UPDATE turns SET delivery='pending' WHERE id='t'")
	tp := pr.ports()
	if err := tp.AdmitNativeDelivery(context.Background(), key); err == nil {
		t.Fatal("delivery must not be admitted before the turn was planned")
	}
	if _, err := tp.Plan(context.Background(), key, true); err != nil {
		t.Fatal(err)
	}
	pr.exec("UPDATE projects SET path='/moved' WHERE id='p'")
	if err := tp.AdmitNativeDelivery(context.Background(), key); err == nil {
		t.Fatal("a project that moved after planning must not be admitted")
	}
	pr.exec("UPDATE projects SET path='/test' WHERE id='p'")
	if err := tp.AdmitNativeDelivery(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	if pr.scalar("SELECT delivery||':'||delivery_verified FROM turns WHERE id='t'") != "ok:1" {
		t.Fatal("the turn must be marked delivered and verified")
	}
	if err := tp.AdmitNativeDelivery(context.Background(), key); err == nil {
		t.Fatal("an already delivered turn must not be admitted twice")
	}
}

func TestProductionAdmitNativeDeliveryRollsBackDuringShutdown(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	pr.exec("UPDATE turns SET delivery='pending' WHERE id='t'")
	tp := pr.ports()
	if _, err := tp.Plan(context.Background(), key, true); err != nil {
		t.Fatal(err)
	}
	pr.shutdown()
	if err := tp.AdmitNativeDelivery(context.Background(), key); err == nil {
		t.Fatal("shutdown must refuse the admission")
	}
	if pr.scalar("SELECT delivery FROM turns WHERE id='t'") != "pending" {
		t.Fatal("the delivery mark must be rolled back")
	}
}

func TestProductionFailPendingTurnRecordsTheProviderReasonAndEmitsOnce(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	pr.exec("UPDATE turns SET delivery='pending' WHERE id='t'")
	tp := pr.ports()
	if err := tp.FailPendingTurn(context.Background(), key, &runner.ProviderInitError{Reason: "unknown_provider", ID: "x"}); err != nil {
		t.Fatal(err)
	}
	if got := pr.scalar("SELECT status||'|'||delivery||'|'||start_error FROM turns WHERE id='t'"); got != "failed|failed|api_provider_init_failed:unknown_provider" {
		t.Fatal(got)
	}
	if err := tp.FailPendingTurn(context.Background(), key, errors.New("other")); err != nil {
		t.Fatal(err)
	}
	if len(pr.events.log) != 1 || pr.events.log[0] != "turn" {
		t.Fatalf("only the transition emits: %v", pr.events.log)
	}
}

func TestProductionVerifyProofRechecksTheDurableReceiptAndRevision(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	prov := &spawnProvider{replies: []core.Response{answer("the answer")}}
	if err := pr.rt.Spawn(context.Background(), newSpawnPorts(pr.rig, prov), key); err != nil {
		t.Fatal(err)
	}
	pr.waitFinalized(key)
	pr.rt.mu.Lock()
	proof := *pr.rt.controls[key].finalized
	pr.rt.mu.Unlock()
	tp := pr.ports()
	if !tp.VerifyProof(context.Background(), &proof) {
		t.Fatal("the committed proof must verify")
	}
	stale := proof
	stale.Revision++
	if tp.VerifyProof(context.Background(), &stale) {
		t.Fatal("a proof at another revision must not verify")
	}
}

func TestProductionProgressSinkBroadcastsTurnProgress(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	pr.ports().Progress()(map[string]any{"bot_id": "b", "turn_id": "t", "revision": 1})
	events := pr.sink.EventsSnapshot()
	if len(events) != 1 || events[0].Kind != "turn_progress" || events[0].PayloadJSON != `{"bot_id":"b","revision":1,"turn_id":"t"}` {
		t.Fatalf("%+v", events)
	}
}

func TestProductionSpawnIsRefusedUntilStartupRecoveryIsReady(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	pr.rt.gate.state.Store(gatePending)
	if err := pr.prod.Spawn(context.Background(), key); !errors.Is(err, stop.APIUpstream) {
		t.Fatalf("%v", err)
	}
	if err := pr.prod.SpawnNative(context.Background(), key); !errors.Is(err, stop.APIUpstream) {
		t.Fatalf("%v", err)
	}
	if pr.env.toolCalls != 0 {
		t.Fatal("nothing may be planned before recovery is ready")
	}
}

func TestProductionSpawnInstallsARunnerThatFailsClosedWithoutANetwork(t *testing.T) {
	t.Parallel()
	pr := newProdRig(t)
	if err := pr.prod.Spawn(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	st := pr.waitJoined(key)
	if !st.JoinedOK() || st.completion != CompletionFailed {
		t.Fatalf("%+v", st)
	}
	if pr.scalar("SELECT count(*) FROM api_bot_sessions WHERE bot_id='b'") != "1" {
		t.Fatal("the session checkpoint must be durable before the first request")
	}
}

func TestProductionSQLAndPromptMatchTheRustSourcesVerbatim(t *testing.T) {
	t.Parallel()
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	runtimeSrc := read("../../../../daemon/src/api_bot/runtime.rs")
	for name, sql := range map[string]string{
		"sqlTurnPrompt": sqlTurnPrompt, "sqlTurnCacheTTL": sqlTurnCacheTTL, "sqlSameConversation": sqlSameConversation,
		"sqlTurnQueueClass": sqlTurnQueueClass, "sqlTurnScheduled": sqlTurnScheduled, "sqlTurnAttachments": sqlTurnAttachments,
		"sqlSessionLive": sqlSessionLive, "sqlSessionOwner": sqlSessionOwner, "sqlAdmitDelivery": sqlAdmitDelivery, "sqlFailPendingTurn": sqlFailPendingTurn,
	} {
		for _, part := range strings.Split(sql, kinds.APISQLList) {
			if !strings.Contains(runtimeSrc, part) {
				t.Errorf("runtime.rs drifted: %s", name)
			}
		}
	}
	retentionSrc := read("../../../../daemon/src/api_bot/retention.rs")
	gateSrc := read("../../../../daemon/src/api_bot/startup_gate.rs")
	for _, part := range strings.Split(sqlHasAPIBots, kinds.APISQLList) {
		if !strings.Contains(retentionSrc, part) || !strings.Contains(gateSrc, part) {
			t.Error("retention.rs or startup_gate.rs drifted: sqlHasAPIBots")
		}
	}
	promptSrc := strings.NewReplacer("\\n\\\n", "\n", "{host}", "H", "{dir}", "D", "{root}", "R").Replace(read("../../../../daemon/src/api_bot/prompt.rs"))
	for name, text := range map[string]string{
		"sandbox": sandboxInstructions,
		"remote":  remoteInstructions("H", "D"),
		"mapping": pathMappingNote("R"),
	} {
		if !strings.Contains(promptSrc, text) {
			t.Errorf("prompt.rs drifted: %s", name)
		}
	}
	configSrc := read("../../../../crates/am-config/src/lib.rs")
	if !strings.Contains(configSrc, `pub const OPENAI_API_BOT_MODEL: &str = "`+openAIAPIBotModel+`";`) {
		t.Error("the default openai-api model drifted")
	}
}
