package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/botstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestEventPortsReachTheSharedBus(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := testCtx(t)
	if c.rt.EventSink.PortMode() != ports.ModeReplay || c.rt.TurnEvents.PortMode() != ports.ModeReplay {
		t.Fatal("event ports must report replay mode in the shadow runtime set")
	}
	seq, err := c.rt.EventSink.Emit(ctx, ports.EventEnvelope{Kind: "projects_changed", PayloadJSON: `{"a":1}`})
	if err != nil {
		t.Fatal(err)
	}
	backlog, ok := c.bus.Backlog(0)
	if !ok || len(backlog) != 1 || backlog[0].Seq != seq || backlog[0].Kind != "projects_changed" {
		t.Fatalf("the sink must publish on the one shared bus, got %+v ok=%v", backlog, ok)
	}
	if c.rt.EventSink.CurrentSeq() != c.bus.CurrentSeq() {
		t.Fatal("sink and bus must share one sequence")
	}
	if err := c.rt.EventSink.BotStatusChanged(ctx, "b1"); err != nil {
		t.Fatalf("wired bot status projection: %v", err)
	}
	if err := c.rt.TurnEvents.TurnChanged(ctx, "t1"); err != nil {
		t.Fatalf("wired turn projection: %v", err)
	}
	project, changed := c.events.project, c.events.in.TurnChanged
	t.Cleanup(func() { c.events.project, c.events.in.TurnChanged = project, changed })
	c.events.project, c.events.in.TurnChanged = nil, nil

	var pe *ports.PortError
	if err := c.rt.EventSink.BotStatusChanged(ctx, "b1"); !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("an unwired bot status projection must be PortUnavailable, got %v", err)
	}
	if err := c.rt.TurnEvents.TurnChanged(ctx, "t1"); !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("an unwired turn projection must be PortUnavailable, got %v", err)
	}
	var gotTurn ports.TurnID
	c.events.in.TurnChanged = func(_ context.Context, turn ports.TurnID) error { gotTurn = turn; return nil }
	if err := c.rt.TurnEvents.TurnChanged(ctx, "t1"); err != nil || gotTurn != "t1" {
		t.Fatalf("turn change must reach the input wired later, got %q %v", gotTurn, err)
	}
}

func TestTurnEventsReadTheShadowDatabase(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := testCtx(t)
	err := c.store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, "INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/p','p','local','t')"); err != nil {
			return err
		}
		bot := db.NewBot("b1", "p1", "b1", "claude", "tok", "t")
		if err := db.Insert(ctx, q, &bot); err != nil {
			return err
		}
		conv := db.NewConversation("c1", "b1", "t")
		if err := db.Insert(ctx, q, &conv); err != nil {
			return err
		}
		turn := db.NewTurn("t1", "c1", "web", "in_flight", "t")
		return db.Insert(ctx, q, &turn)
	})
	if err != nil {
		t.Fatal(err)
	}
	rx := c.turns.Subscribe()
	defer rx.Close()
	turn := ports.TurnID("t1")
	if err := c.rt.TurnEvents.Publish(ctx, ports.TurnEvent{Kind: ports.TurnEventDeliveryChanged, TurnID: &turn, State: "sent"}); err != nil {
		t.Fatal(err)
	}
	ev, err := rx.Recv(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ev.BotID != "b1" || ev.TurnID != "t1" || ev.Status != "in_flight" || ev.Delivery != "sent" {
		t.Fatalf("turn event = %+v", ev)
	}
}

