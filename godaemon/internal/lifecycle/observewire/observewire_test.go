package observewire

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO projects (id, path, label, host, created_at) VALUES ('pr','/pr','pr','far','t');
INSERT INTO projects (id, path, label, host, created_at, handed_off_to) VALUES ('ph','/ph','ph','local','t','elsewhere');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, identity, env_json, model) VALUES ('b','p','k8','claude','h1','t','cc1','{}','claude-opus-5-5');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, env_json) VALUES ('bc','p','cx','codex','h2','t','{"CODEX_HOME":"~/cx"}');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, identity) VALUES ('ba','pr','ag','agy','h3','t','ag1');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bh','ph','gone','claude','h4','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, parent_bot_id) VALUES ('kid','p','kid','claude','h5','t','child','b');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, agent_status_since, pane_id, herdr_session, started_at, host, agent_name)
  VALUES ('r','b','running','working','2020-01-01T00:00:00.000Z','pane','test','2020-01-01T00:00:00.000Z','local','k8');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at, host) VALUES ('ra','ba','running','idle','pa','t','far');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at, host) VALUES ('rh','bh','running','idle','ph','t','local');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at, host) VALUES ('rk','kid','running','idle','pk','t','local');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at, prompt_text)
  VALUES ('t1','c','r','web','completed','ok','2020-01-01T00:00:00.000Z','2020-01-01T00:00:01.000Z','echo me');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m1','c','t1','assistant','hi','hook','t');