func TestEveryOpenEventInputIsListedWithItsOwner(t *testing.T) {
	c := shadowCore(t, nil)
	fields := reflect.TypeOf(c.events.in)
	wired := []string{"Prompt", "ChildAlerts", "DefaultConnected", "Exits", "SyncDefault", "HookProcessor", "StatusProcessor", "Receipt", "Sessions", "RunSessions", "Restart", "MainSession", "MainConnected", "RefreshHerdrVersion", "Nudge", "Queue", "ObserveRunScreen", "RetainRunState"}
	if got := len(c.events.openInputs()); got != 0 || got != len(pendingEventInputs) {
		t.Fatalf("every event input is wired in the shadow assembly: open=%d fields=%d pending=%d", got, fields.NumField(), len(pendingEventInputs))
	}
	for _, name := range wired {
		if _, ok := fields.FieldByName(name); !ok {
			t.Fatalf("events.in.%s is not a field", name)
		}
		if slices.Contains(c.events.openInputs(), name) {
			t.Fatalf("events.in.%s must be wired in the shadow assembly", name)
		}
	}
	if got := openFields(c.events.status); len(got) != 0 || len(got) != len(pendingStatusInputs) {
		t.Fatalf("every bot_status input is wired in the shadow assembly: open=%v pending=%d", got, len(pendingStatusInputs))
	}
	if c.events.project == nil {
		t.Fatal("the bot_status projection must exist once its inputs are wired")
	}
	if c.events.runtime == nil {
		t.Fatal("the status path, close handler, worker and global loop must exist once inputs are wired")
	}
	var w8names []string
	for _, l := range c.loops {
		if knownLoops[l.name] == "W8" {
			w8names = append(w8names, l.name)
		}
	}
	if want := []string{"events-global", "hook-inbox-worker", "status-repair", "title-poller", "claude-session-watch", "upstream-update", "update-watcher"}; !reflect.DeepEqual(w8names, want) {
		t.Fatalf("W8 loops = %v, want %v", w8names, want)
	}
	pendingEventInputs["SessionPause"] = "test"
	t.Cleanup(func() { delete(pendingEventInputs, "SessionPause") })
	err := c.validate()
	if err == nil || !strings.Contains(err.Error(), "events.in.SessionPause 已接上，請把它從 pendingEventInputs 移除") {
		t.Fatalf("a wired input still listed as pending must fail validation, got %v", err)
	}
	delete(pendingEventInputs, "SessionPause")
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	c.events.in.SessionPause = nil
	if err := c.validate(); err == nil || !strings.Contains(err.Error(), "events.in.SessionPause 是 nil，也沒登記") {
		t.Fatalf("an open input that nobody owns must fail validation, got %v", err)
	}
}

const wsTestToken = "ws-wiring-token"

func wsRig(t *testing.T) (*core, string, *[]string) {
	t.Helper()
	var seen []string
	deps.Configure(deps.Deps{UIToken: auth.Fixed(wsTestToken), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	t.Cleanup(func() { liveWS.Store(nil) })
	t.Cleanup(func() { deps.SetEmitter(nil) })
	c := shadowCore(t, nil)
	srv := httptest.NewServer(routes.Handler(http.NotFoundHandler()))
	t.Cleanup(srv.Close)
	return c, srv.URL, &seen
}

func TestWSGoesToRustUnlessTheGroupIsOnAndTheCoreIsPublished(t *testing.T) {
	c, url, seen := wsRig(t)
	initialListeners := c.bus.Listeners()
	dial := func() (*websocket.Conn, int) {
		conn, resp, err := websocket.Dial(testCtx(t), url+"/ws?since=0&token="+wsTestToken, nil)
		if err != nil {
			if resp == nil {
				t.Fatal(err)
			}
			return nil, resp.StatusCode
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		return conn, http.StatusSwitchingProtocols
	}
	cases := []struct {
		name    string
		groups  string
		publish bool
	}{
		{"group off, core not published", "", false},
		{"group on, core not published", wsGroup, false},
		{"group off, core published", "drafts,outbox", true},
	}
	for _, tc := range cases {
		t.Setenv(deps.P2GroupsEnv, tc.groups)
		liveWS.Store(nil)
		if tc.publish {
			c.publishWS()
		}
		*seen = nil
		if _, code := dial(); code != http.StatusTeapot || !reflect.DeepEqual(*seen, []string{"GET /ws"}) {
			t.Fatalf("%s: /ws must go to Rust untouched, got %d %v", tc.name, code, *seen)
		}
		if n := c.bus.Listeners(); n != initialListeners {
			t.Fatalf("%s: forwarded connections must not subscribe to the Go bus, got %d, initially %d", tc.name, n, initialListeners)
		}
	}

	t.Setenv(deps.P2GroupsEnv, wsGroup)
	c.publishWS()
	*seen = nil
	if err := c.bus.Emit(context.Background(), "projects_changed", map[string]any{"n": 1}); err != nil {
		t.Fatal(err)
	}
	conn, code := dial()
	if code != http.StatusSwitchingProtocols || len(*seen) != 0 {
		t.Fatalf("with the group on Go must serve /ws itself, got %d %v", code, *seen)
	}
	conn.SetReadLimit(-1)
	_, frame, err := conn.Read(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	if string(frame) != `{"seq":1,"type":"projects_changed","data":{"n":1}}` {
		t.Fatalf("first frame = %s", frame)
	}
	if _, resp, err := websocket.Dial(testCtx(t), url+"/ws?token=wrong", nil); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a wrong token must be refused by Go, got %v", err)
	}
	for name, tc := range map[string]struct {
		url    string
		header http.Header
	}{
		"missing":         {url: url + "/ws"},
		"bot credentials": {url: url + "/ws?token=" + wsTestToken, header: http.Header{"X-Am-Bot-Id": {"b1"}, "X-Am-Bot-Token": {"fake-bot-token"}}},
	} {
		conn, resp, err := websocket.Dial(testCtx(t), tc.url, &websocket.DialOptions{HTTPHeader: tc.header})
		if conn != nil {
			_ = conn.CloseNow()
		}
		if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: WebSocket credentials must be refused: response %v, error %v", name, resp, err)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("a refused connection must not fall through to Rust, got %v", *seen)
	}
}

func TestWriteRoutesEmitOnTheGoBusOnlyWhenGoServesWS(t *testing.T) {
	c, _, _ := wsRig(t)
	t.Setenv(deps.P2GroupsEnv, "drafts")
	c.publishWS()
	if deps.CanEmit() {
		t.Fatal("with the ws group off the emitter must stay whatever main configured")
	}
	t.Setenv(deps.P2GroupsEnv, "drafts,"+wsGroup)
	c.publishWS()
	deps.EmitAfterCommit("drafts_changed", map[string]any{"key": "bot:b1"})()
	backlog, _ := c.bus.Backlog(0)
	if len(backlog) != 1 || backlog[0].Kind != "drafts_changed" {
		t.Fatalf("a write route's event must land on the bus Go's /ws reads, got %+v", backlog)
	}
}

type statusStub struct {
	mu         sync.Mutex
	hit        *quota.LimitHit
	compacting any
}

func (*statusStub) ComposerWarning(string) bool            { return false }
func (*statusStub) AgyWaiting(*string, string, uint32) any { return nil }
func (*statusStub) HookDetails(string) (any, any)          { return nil, nil }
func (*statusStub) BlockedReason(string) any               { return nil }
func (*statusStub) PromptSuggestion(string, *string) any   { return nil }
func (*statusStub) TurnErrorKind(string) *string           { return nil }
func (*statusStub) SendNowFlags(context.Context) (bool, bool) {
	return false, false
}
func (*statusStub) WindowOpen(string) bool { return false }
func (*statusStub) EchoOpen(string) bool   { return false }
func (*statusStub) RetainRuns([]string)    {}
func (s *statusStub) CompactingSince(string, time.Time) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.compacting
}
func (s *statusStub) TryLimitHitForBot(context.Context, db.Bot) (*quota.LimitHit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hit, nil
}
func (s *statusStub) set(hit *quota.LimitHit, compacting any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hit, s.compacting = hit, compacting
}

type owedStub struct{ s *statusStub }

func (o owedStub) OwedLimitHit(ctx context.Context, bot db.Bot, _ *string) *quota.LimitHit {
	hit, _ := o.s.TryLimitHitForBot(ctx, bot)
	return hit
}

func (o owedStub) OwedLimitHitThrottled(ctx context.Context, bot db.Bot, id *string) *quota.LimitHit {
	return o.OwedLimitHit(ctx, bot, id)
}

func wireStatusInputs(t *testing.T, c *core) (*statusStub, *portstest.FakeHostRuntime) {
	t.Helper()
	stub := &statusStub{}
	hosts := portstest.NewFakeHostRuntime(portstest.NewCallLog())
	c.events.status = statusInputs{
		Counts:     lcaux.NewBackgroundCounts(c.rt.Clock),
		Overlay:    stub,
		CacheClock: cacheclock.New(stub, c.rt.Clock),
		Flags:      stub,
		LimitHits:  stub,
	}
	c.rt.HostRuntime = hosts
	savedStatus, savedPorts := pendingStatusInputs, pendingPorts
	pendingStatusInputs = map[string]string{}
	pendingPorts = maps.Clone(savedPorts)
	delete(pendingPorts, "HostRuntime")
	t.Cleanup(func() { pendingStatusInputs, pendingPorts = savedStatus, savedPorts })
	return stub, hosts
}

func seedRunningBot(t *testing.T, c *core) {
	t.Helper()
	ctx := testCtx(t)
	err := c.store.Write(ctx, func(q db.CoreConn) error {
		for _, stmt := range []string{
			"INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/p','p','local','2026-10-04T00:00:00.000Z')",
			"INSERT INTO bots(id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,created_at) VALUES('b1','p1','b1','claude','[]',0,1,'tok','2026-10-04T00:00:00.000Z')",
			"INSERT INTO runs(id,bot_id,state,agent_status,workspace_id,pane_id,agent_name,herdr_session,agent_status_since,started_at) VALUES('r1','b1','running','idle','w1','p1','agent','am','2026-10-04T11:00:00.000Z','2026-10-04T10:00:00.000Z')",
		} {
			if _, err := q.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func botStatuses(t *testing.T, c *core) []map[string]any {
	t.Helper()
	backlog, _ := c.bus.Backlog(0)
	var out []map[string]any
	for _, ev := range backlog {
		if ev.Kind != botstatus.Kind {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(ev.Data(), &payload); err != nil {
			t.Fatal(err)
		}
		out = append(out, payload)
	}
	return out
}

func TestBotStatusProjectionIsBuiltFromTheInstancesOtherDomainsHandIn(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := testCtx(t)
	seedRunningBot(t, c)
	c.events.project = nil
	c.events.runtime = nil
	c.loops = slices.DeleteFunc(c.loops, func(l loop) bool { return knownLoops[l.name] == "W8" })
	c.rt.HostRuntime = nil
	if err := wireEvents(c); err != nil || c.events.project != nil || c.events.runtime != nil {
		t.Fatalf("one open input must keep the projection and the runtime unbuilt, got %v %v", c.events.project, err)
	}
	if n := eventsLoopCount(c); n != 0 {
		t.Fatalf("no W8 loop may be registered while an input is open, got %d", n)
	}
	var pe *ports.PortError
	if err := c.rt.EventSink.BotStatusChanged(ctx, "b1"); !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("an unbuilt projection must be PortUnavailable, got %v", err)
	}
	stub, hosts := wireStatusInputs(t, c)
	fakeNow := time.Date(2026, 10, 4, 11, 5, 0, 0, time.UTC)
	c.rt.Clock = portstest.NewFakeClock(ports.UnixMillis(fakeNow.UnixMilli()))
	tracker := compacting.New()
	c.lcRun.peers.Compacting = func() *compacting.Tracker { return tracker }
	c.bgCounts = lcaux.NewBackgroundCounts(c.rt.Clock)
	c.lcTurn.ledger = cacheclock.New(stub, c.rt.Clock)
	c.lcErr.hits.owed = owedStub{s: stub}
	promptSaved := c.events.in.Prompt
	c.events.in.Prompt = nil
	if err := wireEvents(c); err != nil || c.events.project == nil {
		t.Fatalf("every input wired must build the projection, got %v %v", c.events.project, err)
	}
	if c.events.runtime != nil {
		t.Fatal("the projection alone must not start the events runtime")
	}
	c.events.in.Prompt = promptSaved
	if err := wireEvents(c); err != nil || c.events.runtime == nil {
		t.Fatalf("every input wired must build the runtime, got %v %v", c.events.runtime, err)
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	pendingStatusInputs["Flags"] = "someone"
	if err := c.validate(); err == nil || !strings.Contains(err.Error(), "events.status.Flags 已接上，請把它從 pendingStatusInputs 移除") {
		t.Fatalf("a wired projection input still listed as pending must fail validation, got %v", err)
	}
	delete(pendingStatusInputs, "Flags")
	flags := c.events.status.Flags
	c.events.status.Flags = nil
	if err := c.validate(); err == nil || !strings.Contains(err.Error(), "events.status.Flags 是 nil，也沒登記在 pendingStatusInputs") {
		t.Fatalf("an open projection input that nobody owns must fail validation, got %v", err)
	}
	c.events.status.Flags = flags

	fence := ports.HostFence{HostID: "local", Generation: 1}
	hosts.SetFence("local", fence)
	hosts.SetBotSession("local", "b1", "am")
	hosts.SetConnected(fence, "am", true)
	bucket, until := "fable", "2026-10-04T14:00:00.000Z"
	stub.set(&quota.LimitHit{Message: "Fable limit", Until: &until, Bucket: &bucket}, "2026-10-04T11:05:00.000Z")
	tracker.Begin("r1", fakeNow)
	c.events.status.Counts.Record("r1", 0)
	if err := c.rt.EventSink.BotStatusChanged(ctx, "b1"); err != nil {
		t.Fatal(err)
	}
	stub.set(nil, nil)
	tracker.End("r1")
	c.events.status.Counts.Record("r1", 2)
	hosts.SetConnected(fence, "am", false)
	if err := c.rt.EventSink.BotStatusChanged(ctx, "b1"); err != nil {
		t.Fatal(err)
	}
	if err := c.rt.EventSink.BotStatusChanged(ctx, "nobody"); err != nil {
		t.Fatalf("a bot that is gone is not an error, got %v", err)
	}

	got := botStatuses(t, c)
	if len(got) != 2 {
		t.Fatalf("two emissions for b1 and none for a missing bot, got %d: %v", len(got), got)
	}
	run := func(p map[string]any) map[string]any { r, _ := p["run"].(map[string]any); return r }
	wantHit := map[string]any{"bucket": "fable", "message": "Fable limit", "until": until}
	first, second := got[0], got[1]
	if first["bot_id"] != "b1" || first["host"] != "local" || first["connected"] != true || !reflect.DeepEqual(first["limit_hit"], wantHit) {
		t.Fatalf("first bot_status = %v", first)
	}
	if r := run(first); r == nil || r["id"] != "r1" || r["background_jobs"] != float64(0) || r["compacting_since"] != "2026-10-04T11:05:00.000Z" {
		t.Fatalf("a known zero and the compacting tracker must reach run, got %v", r)
	}
	if second["connected"] != false || second["limit_hit"] != nil {
		t.Fatalf("the projection must read the live instances every time, got %v", second)
	}
	if r := run(second); r == nil || r["background_jobs"] != float64(2) || r["compacting_since"] != nil {
		t.Fatalf("later writes to the shared counts and tracker must show up, got %v", r)
	}
}

type eventsStub struct {
	mu         sync.Mutex
	statusErr  error
	statusSeen chan struct{}
	retainRuns [][]string
	retainBots [][]string
	observed   []string
	installs   []string
}

func (s *eventsStub) install(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.installs = append(s.installs, what)
}

func (*eventsStub) Client(context.Context, string, string) (events.Client, bool) { return nil, false }
func (*eventsStub) SessionFor(context.Context, string) (string, bool)            { return "main", true }
func (*eventsStub) HostConnected(context.Context, string) bool                   { return false }
func (*eventsStub) ActiveRuns(context.Context, string, string, string, string) (int, error) {
	return 0, nil
}
func (*eventsStub) ProcessFor(context.Context, hookrecv.HookBody, *string) error { return nil }
func (s *eventsStub) ProcessLocked(ctx context.Context, _ ports.BotLockGuard, _ hookrecv.HookBody) error {
	s.mu.Lock()
	s.statusErr = ctx.Err()
	s.mu.Unlock()
	close(s.statusSeen)
	return nil
}
func (*eventsStub) ClaudeWorkingReport(context.Context, db.Run) (report observed.Report, err error) {
	return report, nil
}
func (*eventsStub) OnHerdrStatus(string)                                        {}
func (*eventsStub) OnBlocked(db.Run)                                            {}
func (*eventsStub) ObserveAgentStatus(string, string)                           {}
func (*eventsStub) ObserveIdleStatus(string, string)                            {}
func (*eventsStub) CancelStall(context.Context, string)                         {}
func (*eventsStub) PokeResumeNudge(string)                                      {}
func (*eventsStub) DismissSurveyIfShown(context.Context, db.Run)                {}
func (*eventsStub) ScheduleCodexNoticeCapture(string, string)                   {}
func (*eventsStub) OnChildBlocked(db.Run)                                       {}
func (*eventsStub) Forget(string)                                               {}
func (*eventsStub) Observe(context.Context, db.Run)                             {}
func (*eventsStub) SettleFalseBlocked(context.Context, db.Run) (bool, error)    { return false, nil }
func (*eventsStub) OnIdle(db.Run)                                               {}
func (*eventsStub) OnNotIdle(db.Run)                                            {}
func (*eventsStub) Begin(context.Context, db.Run)                               {}
func (*eventsStub) DrainCoalesced(context.Context, string, string) (int, error) { return 0, nil }
func (*eventsStub) Disarm(context.Context, string)                              {}
func (*eventsStub) Arm(context.Context, string, string)                         {}
func (*eventsStub) FlushQueued(ports.BotID)                                     {}
func (*eventsStub) DeferredLive(ports.BotID)                                    {}
func (*eventsStub) Schedule(string)                                             {}
func (*eventsStub) Spawn(string, string)                                        {}
func (*eventsStub) MarkRunExited(context.Context, string, string) bool          { return false }
func (*eventsStub) ReconcileHost(context.Context, string) error                 { return nil }
func (*eventsStub) SessionForRun(context.Context, string) (string, bool)        { return "main", true }

func wireEveryEventInput(t *testing.T, c *core) *eventsStub {
	t.Helper()
	wireStatusInputs(t, c)
	stub := fillEventInputs(t, c)
	if err := wireEvents(c); err != nil {
		t.Fatal(err)
	}
	return stub
}

func fillEventInputs(t *testing.T, c *core) *eventsStub {
	t.Helper()
	stub := &eventsStub{statusSeen: make(chan struct{})}
	in := reflect.ValueOf(&c.events.in).Elem()
	for i := 0; i < in.NumField(); i++ {
		if f := in.Field(i); f.Kind() == reflect.Interface {
			f.Set(reflect.ValueOf(stub))
		}
	}
	c.events.in.TurnChanged = func(context.Context, ports.TurnID) error { return nil }
	c.events.in.MainSession = func() string { return "main" }
	c.events.in.MainConnected = func(context.Context, bool) {}
	c.events.in.DefaultConnected = func(context.Context, bool) {}
	c.events.in.SyncDefault = func(context.Context) error { return nil }
	c.events.in.RefreshHerdrVersion = func(context.Context, string) {}
	c.events.in.ReconcileAndAutostart = func(context.Context, string, bool) {}
	c.events.in.WantsReconcile = func(context.Context, string, string, map[string]any) bool { return false }
	c.events.in.RequestImmediatePass = func(string) {}
	c.events.in.Hosts = func(context.Context) []events.TitleHost {
		return []events.TitleHost{{Name: "local", Local: true}}
	}
	c.events.in.HostFence = func(_ context.Context, host string) (ports.HostFence, bool) {
		return ports.HostFence{HostID: ports.HostID(host)}, host == "local"
	}
	c.events.in.PollTitles = func(context.Context, string, string, string) {}
	c.events.in.DefaultIsUp = func() bool { return false }
	c.events.in.ClaudeIdentities = func(context.Context, string) []string { return []string{"cc1"} }
	c.events.in.IdentityConfigDir = func(_ context.Context, _, identity string) (string, error) {
		return "/home/u/.claude-" + identity, nil
	}
	c.events.in.HostTools = func(host string) (tools.HostTools, bool) {
		version, herdrCLI := "1.0.46", "herdr 0.9.3"
		return tools.HostTools{
			Tools:    map[string]tools.ToolInfo{"claude": {Installed: true}, "grok": {Installed: true, Version: &version}},
			HerdrCLI: &herdrCLI,
		}, host == "local"
	}
	c.events.in.KindDisabled = func(context.Context, string, string) bool { return false }
	c.events.in.HerdrServerVersion = func(context.Context, string) (string, bool) { return "", false }
	c.events.in.CodexChangelog = func(context.Context) (string, error) { return "## 0.157.0\n\n- x\n", nil }
	c.events.in.AgyLatest = func(context.Context) (string, error) { return "1.4.5", nil }
	c.events.in.AutoUpdateKinds = func(context.Context) []string { return []string{"grok"} }
	c.events.in.ChangelogDetected = func(context.Context, map[string]any) {}
	c.events.in.CLIUpdate = func(_ context.Context, host, kind, _ string) (string, error) {
		stub.install(kind + "@" + host)
		return "u1", nil
	}
	c.events.in.AgyInstall = func(_ context.Context, host string) (string, error) {
		stub.install("agy@" + host)
		return "1.4.5", nil
	}
	c.events.in.ObserveRunScreen = func(_ context.Context, run db.Run, kind, _ string) {
		stub.mu.Lock()
		defer stub.mu.Unlock()
		stub.observed = append(stub.observed, kind+":"+run.ID)
	}
	c.events.in.RetainRunState = func(_ context.Context, active []string) {
		stub.mu.Lock()
		defer stub.mu.Unlock()
		stub.retainRuns = append(stub.retainRuns, active)
	}
	c.events.in.RetainBotState = func(_ context.Context, live []string) {
		stub.mu.Lock()
		defer stub.mu.Unlock()
		stub.retainBots = append(stub.retainBots, live)
	}
	saved := pendingEventInputs
	pendingEventInputs = map[string]string{}
	t.Cleanup(func() { pendingEventInputs = saved })
	if open := c.events.openInputs(); len(open) != 0 {
		t.Fatalf("the test stub must cover every input, still open: %v", open)
	}
	return stub
}

func TestEventsRuntimeWaitsForEveryEventInput(t *testing.T) {
	c := shadowCore(t, nil)
	fillEventInputs(t, c)
	c.events.runtime = nil
	c.loops = slices.DeleteFunc(c.loops, func(l loop) bool { return knownLoops[l.name] == "W8" })
	promptSaved := c.events.in.Prompt
	c.events.in.Prompt = nil
	if err := wireEvents(c); err != nil {
		t.Fatal(err)
	}
	if n := eventsLoopCount(c); c.events.runtime != nil || n != 0 {
		t.Fatalf("缺一個事件輸入時 runtime 不可啟動: runtime=%v loops=%d", c.events.runtime, n)
	}
	c.events.in.Prompt = promptSaved
	wireStatusInputs(t, c)
	if err := wireEvents(c); err != nil {
		t.Fatal(err)
	}
	if n := eventsLoopCount(c); c.events.runtime == nil || n != 7 {
		t.Fatalf("輸入齊全時 runtime 必須跟著建好: runtime=%v loops=%d", c.events.runtime, n)
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
}

func eventsLoopCount(c *core) int {
	n := 0
	for _, l := range c.loops {
		if knownLoops[l.name] == "W8" {
			n++
		}
	}
	return n
}

func TestEventsRuntimeIsBuiltOnceEveryInputIsWired(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	seedRunningBot(t, c)
	c.loops = slices.DeleteFunc(c.loops, func(l loop) bool { return knownLoops[l.name] == "W8" })
	c.events.runtime = nil
	stub := wireEveryEventInput(t, c)
	rt := c.events.runtime
	if rt == nil || rt.status == nil || rt.closer == nil || rt.global == nil || rt.worker == nil || rt.statusLines == nil {
		t.Fatalf("every piece of the events runtime must exist once the inputs are wired: %+v", rt)
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range c.loops {
		if knownLoops[l.name] == "W8" {
			names = append(names, l.name)
		}
	}
	if !reflect.DeepEqual(names, []string{"events-global", "hook-inbox-worker", "status-repair", "title-poller", "claude-session-watch", "upstream-update", "update-watcher"}) {
		t.Fatalf("events loops = %v", names)
	}

	ctx := testCtx(t)
	rt.status.Status(ctx, "local", "main", herdr.Event{Event: "pane.agent_status_changed", Data: []byte(`{"pane_id":"p-none","agent_status":"working"}`)})
	projectChanges{c}.ProjectChanged(ctx)
	botStatusEmitter{c}.EmitBotStatus(ctx, "b1")
	backlog, _ := c.bus.Backlog(0)
	if len(backlog) != 2 || backlog[0].Kind != "project_changed" {
		t.Fatalf("a cleared workspace binding must announce project_changed on the shared bus, got %+v", backlog)
	}
	if got := botStatuses(t, c); len(got) != 1 || got[0]["bot_id"] != "b1" {
		t.Fatalf("status path must emit bot status through the projection, got %v", got)
	}

	herdrCLI := "herdr 0.9.2"
	localFence, err := c.hosts.auth.Fence(ctx, "local")
	if err != nil || localFence == nil {
		t.Fatalf("local fence: %v %v", localFence, err)
	}
	if !c.hosts.tools.Publish(ctx, c.hosts.auth, "local", tools.HostTools{
		Tools: map[string]tools.ToolInfo{
			"claude": {Installed: true},
			"grok":   {Installed: true},
		},
		HerdrCLI: &herdrCLI,
		ShellIdentities: []tools.Identity{{
			Name: "cc1", Kind: "claude",
			Env: map[string]string{"CLAUDE_CONFIG_DIR": t.TempDir()},
		}},
	}, *localFence) {
		t.Fatal("publish local tools")
	}

	prior, _ := c.bus.Backlog(0)
	before := c.deny.Calls()
	rt.sessions.Round(ctx)
	if c.deny.Calls() != before+2 {
		t.Fatalf("the session watch must reach the host only through the denied exec port: %d calls before, %d after", before, c.deny.Calls())
	}
	if _, err := c.hostScript(ctx, "far", "true"); err == nil || !strings.Contains(err.Error(), "找不到主機 far") {
		t.Fatalf("an unknown host must be refused before any exec, got %v", err)
	}
	backlog, _ = c.bus.Backlog(0)
	if len(backlog) != len(prior) {
		t.Fatalf("a denied probe must not emit anything, got %+v", backlog)
	}

	before = c.deny.Calls()
	emitted := rt.upstream.TickAndAutoInstall(ctx)
	if got := c.deny.Calls() - before; got != 6 {
		t.Fatalf("four upstream fetches and two version probes must each stop at the denied port, got %d", got)
	}
	byKind := map[string]map[string]any{}
	for _, ev := range emitted {
		byKind[fmt.Sprint(ev["kind"])] = ev
	}
	for _, kind := range []string{"claude", "herdr", "grok", "muse"} {
		if ev := byKind[kind]; ev == nil || ev["notify"] != "error" || ev["latest_version"] != nil {
			t.Errorf("%s: a denied fetch is reported as an unreachable upstream, got %v", kind, ev)
		}
	}
	if ev := byKind["codex"]; ev == nil || ev["latest_version"] != "0.157.0" || ev["has_update"] != false {
		t.Errorf("codex reads the changelog input and has no host: %v", ev)
	}
	backlog, _ = c.bus.Backlog(0)
	upstreamEvents := 0
	for _, ev := range backlog {
		if ev.Kind == "upstream_update" {
			upstreamEvents++
		}
	}
	if upstreamEvents != len(emitted) || upstreamEvents != len(upstreamupdate.Kinds) {
		t.Fatalf("every snapshot reaches the shared bus: %d on the bus, %d returned", upstreamEvents, len(emitted))
	}
	if _, err := os.Stat(filepath.Join(c.shadowRoot, upstreamupdate.AttemptsFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nothing was installed, so no attempt may be recorded: %v", err)
	}
	if err := (upstreamInstaller{c}).GrokUpdate(ctx, ports.HostFence{HostID: "local"}); err == nil {
		t.Fatal("grok update must stop at the denied exec port")
	}
	if v, ok := (upstreamInstaller{c}).DetectVersion(ctx, ports.HostFence{HostID: "local"}, "grok"); ok {
		t.Fatalf("the version after an install is probed again, not read from the old tool list: %q", v)
	}

	c.events.in.RetainBotState = func(_ context.Context, live []string) {
		stub.mu.Lock()
		defer stub.mu.Unlock()
		stub.retainBots = append(stub.retainBots, live)
	}
	rebuilt, err := buildUpdateWatcher(c, rt.upstream)
	if err != nil {
		t.Fatal(err)
	}
	rt.updates = rebuilt
	rt.updates.Round(ctx)
	stub.mu.Lock()
	if len(stub.retainRuns) != 1 || len(stub.retainBots) != 1 || len(stub.observed) != 0 {
		t.Fatalf("one update-watcher round prunes per-run and per-bot state once and, without a run pane reader, observes nothing: %v %v %v", stub.retainRuns, stub.retainBots, stub.observed)
	}
	stub.mu.Unlock()
	if v, ok := c.events.in.HostFence(ctx, "local"); !ok || !c.hostIsCurrent(ctx, v) || c.hostIsCurrent(ctx, ports.HostFence{HostID: "local", Generation: v.Generation + 1}) {
		t.Fatal("a fence is current only while the host keeps its generation")
	}

	c.start(context.Background())
	rt.SubmitStatusLine(hookrecv.HookBody{BotID: "b1"})
	select {
	case <-stub.statusSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("the status line was never processed")
	}
	stub.mu.Lock()
	statusErr := stub.statusErr
	stub.mu.Unlock()
	if statusErr != nil {
		t.Fatalf("a status line must run on the daemon lifetime, got a context already ended: %v", statusErr)
	}
	if c.lifetime().Err() != nil {
		t.Fatal("core lifetime must be live before shutdown")
	}
	running := c.state.Background.Unfinished()
	for _, name := range names {
		if !slices.Contains(running, name) {
			t.Errorf("loop %s is not running after start: %v", name, running)
		}
	}
	if left := c.shutdown(nil); len(left) != 0 {
		t.Fatalf("events loops must join at shutdown, still running: %v", left)
	}
	if c.lifetime().Err() == nil {
		t.Fatal("core lifetime must report cancellation after shutdown")
	}
}