`

type fakeIdentities struct {
	home string
	ids  map[string]*ports.IdentityInfo
}

func (f fakeIdentities) ForHost(_ context.Context, host, name string) *ports.IdentityInfo {
	return f.ids[host+"/"+name]
}
func (f fakeIdentities) LocalHome() string { return f.home }

type fakeSessions struct{}

func (fakeSessions) SessionForHost(_ context.Context, host ports.HostID) (ports.SessionID, bool) {
	return "default-" + host, true
}

type recorder struct {
	flushes  []string
	pokes    []string
	lost     []string
	retired  []string
	messages []string
	turns    []string
	forgot   []string
	blocked  bool
	passes   []string
	armed    []string
	notices  []string
}

func (r *recorder) ScheduleFlushQueued(bot ports.BotID) { r.flushes = append(r.flushes, bot) }
func (r *recorder) Poke(bot string)                     { r.pokes = append(r.pokes, bot) }
func (r *recorder) ContextLost(_ context.Context, bot db.Bot, why string, failed *string) error {
	s := bot.ID + ":" + why
	if failed != nil {
		s += ":" + *failed
	}
	r.lost = append(r.lost, s)
	return nil
}
func (r *recorder) RetireContextLost(_ context.Context, bot ports.BotID, session string) {
	r.retired = append(r.retired, bot+":"+session)
}
func (r *recorder) EmitMessageAdded(_ context.Context, bot ports.BotID, m db.Message) {
	r.messages = append(r.messages, bot+":"+m.ID+":"+m.Content)
}
func (r *recorder) EmitTurn(_ context.Context, turn ports.TurnID) { r.turns = append(r.turns, turn) }
func (r *recorder) IsSet(ports.RunID) bool                        { return r.blocked }
func (r *recorder) Forget(id string)                              { r.forgot = append(r.forgot, id) }
func (r *recorder) ScheduleDeferredPass(host string)              { r.passes = append(r.passes, host) }
func (r *recorder) ArmProgress(_ context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	r.armed = append(r.armed, run+"/"+bot+"/"+turn)
}
func (r *recorder) ScheduleCodexNoticeCapture(bot ports.BotID, run ports.RunID) {
	r.notices = append(r.notices, bot+"/"+run)
}
func (r *recorder) LastWarmCompactAt(context.Context, string) (*time.Time, error) {
	at := time.Unix(7, 0)
	return &at, nil
}
func (r *recorder) CheckClaimCollision(_ context.Context, ask hookproc.ClaimAsk) error {
	return errors.New("claim:" + ask.Title)
}
func (r *recorder) SettleOwedDeliveries(context.Context, ports.BotID) error { return nil }
func (r *recorder) ClearLimitHitForBotIfOlderThan(context.Context, db.Bot, time.Time) (bool, error) {
	return true, nil
}

type noCache struct{}

func (noCache) LoadAll(context.Context) ([]quota.CacheRow, error)  { return nil, nil }
func (noCache) Save(context.Context, string, string, string) error { return nil }
func (noCache) Delete(context.Context, string) error               { return nil }

type noWindows struct{}

func (noWindows) WindowOpen(string) bool { return false }
func (noWindows) EchoOpen(string) bool   { return false }
func (noWindows) RetainRuns([]string)    {}

type childAlerts struct{ r *recorder }

func (c childAlerts) Forget(bot ports.BotID) { c.r.forgot = append(c.r.forgot, "alerts:"+bot) }

type quotaIDs struct{}

func (quotaIDs) IdentityForHost(_, name string) (quota.IdentityCfg, bool) {
	if name == "cc1" {
		return quota.IdentityCfg{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.cc1"}}, true
	}
	return quota.IdentityCfg{}, false
}
func (quotaIDs) HostToolsDetected(string) bool { return true }

type quotaHosts struct{}

func (quotaHosts) IsCurrent(*quota.Fence) bool { return true }

type env struct {
	t       *testing.T
	store   *db.CoreStore
	home    string
	auth    *hostauth.Manager
	herdr   *portstest.FakeHerdrPort
	sink    *portstest.FakeEventSink
	probe   *portstest.FakePaneProbe
	rec     *recorder
	gaps    *gaps
	roots   RootDeps
	clients RunClients
	counts  *lcaux.BackgroundCounts
	clock   *portstest.FakeClock
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, store: store, home: home, rec: &recorder{}, gaps: &gaps{calls: map[string]int{}}}
	e.auth = hostauth.New(home, hostauth.Hooks{})
	e.auth.Apply([]hosts.HostCfg{{Name: "far", SSH: "far.example", HerdrSession: "am"}})
	log := portstest.NewCallLog()
	e.herdr = portstest.NewFakeHerdrPort(log)
	e.sink = portstest.NewFakeEventSink(log)
	e.probe = portstest.NewFakePaneProbe()
	e.clock = portstest.NewFakeClock(time.Now().UnixMilli())
	e.counts = lcaux.NewBackgroundCounts(e.clock)
	ids := fakeIdentities{home: home, ids: map[string]*ports.IdentityInfo{
		"local/cc1": {Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.cc1", "CODEX_HOME": "~/idcx"}},
		"far/ag1":   {Name: "ag1", Kind: "agy", Env: map[string]string{"HOME": "~/ag1"}},
	}}
	e.roots = RootDeps{Store: store, Files: localfs.New(), Identities: ids, Remote: e.gaps}
	e.clients = RunClients{Store: store, Hosts: e.auth, Sessions: fakeSessions{}, Herdr: e.herdr}
	return e
}

func (e *env) bot(id string) db.Bot {
	e.t.Helper()
	var b *db.Bot
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		b, err = db.Fetch[db.Bot](context.Background(), q, id)
		return err
	}); err != nil || b == nil {
		e.t.Fatalf("bot %s: %v", id, err)
	}
	return *b
}

func (e *env) run(id string) db.Run {
	e.t.Helper()
	var r *db.Run
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		r, err = db.Fetch[db.Run](context.Background(), q, id)
		return err
	}); err != nil || r == nil {
		e.t.Fatalf("run %s: %v", id, err)
	}
	return *r
}

func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), query, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) write(path, body string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) transcriptHost() transcript.Host {
	return NewTranscriptHost(TranscriptDeps{
		Clients: e.clients, Roots: e.roots, Homes: e.auth, Exec: portstest.NewFakeHostExecPort(portstest.NewCallLog()),
		Probe: e.probe, Sink: e.sink, Messages: e.rec, Loss: e.rec, Queue: e.rec, Nudges: e.rec,
		Child: e.gaps, CacheClock: cacheclock.New(noWindows{}, e.clock), Agy: e.gaps,
	})
}

func (e *env) hookHost() hookproc.Host {
	store := quota.NewStore(e.t.TempDir(), quotaIDs{}, quotaHosts{}, noCache{}, func(string, map[string]any) {})
	return NewHookHost(HookDeps{
		Roots: e.roots, Hosts: e.auth, Sink: e.sink, Messages: e.rec, Queue: e.rec, KeepWarm: e.rec, Loss: e.rec,
		Nudges: e.rec, Reconcile: e.rec, Progress: e.rec, Claims: e.rec, Owed: e.rec, Tools: nil, Quotas: store,
		QuotaIDs: quotaIDs{}, Limits: e.rec, Agy: e.gaps, Notices: e.rec, Permission: e.gaps, Asks: e.gaps,
		Statusline: e.gaps, Background: e.gaps,
	})
}

func eq[T comparable](t *testing.T, got, want T, msg string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", msg, got, want)
	}
}

func TestCaptureParserCarriesTheRuntimeModeAndTheClaudeRules(t *testing.T) {
	p := NewCaptureParser(ports.ModeReplay)
	eq(t, p.PortMode(), ports.ModeReplay, "mode")
	eq(t, NewCaptureParser(ports.ModeLive).PortMode(), ports.ModeLive, "live mode")
	if !p.StillBusy("✻ Thinking… (3s · esc to interrupt)\n") {
		t.Fatal("the claude spinner is not seen as busy")
	}
	reply, ok := p.ExtractReply("❯ hi\n\n⏺ hello there\n")
	if !ok || reply != "hello there" {
		t.Fatalf("reply = %q, %v", reply, ok)
	}
}

func TestRootsResolveBotEnvOverIdentityOverTheDefault(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	dir, ok := e.roots.CodexHome(ctx, e.bot("bc"))
	eq(t, dir, e.home+"/cx", "bot env CODEX_HOME")
	eq(t, ok, true, "known")
	dir, _ = e.roots.CodexHome(ctx, e.bot("b"))
	eq(t, dir, e.home+"/idcx", "identity CODEX_HOME")
	dir, _ = e.roots.CodexHome(ctx, e.bot("kid"))
	eq(t, dir, e.home+"/.codex", "default CODEX_HOME")
	dir, _ = e.roots.ClaudeConfigDir(ctx, e.bot("b"))
	eq(t, dir, e.home+"/.cc1", "identity CLAUDE_CONFIG_DIR")
	dir, _ = e.roots.ClaudeConfigDir(ctx, e.bot("kid"))
	eq(t, dir, e.home+"/.claude", "default CLAUDE_CONFIG_DIR")
	if _, ok := e.roots.LocalCodexHome(ctx, e.bot("ba")); ok {
		t.Fatal("a remote bot has no local codex home")
	}
	if _, ok := e.roots.AgyHome(ctx, e.bot("ba")); ok {
		t.Fatal("a remote agy home without a cached host HOME must stay unknown")
	}
	eq(t, e.gaps.calls["hosts.cached_home"], 1, "the cached-home gap was asked")
}

func TestTranscriptAllowedOnlyUnderTheBotsOwnRoots(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	own := e.home + "/.cc1/projects/x/s.jsonl"
	foreign := e.home + "/.claude/projects/x/s.jsonl"
	e.write(own, "{}\n")
	e.write(foreign, "{}\n")
	h := e.hookHost()
	if !h.TranscriptAllowed(ctx, e.bot("b"), own) || !h.LocalTranscriptAllowed(ctx, e.bot("b"), own) {
		t.Fatal("the bot's own transcript is refused")
	}
	if h.TranscriptAllowed(ctx, e.bot("b"), foreign) {
		t.Fatal("another identity's transcript is accepted")
	}
	if h.LocalTranscriptAllowed(ctx, e.bot("ba"), own) {
		t.Fatal("a remote bot passes the local check")
	}
}

func TestLocalCodexRolloutPathFindsTheSessionLogAndTheRemoteReadIsRefused(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	sid := "0199aaaa-bbbb-cccc-dddd-eeeeffff0000"
	log := e.home + "/cx/sessions/2026/12/10/rollout-2026-12-10T00-00-00-" + sid + ".jsonl"
	e.write(log, "{}\n")
	a := NewTranscriptAccess(ports.ModeReplay, e.roots)
	eq(t, a.PortMode(), ports.ModeReplay, "mode")
	path, ok, err := a.LocalCodexRolloutPath(ctx, "bc", sid)
	if err != nil || !ok || path != log {
		t.Fatalf("path = %q, %v, %v", path, ok, err)
	}
	if _, ok, _ := a.LocalCodexRolloutPath(ctx, "nobody", sid); ok {
		t.Fatal("an unknown bot has a rollout")
	}
	var pe *ports.PortError
	if _, ok, err := a.RemoteCodexRolloutRead(ctx, "ra", "ba", sid, nil, 10); ok || !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("remote read = %v, %v", ok, err)
	}
	if _, ok, err := a.ReadSessionTranscript(ctx, "b", "claude", sid, nil, 10); ok || !errors.As(err, &pe) {
		t.Fatalf("session transcript = %v, %v", ok, err)
	}
}

func TestRunClientReadsThroughTheHerdrPortWithTheRunsFenceAndSession(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.herdr.SetScreen("pane", "hello")
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", Status: "idle"})
	c, err := e.clients.For(ctx, e.run("r"))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, c.Session(), "test", "the run's own session wins")
	eq(t, c.Fence().HostID, "local", "fence host")
	read, err := c.Read(ctx, "pane", "recent_unwrapped", 160)
	if err != nil || read.Text != "hello" {
		t.Fatalf("read = %+v, %v", read, err)
	}
	status, ok, err := c.AgentStatus(ctx, "pane")
	if err != nil || !ok || status != "idle" {
		t.Fatalf("status = %q, %v, %v", status, ok, err)
	}
	if _, ok, _ := c.AgentStatus(ctx, "nope"); ok {
		t.Fatal("a missing agent has a status")
	}
	far, err := e.clients.For(ctx, e.run("ra"))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, far.Session(), "default-far", "a run without a session falls back to the host's")
	eq(t, far.Fence().HostID, "far", "remote fence")
	if _, err := e.clients.For(ctx, e.run("rh")); !errors.Is(err, ErrHandedOff) {
		t.Fatalf("a handed-off bot got a client: %v", err)
	}
}

func TestTargetEpochIsOnlyKnownForACurrentRemoteFence(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	local, _ := e.auth.Fence(ctx, "local")
	if _, ok := TargetEpoch(e.auth, *local); ok {
		t.Fatal("the local host has a target epoch")
	}
	far, _ := e.auth.Fence(ctx, "far")
	got, ok := TargetEpoch(e.auth, *far)
	want := hosts.TargetEpoch(hosts.HostCfg{Name: "far", SSH: "far.example", HerdrSession: "am"})
	if !ok || got != want {
		t.Fatalf("epoch = %d, %v; want %d", got, ok, want)
	}
	e.auth.Reconnect("far")
	if _, ok := TargetEpoch(e.auth, *far); ok {
		t.Fatal("a stale fence still reports an epoch")
	}
}

func (e *env) tracker() *observed.Tracker {
	parser := NewCaptureParser(ports.ModeReplay)
	host := NewObservedHost(ObservedDeps{Clients: e.clients, Sink: e.sink, Queue: e.rec, Background: e.counts,
		Blocked: e.rec, Alerts: childAlerts{e.rec}})
	return observed.New(observed.Deps{Store: e.store, Clock: e.clock, Locks: appstate.NewBotLocks(), Host: host,
		Screen: NewObservedScreen(parser), Compacting: compacting.New(), Interrupt: "interrupted by user"})
}

func TestTheObservedTrackerSettlesAStaleRunThroughTheRealAdapters(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.herdr.SetScreen("pane", "hello\n────────\n❯ \n────────\n  ⏵⏵ accept edits on")
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", Status: "idle"})
	e.counts.Record("r", 0)
	tr := e.tracker()
	ok, err := tr.SettleStaleWorking(ctx, e.run("r"))
	if err != nil || !ok {
		t.Fatalf("settle = %v, %v", ok, err)
	}
	eq(t, e.run("r").AgentStatus, "idle", "status")
	eq(t, len(e.rec.flushes), 1, "flush scheduled through the queue adapter")
	eq(t, len(e.sink.StatusChangesSnapshot()), 1, "bot_status pushed through the sink")
}

func TestABusyClaudeFooterBlocksTheSettleThroughTheRealScreenRules(t *testing.T) {
	e := newEnv(t)
	e.herdr.SetScreen("pane", "working\n✻ Thinking… (3s · esc to interrupt)\n\n────────\n❯ \n────────\n  ⏵⏵ accept edits on")
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", Status: "idle"})
	e.counts.Record("r", 0)
	ok, err := e.tracker().SettleStaleWorking(context.Background(), e.run("r"))
	if err != nil || ok {
		t.Fatalf("settle = %v, %v", ok, err)
	}
	eq(t, e.run("r").AgentStatus, "working", "status")
}

const stuckThinkingScreen = "❯ 看看狀態\n✻ Thinking…\n⏺ 短回覆。\n\n✻ Baked for 2m 13s · done 17:22\n────────\n❯ \n────────\n  ⏵⏵ bypass permissions on (shift+tab to cycle)"

const liveThinkingScreen = "❯ 看看狀態\n✽ Determining… (12s · ↓ 542 tokens)\n────────\n❯ \n────────\n  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt"

func TestStuckThinkingScreenSettlesToIdleAfterTwoIdleReadings(t *testing.T) {
	e := newEnv(t)
	e.herdr.SetScreen("pane", stuckThinkingScreen)
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", Status: "working"})
	e.counts.Record("r", 0)
	tr := e.tracker()
	ok, err := tr.SettleStaleWorking(context.Background(), e.run("r"))
	if err != nil || ok {
		t.Fatalf("first reading settle = %v, %v", ok, err)
	}
	e.clock.Advance(3 * time.Second)
	ok, err = tr.SettleStaleWorking(context.Background(), e.run("r"))
	if err != nil || !ok {
		t.Fatalf("second reading settle = %v, %v", ok, err)
	}
	eq(t, e.run("r").AgentStatus, "idle", "status")
}

func TestLiveThinkingScreenStaysWorking(t *testing.T) {
	e := newEnv(t)
	e.herdr.SetScreen("pane", liveThinkingScreen)
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", Status: "working"})
	e.counts.Record("r", 0)
	tr := e.tracker()
	for i := 0; i < 2; i++ {
		ok, err := tr.SettleStaleWorking(context.Background(), e.run("r"))
		if err != nil || ok {
			t.Fatalf("call %d settle = %v, %v", i, ok, err)
		}
		e.clock.Advance(3 * time.Second)
	}
	eq(t, e.run("r").AgentStatus, "working", "status")
}

func TestStuckScreenStaysWorkingWithEscFooter(t *testing.T) {
	escScreen := strings.Replace(stuckThinkingScreen, "cycle)", "cycle) · esc to interrupt", 1)
	for _, tc := range []struct {
		name   string
		screen string
	}{
		{"esc footer", escScreen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.herdr.SetScreen("pane", tc.screen)
			e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", Status: "working"})
			e.counts.Record("r", 0)
			tr := e.tracker()
			ok, err := tr.SettleStaleWorking(context.Background(), e.run("r"))
			if err != nil || ok {
				t.Fatalf("first settle = %v, %v", ok, err)
			}
			e.clock.Advance(3 * time.Second)
			ok, err = tr.SettleStaleWorking(context.Background(), e.run("r"))
			if err != nil || ok {
				t.Fatalf("second settle = %v, %v", ok, err)
			}
			eq(t, e.run("r").AgentStatus, "working", "status")
		})
	}
}

func TestResumedRunWithoutTurnOrHookActivitySettlesQuickly(t *testing.T) {
	e := newEnv(t)
	since := time.Now().Add(-20 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b2','p','rs','claude','h9','t')")
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,agent_status_since,pane_id,herdr_session,started_at,host) VALUES ('rr','b2','running','working',?,'pane2','test','2020-01-01T00:00:00.000Z','local')", since)
	e.exec("INSERT INTO hook_events (id,bot_id,provider,source,body_json,received_at,processed_at) VALUES ('hrr','b2','claude','http',?,'2020-01-01T00:00:00.000Z','2020-01-01T00:00:00.000Z')", `{"run_id":"rr","payload":{"hook_event_name":"SessionStart"}}`)
	e.herdr.SetScreen("pane2", stuckThinkingScreen)
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane2", PaneID: "pane2", Status: "working"})
	e.counts.Record("rr", 0)
	tr := e.tracker()
	ok, err := tr.SettleStaleWorking(context.Background(), e.run("rr"))
	if err != nil || ok {
		t.Fatalf("first reading settle = %v, %v", ok, err)
	}
	e.clock.Advance(3 * time.Second)
	ok, err = tr.SettleStaleWorking(context.Background(), e.run("rr"))
	if err != nil || !ok {
		t.Fatalf("second reading settle = %v, %v", ok, err)
	}
	eq(t, e.run("rr").AgentStatus, "idle", "status")
}

func TestResumedRunWithHookActivityAfterSessionStartDoesNotSettleQuickly(t *testing.T) {
	e := newEnv(t)
	since := time.Now().Add(-20 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b2','p','rs','claude','h9','t')")
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,agent_status_since,pane_id,herdr_session,started_at,host) VALUES ('rn','b2','running','working',?,'pane3','test','2020-01-01T00:00:00.000Z','local')", since)
	e.exec("INSERT INTO hook_events (id,bot_id,provider,source,body_json,received_at,processed_at) VALUES ('hrn1','b2','claude','http',?,'2020-01-01T00:00:00.000Z','2020-01-01T00:00:00.000Z')", `{"run_id":"rn","payload":{"hook_event_name":"SessionStart"}}`)
	e.exec("INSERT INTO hook_events (id,bot_id,provider,source,body_json,received_at,processed_at) VALUES ('hrn2','b2','claude','http',?,'2020-01-01T00:01:00.000Z','2020-01-01T00:01:00.000Z')", `{"run_id":"rn","payload":{"hook_event_name":"PreToolUse"}}`)
	e.herdr.SetScreen("pane3", "hello\n────────\n❯ \n────────\n  ⏵⏵ accept edits on")
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane3", PaneID: "pane3", Status: "working"})
	e.counts.Record("rn", 0)
	tr := e.tracker()
	for i := 0; i < 2; i++ {
		ok, err := tr.SettleStaleWorking(context.Background(), e.run("rn"))
		if err != nil || ok {
			t.Fatalf("call %d settle = %v, %v", i, ok, err)
		}
		e.clock.Advance(3 * time.Second)
	}
	eq(t, e.run("rn").AgentStatus, "working", "status")
}

type timelineGateHost struct{ turns []ports.TurnID }

func (h *timelineGateHost) LiveApply(ports.RunID, ports.MonoTime) poller.LiveApply {
	return poller.LiveApply{}
}
func (h *timelineGateHost) StartedByCLI(context.Context, db.Bot, string) bool { return false }
func (h *timelineGateHost) ReadPane(context.Context, db.Run, ports.PaneReadSource, uint32) (string, error) {
	return "", nil
}
func (h *timelineGateHost) ArmProgress(context.Context, ports.RunID, ports.BotID, ports.TurnID) {}
func (h *timelineGateHost) EmitMessageAdded(context.Context, ports.BotID, db.Message)           {}
func (h *timelineGateHost) EmitTurn(_ context.Context, turn ports.TurnID) {
	h.turns = append(h.turns, turn)
}

func stuckFixture(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/stuck-thinking-screen.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestResumedStuckTimelineGateAndSettleWithUnknownBackground(t *testing.T) {
	e := newEnv(t)
	since := time.Now().Add(-20 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b2','p','rs','claude','h9','t')")
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,agent_status_since,pane_id,herdr_session,started_at,host) VALUES ('rr','b2','running','working',?,'pane2','test','2020-01-01T00:00:00.000Z','local')", since)
	e.exec("INSERT INTO hook_events (id,bot_id,provider,source,body_json,received_at,processed_at) VALUES ('hrr','b2','claude','http',?,'2020-01-01T00:00:00.000Z','2020-01-01T00:00:00.000Z')", `{"run_id":"rr","payload":{"hook_event_name":"SessionStart"}}`)
	e.herdr.SetScreen("pane2", stuckFixture(t))
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane2", PaneID: "pane2", Status: "working"})
	tr := e.tracker()
	if !tr.ScreenProvesIdle(context.Background(), e.run("rr")) {
		t.Fatal("screen with a done row and a clean footer proves idle even when the background count is unknown")
	}
	host := &timelineGateHost{}
	x := poller.NewExternalTurns(poller.ExternalDeps{
		DB: e.store, Clock: e.clock, Locks: appstate.NewBotLocks(), State: poller.StoreState{Store: e.store},
		Host: host, IdleEvidence: tr.ScreenProvesIdle,
	})
	x.Begin(context.Background(), e.run("rr"))
	eq(t, len(host.turns), 0, "emitted turns")
	var turns int64
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT COUNT(*) FROM turns WHERE run_id='rr'")
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(db.StrictDests(&turns)...)
	}); err != nil {
		t.Fatal(err)
	}
	eq(t, turns, int64(0), "turns")
	ok, err := tr.SettleStaleWorking(context.Background(), e.run("rr"))
	if err != nil || ok {
		t.Fatalf("first reading settle = %v, %v", ok, err)
	}
	e.clock.Advance(3 * time.Second)
	ok, err = tr.SettleStaleWorking(context.Background(), e.run("rr"))
	if err != nil || !ok {
		t.Fatalf("second reading settle = %v, %v", ok, err)
	}
	eq(t, e.run("rr").AgentStatus, "idle", "status")
}

func TestStuckFixtureStaysWorkingWhenUnknownCountHasNoDoneRow(t *testing.T) {
	fixture := stuckFixture(t)
	for _, tc := range []struct {
		name   string
		screen string
	}{
		{"no done row", strings.Replace(fixture, "✻ Baked for 2m 33s · done 17:13", "⏺ 一行回覆。", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			since := time.Now().Add(-20 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
			e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b2','p','rs','claude','h9','t')")
			e.exec("INSERT INTO runs (id,bot_id,state,agent_status,agent_status_since,pane_id,herdr_session,started_at,host) VALUES ('rr','b2','running','working',?,'pane2','test','2020-01-01T00:00:00.000Z','local')", since)
			e.exec("INSERT INTO hook_events (id,bot_id,provider,source,body_json,received_at,processed_at) VALUES ('hrr','b2','claude','http',?,'2020-01-01T00:00:00.000Z','2020-01-01T00:00:00.000Z')", `{"run_id":"rr","payload":{"hook_event_name":"SessionStart"}}`)
			e.herdr.SetScreen("pane2", tc.screen)
			e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane2", PaneID: "pane2", Status: "working"})
			tr := e.tracker()
			if tr.ScreenProvesIdle(context.Background(), e.run("rr")) {
				t.Fatal("screen must not prove idle")
			}
			for i := 0; i < 2; i++ {
				ok, err := tr.SettleStaleWorking(context.Background(), e.run("rr"))
				if err != nil || ok {
					t.Fatalf("call %d settle = %v, %v", i, ok, err)
				}
				e.clock.Advance(3 * time.Second)
			}
			eq(t, e.run("rr").AgentStatus, "working", "status")
		})
	}
}

func TestCompletedTurnSettlesIdleWithRunningBackgroundShell(t *testing.T) {
	e := newEnv(t)
	screen := strings.Replace(stuckFixture(t), "⏵⏵ bypass permissions on (shift+tab to cycle)", "⏵⏵ bypass permissions on · 1 shell · ← for agents", 1)
	e.herdr.SetScreen("pane", screen)
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", Status: "working"})
	e.counts.Record("r", 1)
	tr := e.tracker()
	if !tr.ScreenProvesIdle(context.Background(), e.run("r")) {
		t.Fatal("done row with a running background shell must prove idle for queue purposes")
	}
	ok, err := tr.SettleStaleWorking(context.Background(), e.run("r"))
	if err != nil || ok {
		t.Fatalf("first reading settle = %v, %v", ok, err)
	}
	e.clock.Advance(3 * time.Second)
	ok, err = tr.SettleStaleWorking(context.Background(), e.run("r"))
	if err != nil || !ok {
		t.Fatalf("second reading settle = %v, %v", ok, err)
	}
	eq(t, e.run("r").AgentStatus, "idle", "status")
}

func TestInterruptedQuestionSettlesUnknownRunToIdle(t *testing.T) {
	e := newEnv(t)
	raw, err := os.ReadFile("testdata/interrupted-question-screen.txt")
	if err != nil {
		t.Fatal(err)
	}
	screen := string(raw)
	e.herdr.SetScreen("pane", strings.Replace(screen, "\n❯\n", "\n❯ draft\n", 1))
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", Status: "idle"})
	tr := e.tracker()
	if tr.ScreenProvesIdle(context.Background(), e.run("r")) {
		t.Fatal("a draft in the composer must not prove idle")
	}
	e.herdr.SetScreen("pane", screen)
	e.exec(`UPDATE runs SET agent_status='unknown' WHERE id='r'`)
	e.exec(`UPDATE runs SET agent_status_since='2020-01-01T00:00:00.000Z' WHERE id='r'`)
	e.exec(`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at, prompt_text)
		VALUES ('t2','c','r','web','failed','ok','2020-01-01T00:00:02.000Z','2020-01-01T00:00:03.000Z','ask')`)
	if !tr.ScreenProvesIdle(context.Background(), e.run("r")) {
		t.Fatal("empty prompt after a declined question must prove idle")
	}
	ok, err := tr.SettleStaleWorking(context.Background(), e.run("r"))
	if err != nil || ok {
		t.Fatalf("first reading settle = %v, %v", ok, err)
	}
	e.clock.Advance(3 * time.Second)
	ok, err = tr.SettleStaleWorking(context.Background(), e.run("r"))
	if err != nil || !ok {
		t.Fatalf("second reading settle = %v, %v", ok, err)
	}
	eq(t, e.run("r").AgentStatus, "idle", "status")
}

func TestObservedHostForwardsBlockedReasonsAndChildAlerts(t *testing.T) {
	e := newEnv(t)
	h := NewObservedHost(ObservedDeps{Clients: e.clients, Sink: e.sink, Queue: e.rec, Background: e.counts,
		Blocked: e.rec, Alerts: childAlerts{e.rec}})
	if _, ok := h.KnownBackgroundJobs("r"); ok {
		t.Fatal("an unrecorded run has a known count")
	}
	e.counts.Record("r", 2)
	n, ok := h.KnownBackgroundJobs("r")
	eq(t, n, 2, "count")
	eq(t, ok, true, "known")
	e.rec.blocked = true
	eq(t, h.BlockedReasonSet("r"), true, "blocked reason")
	h.ForgetBlockedReason("r")
	h.ForgetChildAlerts("b")
	eq(t, strings.Join(e.rec.forgot, ","), "r,alerts:b", "forgets")
	ran := false
	local, _ := e.auth.Fence(context.Background(), "local")
	ok, err := h.RunIfCurrent(context.Background(), *local, func(context.Context) error { ran = true; return nil })
	if err != nil || !ok || !ran {
		t.Fatalf("RunIfCurrent = %v, %v, ran %v", ok, err, ran)
	}
}

func TestConsumeResumeVerifiesOrReportsTheLostContext(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	h := e.transcriptHost()
	bot := transcript.BotRow{ID: "b", Name: "k8", Kind: "claude"}
	want := "sess-1"
	e.exec("UPDATE runs SET resume_session_id = ? WHERE id = 'r'", want)
	if err := h.ConsumeResume(ctx, bot, transcript.RunRow{ID: "r", BotID: "b", ResumeSessionID: &want}, "sess-1"); err != nil {
		t.Fatal(err)
	}
	r := e.run("r")
	if r.ResumeSessionID != nil || r.ResumeOutcome == nil || *r.ResumeOutcome != "verified" {
		t.Fatalf("run = %+v", r)
	}
	eq(t, strings.Join(e.rec.retired, ","), "b:sess-1", "retired")
	eq(t, len(e.rec.flushes), 1, "flush")
	eq(t, len(e.rec.pokes), 1, "poke")

	e.exec("UPDATE runs SET resume_session_id = ?, resume_outcome = NULL, native_session_id = NULL WHERE id = 'r'", want)
	if err := h.ConsumeResume(ctx, bot, transcript.RunRow{ID: "r", BotID: "b", ResumeSessionID: &want}, "other"); err != nil {
		t.Fatal(err)
	}
	eq(t, *e.run("r").ResumeOutcome, "mismatch", "outcome")
	eq(t, strings.Join(e.rec.lost, ","), "b:resume_mismatch:sess-1", "context lost")

	if err := h.ConsumeResume(ctx, bot, transcript.RunRow{ID: "r", BotID: "b", ResumeSessionID: &want}, "other"); err != nil {
		t.Fatal(err)
	}
	eq(t, len(e.rec.flushes), 2, "an already consumed resume has no side effects")
}

func TestTranscriptHostResolvesSitesHomesAndRoots(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	h := e.transcriptHost()
	site, ok, err := h.SiteFor(ctx, transcript.BotRow{ID: "ba"}, transcript.RunRow{ID: "ra"})
	if err != nil || !ok || site.Host != "far" || site.IsLocal() {
		t.Fatalf("site = %+v, %v, %v", site, ok, err)
	}
	home, err := h.GrokHome(ctx, transcript.BotRow{ID: "b"})
	if err != nil || home != e.home+"/.grok" {
		t.Fatalf("grok home = %q, %v", home, err)
	}
	e.exec(`UPDATE bots SET env_json = '{"CLAUDE_CONFIG_DIR":"~/own"}' WHERE id = 'b'`)
	cc1 := "cc1"
	roots, err := h.ClaudeRoots(ctx, transcript.BotRow{ID: "b", Identity: &cc1}, transcript.RunRow{ID: "r", BotID: "b"})
	if err != nil || strings.Join(roots, ",") != e.home+"/own,"+e.home+"/.cc1,"+e.home+"/.claude" {
		t.Fatalf("roots = %v, %v", roots, err)
	}
	roots, _ = h.ClaudeRoots(ctx, transcript.BotRow{ID: "kid"}, transcript.RunRow{ID: "rk", BotID: "kid"})
	eq(t, strings.Join(roots, ","), e.home+"/.claude", "duplicates collapse")
	agy, ok, err := h.AgyHome(ctx, transcript.BotRow{ID: "b"}, transcript.RunRow{ID: "r", BotID: "b"})
	if err != nil || !ok || agy != e.home {
		t.Fatalf("agy home = %q, %v, %v", agy, ok, err)
	}
}

func TestHerdrSessionComesFromTheClaudeAgentBoundToThePane(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	h := e.transcriptHost()
	pane, name := "pane", "k8"
	row := transcript.RunRow{ID: "r", BotID: "b", PaneID: &pane, AgentName: &name}
	if _, ok := h.HerdrSession(ctx, row); ok {
		t.Fatal("no agent, yet a session")
	}
	sid := "11111111-2222-3333-4444-555555555555"
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "k8", Kind: "codex", PaneID: "pane", AgentSession: &ports.HerdrAgentSession{Value: sid}})
	if _, ok := h.HerdrSession(ctx, row); ok {
		t.Fatal("a codex agent's session was taken for claude")
	}
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "k8", Kind: "claude", PaneID: "other", AgentSession: &ports.HerdrAgentSession{Value: sid}})
	if _, ok := h.HerdrSession(ctx, row); ok {
		t.Fatal("an agent in another pane was accepted")
	}
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "k8", Kind: "claude", PaneID: "pane", AgentSession: &ports.HerdrAgentSession{Value: sid}})
	got, ok := h.HerdrSession(ctx, row)
	if !ok || got != sid {
		t.Fatalf("session = %q, %v", got, ok)
	}
}

func TestPanePIDsComeFromTheProcessDump(t *testing.T) {
	e := newEnv(t)
	rec := "  402 NUL:" + base64.StdEncoding.EncodeToString([]byte("HERDR_PANE_ID=pane\x00HERDR_SESSION=test\x00"))
	e.probe.SetDump("local", "---AM-ENV---\n---AM-LINUX-ENV---\n"+rec+"\n")
	pane, session := "pane", "test"
	pids, err := e.transcriptHost().PanePIDs(context.Background(), transcript.RunRow{ID: "r", BotID: "b", PaneID: &pane, HerdrSession: &session})
	if err != nil || len(pids) != 1 || pids[0] != 402 {
		t.Fatalf("pids = %v, %v", pids, err)
	}
}

func TestRecordRuntimeWritesTheModelTheTranscriptShows(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	h := e.transcriptHost()
	text := `{"type":"assistant","effort":"high","message":{"model":"claude-fable-5-2"}}` + "\n"
	h.RecordRuntime(ctx, transcript.BotRow{ID: "b", Name: "k8", ManagedBy: "user"}, transcript.RunRow{ID: "r", BotID: "b"}, text)
	r := e.run("r")
	if r.RuntimeModel == nil || *r.RuntimeModel != "claude-fable-5-2" || r.RuntimeEffort == nil || *r.RuntimeEffort != "high" {
		t.Fatalf("run = %v %v", r.RuntimeModel, r.RuntimeEffort)
	}
	eq(t, len(e.sink.StatusChangesSnapshot()), 1, "bot_status")
	h.RecordRuntime(ctx, transcript.BotRow{ID: "b", Name: "k8", ManagedBy: "user"}, transcript.RunRow{ID: "r", BotID: "b"}, text)
	eq(t, len(e.sink.StatusChangesSnapshot()), 1, "an unchanged runtime is not re-recorded")

	h.RecordRuntime(ctx, transcript.BotRow{ID: "kid", Name: "kid", ManagedBy: "child"}, transcript.RunRow{ID: "rk", BotID: "kid"}, text)
	if e.run("rk").RuntimeModel != nil {
		t.Fatal("a child's runtime was recorded although its settings could not follow")
	}
	eq(t, e.gaps.calls["child_runtime.follow"], 1, "the follow gap was asked")
}

func TestRecordStatusEstimatesTheAgyContextFromTheTranscript(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	h := e.transcriptHost()
	model := "gemini-4-argon"
	e.exec("UPDATE runs SET runtime_model = ? WHERE id = 'ra'", model)
	h.RecordStatus(ctx, transcript.BotRow{ID: "ba", Name: "ag"}, transcript.RunRow{ID: "ra", BotID: "ba"}, "")
	r := e.run("ra")
	if r.StatusJSON == nil || !strings.Contains(*r.StatusJSON, "gemini-4-argon") {
		t.Fatalf("status_json = %v", r.StatusJSON)
	}
	eq(t, len(e.sink.StatusChangesSnapshot()), 1, "bot_status")
	e.exec(`UPDATE runs SET status_json = '{"_agm_statusline":true}' WHERE id = 'ra'`)
	h.RecordStatus(ctx, transcript.BotRow{ID: "ba", Name: "ag"}, transcript.RunRow{ID: "ra", BotID: "ba"}, "")
	eq(t, *e.run("ra").StatusJSON, `{"_agm_statusline":true}`, "a statusLine-owned status is left alone")
}

func TestTranscriptHostEmitsTheStoredMessageAndTheTurn(t *testing.T) {
	e := newEnv(t)
	h := e.transcriptHost()
	h.MessageAdded(context.Background(), "b", "m1")
	h.MessageAdded(context.Background(), "b", "missing")
	h.TurnUpdated(context.Background(), "t1")
	eq(t, strings.Join(e.rec.messages, ","), "b:m1:hi", "messages")
	eq(t, strings.Join(e.rec.turns, ","), "t1", "turns")
	if got, err := h.EchoTexts(context.Background(), "t1"); err != nil || strings.Join(got, ",") != "echo me" {
		t.Fatalf("echo texts = %q, %v", got, err)
	}
}

func TestHookHostReachesTheSinkTheQuotaStoreAndTheHostGate(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	h := e.hookHost()
	h.Emit(ctx, "hook_fenced", map[string]any{"why": "x", "bot_id": "b"})
	ev := e.sink.EventsSnapshot()
	if len(ev) != 1 || ev[0].Kind != "hook_fenced" || ev[0].PayloadJSON != `{"bot_id":"b","why":"x"}` {
		t.Fatalf("events = %+v", ev)
	}
	h.EmitBotStatus(ctx, "b")
	eq(t, len(e.sink.StatusChangesSnapshot()), 1, "bot_status")

	fence := h.AdmittedHostFence(ctx, e.bot("ba"))
	if fence == nil || fence.HostID != "far" {
		t.Fatalf("fence = %+v", fence)
	}
	if _, ok := h.TargetEpoch(ctx, *fence); !ok {
		t.Fatal("a remote fence has no epoch")
	}
	cc1 := "cc1"
	base, err := h.ResolveQuotaBase(ctx, "local", "claude", &cc1)
	eq(t, base, "claude:cc1", "quota base")
	eq(t, err, nil, "quota base error")
	base, err = h.ResolveQuotaBase(ctx, "local", "claude", nil)
	eq(t, base, "claude", "default base")
	eq(t, err, nil, "default base error")
	eq(t, *h.IdentityForRun(e.bot("b"), nil), "cc1", "identity")

	at, err := h.LastWarmCompactAt(ctx, "b")
	if err != nil || at == nil || at.Unix() != 7 {
		t.Fatalf("warm compact = %v, %v", at, err)
	}
	h.ScheduleFlushQueued("b")
	h.PokeResumeNudge("b")
	h.ScheduleDeferredPass("far")
	h.ArmProgress(ctx, "r", "b", "t1")
	h.ScheduleCodexNoticeCapture("b", "r")
	h.RetireContextLost(ctx, "b", "s")
	h.ClearLimitHitOlderThan(ctx, e.bot("b"), time.Now())
	eq(t, strings.Join(e.rec.flushes, ",")+"|"+strings.Join(e.rec.pokes, ",")+"|"+strings.Join(e.rec.passes, ",")+"|"+
		strings.Join(e.rec.armed, ",")+"|"+strings.Join(e.rec.notices, ",")+"|"+strings.Join(e.rec.retired, ","),
		"b|b|far|r/b/t1|b/r|b:s", "forwards")
	if err := h.CheckClaimCollision(ctx, hookproc.ClaimAsk{Title: "x"}); err == nil || err.Error() != "claim:x" {
		t.Fatalf("claim = %v", err)
	}
	dir, ok := h.LocalCodexHome(ctx, e.bot("bc"))
	eq(t, dir, e.home+"/cx", "codex home")
	eq(t, ok, true, "codex home known")
}

func TestSetQuotaLandsInTheQuotaStore(t *testing.T) {
	e := newEnv(t)
	store := quota.NewStore(t.TempDir(), quotaIDs{}, quotaHosts{}, noCache{}, func(string, map[string]any) {})
	h := NewHookHost(HookDeps{Roots: e.roots, Hosts: e.auth, Quotas: store, QuotaIDs: quotaIDs{}})
	h.SetQuota(context.Background(), "local", "claude", quota.Quota{})
	if _, ok := store.Get(quota.QuotaKey("local", "claude")); !ok {
		t.Fatal("the quota did not reach the store")
	}
}

type gaps struct{ calls map[string]int }

func (g *gaps) hit(what string) error {
	g.calls[what]++
	return errors.New("not ported to Go yet")
}

func (g *gaps) CachedHome(context.Context, string) (string, bool) {
	_ = g.hit("hosts.cached_home")
	return "", false
}

func (g *gaps) Follow(context.Context, ports.BotID, *string, *string) error {
	return g.hit("child_runtime.follow")
}

func (g *gaps) AgyContextWindow(context.Context) uint64 { return config.AgyContextWindowDefault }

func (g *gaps) ObservePermissionNotification(context.Context, db.Run, time.Time) error {
	return g.hit("permission")
}

func (g *gaps) AfterTurnEnd(context.Context, hookrecv.HookBody, *string, string) error {
	return g.hit("asks")
}

func (g *gaps) AdoptStatuslineModel(context.Context, db.Run, any) { _ = g.hit("statusline") }

func (g *gaps) BackgroundStop(context.Context, db.Run, any) { _ = g.hit("background") }
