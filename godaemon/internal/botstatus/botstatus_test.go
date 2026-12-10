package botstatus

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const nowMS = 1791115200000

type noWindows struct{}

func (noWindows) WindowOpen(string) bool { return false }
func (noWindows) EchoOpen(string) bool   { return false }
func (noWindows) RetainRuns([]string)    {}

type flags struct{ codex, agy bool }

func (f flags) SendNowFlags(context.Context) (bool, bool) { return f.codex, f.agy }

type fakeHits struct {
	mu    sync.Mutex
	hit   *quota.LimitHit
	err   error
	asked []string
}

func (f *fakeHits) TryLimitHitForBot(_ context.Context, bot db.Bot) (*quota.LimitHit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, bot.ID)
	return f.hit, f.err
}

type recordingStore struct {
	*db.CoreStore
	mu    sync.Mutex
	stmts []string
}

type recordingConn struct {
	db.CoreConn
	s *recordingStore
}

func (c recordingConn) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	c.s.mu.Lock()
	c.s.stmts = append(c.s.stmts, query)
	c.s.mu.Unlock()
	return c.CoreConn.QueryContext(ctx, query, args...)
}

func (s *recordingStore) Read(fn func(q db.CoreConn) error) error {
	return s.CoreStore.Read(func(q db.CoreConn) error { return fn(recordingConn{CoreConn: q, s: s}) })
}

type fixture struct {
	t     *testing.T
	ctx   context.Context
	store *recordingStore
	bus   *eventbus.Bus
	rx    *eventbus.Receiver[eventbus.WsEvent]
	hits  *fakeHits
	hosts *portstest.FakeHostRuntime
	raw   *sql.DB
	p     *Projector
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, "")
	_ = ro.Close()
	data, err := os.ReadFile(db.Path(liveDir))
	if err != nil {
		t.Fatal(err)
	}
	shadowPath := filepath.Join(t.TempDir(), "shadow.sqlite3")
	if err := os.WriteFile(shadowPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, liveDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	core, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+shadowPath+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	clock := portstest.NewFakeClock(nowMS)
	f := &fixture{
		t:     t,
		raw:   raw,
		ctx:   context.Background(),
		store: &recordingStore{CoreStore: core},
		bus:   eventbus.NewBus(),
		hits:  &fakeHits{},
		hosts: portstest.NewFakeHostRuntime(portstest.NewCallLog()),
	}
	f.rx = f.bus.Subscribe()
	t.Cleanup(f.rx.Close)
	f.p = New(Deps{
		Store:      f.store,
		Counts:     lcaux.NewBackgroundCounts(clock),
		CacheClock: cacheclock.New(noWindows{}, clock),
		Clock:      clock,
		Flags:      flags{},
		LimitHits:  f.hits,
		Hosts:      f.hosts,
		Events:     f.bus,
	})
	f.exec("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp/p','p','2026-10-04T00:00:00.000Z')")
	return f
}

func (f *fixture) exec(stmt string, args ...any) {
	f.t.Helper()
	if err := f.store.Write(f.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(f.ctx, stmt, args...)
		return err
	}); err != nil {
		f.t.Fatalf("%s: %v", stmt, err)
	}
}

func (f *fixture) lose(table string) {
	f.t.Helper()
	if _, err := f.raw.Exec("ALTER TABLE " + table + " RENAME TO gone_" + table); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) bot(id string) {
	f.t.Helper()
	f.exec("INSERT INTO bots (id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,created_at) VALUES (?,'p',?,'claude','[]',0,1,'tok','2026-10-04T00:00:00.000Z')", id, id)
}

func (f *fixture) run(id, bot string) {
	f.t.Helper()
	f.exec("INSERT INTO runs (id,bot_id,state,agent_status,workspace_id,pane_id,agent_name,herdr_session,agent_status_since,started_at) VALUES (?,?,'running','idle','w1','p1','agent','am','2026-10-04T11:00:00.000Z','2026-10-04T10:00:00.000Z')", id, bot)
}

func (f *fixture) connect(host, bot, session string) {
	fence := ports.HostFence{HostID: host, Generation: 1}
	f.hosts.SetFence(host, fence)
	f.hosts.SetBotSession(host, bot, session)
	f.hosts.SetConnected(fence, session, true)
}

func (f *fixture) emitted() []string {
	f.t.Helper()
	var out []string
	for {
		ev, _, err := f.rx.Poll()
		if err != nil {
			return out
		}
		if ev.Kind != Kind {
			f.t.Fatalf("unexpected event kind %q", ev.Kind)
		}
		out = append(out, string(ev.Data()))
	}
}

func (f *fixture) emitOne(bot string) string {
	f.t.Helper()
	if err := f.p.Emit(f.ctx, bot); err != nil {
		f.t.Fatal(err)
	}
	got := f.emitted()
	if len(got) != 1 {
		f.t.Fatalf("want one bot_status, got %d: %v", len(got), got)
	}
	return got[0]
}

func future() *string {
	s := "2026-10-04T14:00:00.000Z"
	return &s
}

func TestABotWithoutARunIsByteExact(t *testing.T) {
	f := newFixture(t)
	f.bot("b1")
	f.connect("local", "b1", "am")
	want := `{"bot_id":"b1","connected":true,"herdr_session":null,"host":"local","limit_hit":null,"run":null}`
	if got := f.emitOne("b1"); got != want {
		t.Fatalf("payload drifted\n got %s\nwant %s", got, want)
	}
}

func TestARunningBotIsByteExact(t *testing.T) {
	f := newFixture(t)
	f.bot("b1")
	f.exec("UPDATE bots SET herdr_session='default' WHERE id='b1'")
	f.run("r1", "b1")
	f.exec(`UPDATE runs SET status_json='{"version":"2.1.300"}', native_session_id='sess-1' WHERE id='r1'`)
	f.exec("INSERT INTO conversations (id,bot_id,created_at) VALUES ('c1','b1','2026-10-04T10:00:00.000Z')")
	f.exec("INSERT INTO turns (id,conversation_id,origin,status,delivery,created_at,completed_at) VALUES ('t1','c1','web','completed','ok','2026-10-04T11:20:00.000Z','2026-10-04T11:30:00.000Z')")
	f.exec("INSERT INTO keep_warm_skip (bot_id,since) VALUES ('b1','2026-10-04T11:40:00.000Z')")
	f.connect("local", "b1", "default")
	want, err := os.ReadFile("testdata/running_bot.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.emitOne("b1"); got != strings.TrimSpace(string(want)) {
		t.Fatalf("payload drifted\n got %s\nwant %s", got, want)
	}
}

func TestATopLevelBotUnderALiveHitGetsItInBotStatus(t *testing.T) {
	f := newFixture(t)
	f.bot("hit")
	f.hits.hit = &quota.LimitHit{Message: "You've hit your usage limit", Until: future(), At: "2026-10-04T12:00:00.000Z"}
	got := f.emitOne("hit")
	want := `"limit_hit":{"bucket":null,"message":"You've hit your usage limit","until":"2026-10-04T14:00:00.000Z"}`
	if !strings.Contains(got, want) {
		t.Fatalf("limit_hit missing\n got %s\nwant %s", got, want)
	}
	bucket := "fable"
	f.hits.hit = &quota.LimitHit{Message: "Fable limit", Bucket: &bucket}
	if got := f.emitOne("hit"); !strings.Contains(got, `"limit_hit":{"bucket":"fable","message":"Fable limit","until":null}`) {
		t.Fatalf("bucket and null until must be kept: %s", got)
	}
}

func TestNoBlockingHitIsNull(t *testing.T) {
	f := newFixture(t)
	f.bot("expired")
	if got := f.emitOne("expired"); !strings.Contains(got, `"limit_hit":null`) {
		t.Fatalf("no hit must be null: %s", got)
	}
	if len(f.hits.asked) != 1 || f.hits.asked[0] != "expired" {
		t.Fatalf("the single-bot lookup decides: %v", f.hits.asked)
	}
}

func TestAChildBotIsAlwaysNullEvenWhenItsKeyIsHit(t *testing.T) {
	f := newFixture(t)
	f.bot("parent")
	f.bot("child")
	f.exec("UPDATE bots SET parent_bot_id='parent', managed_by='child' WHERE id='child'")
	f.hits.hit = &quota.LimitHit{Message: "usage limit", Until: future()}
	if got := f.emitOne("child"); !strings.Contains(got, `"limit_hit":null`) {
		t.Fatalf("child must be null: %s", got)
	}
	if len(f.hits.asked) != 0 {
		t.Fatalf("a child never asks the quota runner: %v", f.hits.asked)
	}
	parent := "parent"
	if LimitHitValue(db.Bot{ID: "child", ParentBotID: &parent}, f.hits.hit) != nil {
		t.Fatal("the projection itself drops a child's hit")
	}
}

func TestAnUnreadableLookupIsNullAndDoesNotFailTheProjection(t *testing.T) {
	f := newFixture(t)
	f.bot("unreadable")
	f.hits.hit = &quota.LimitHit{Message: "usage limit", Until: future()}
	f.hits.err = errors.New("projects unreadable")
	if LimitHitJSON(f.ctx, f.hits, db.Bot{ID: "unreadable"}) != nil {
		t.Fatal("an unreadable lookup is null, not an error")
	}
	if got := f.emitOne("unreadable"); !strings.Contains(got, `"limit_hit":null`) {
		t.Fatalf("the event is still emitted with null: %s", got)
	}
}

func TestAMissingBotEmitsNothing(t *testing.T) {
	f := newFixture(t)
	if err := f.p.Emit(f.ctx, "ghost"); err != nil {
		t.Fatal(err)
	}
	if got := f.emitted(); len(got) != 0 {
		t.Fatalf("no bot, no event: %v", got)
	}
	if _, found, err := f.p.Payload(f.ctx, "ghost"); found || err != nil {
		t.Fatalf("missing bot is not an error: %v %v", found, err)
	}
}

func TestUnreadableRowsEmitNothing(t *testing.T) {
	for _, tc := range []struct {
		table string
		want  error
	}{
		{"bots", ErrBotUnreadable},
		{"runs", ErrActiveRunUnreadable},
		{"projects", ErrBotHostUnreadable},
	} {
		t.Run(tc.table, func(t *testing.T) {
			f := newFixture(t)
			f.bot("b1")
			f.lose(tc.table)
			if _, found, err := f.p.Payload(f.ctx, "b1"); found || !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got found=%v err=%v", tc.want, found, err)
			}
			if err := f.p.Emit(f.ctx, "b1"); err != nil {
				t.Fatalf("Emit only warns: %v", err)
			}
			if got := f.emitted(); len(got) != 0 {
				t.Fatalf("nothing is emitted: %v", got)
			}
		})
	}
}

func TestAnUnreadableLastTurnStillEmits(t *testing.T) {
	f := newFixture(t)
	f.bot("b1")
	f.run("r1", "b1")
	f.lose("keep_warm_skip")
	got := f.emitOne("b1")
	if !strings.Contains(got, `"cache_kept_warm_at":null`) || !strings.Contains(got, `"keep_warm_skip":false`) {
		t.Fatalf("the run is annotated without a last turn: %s", got)
	}
}

func TestConnectedFollowsTheBotsSession(t *testing.T) {
	f := newFixture(t)
	f.bot("b1")
	if got := f.emitOne("b1"); !strings.Contains(got, `"connected":false`) {
		t.Fatalf("no session means not connected: %s", got)
	}
	f.connect("local", "b1", "am")
	if got := f.emitOne("b1"); !strings.Contains(got, `"connected":true`) {
		t.Fatalf("connected session: %s", got)
	}
	f.hosts.SetConnected(ports.HostFence{HostID: "local", Generation: 1}, "am", false)
	if got := f.emitOne("b1"); !strings.Contains(got, `"connected":false`) {
		t.Fatalf("dropped session: %s", got)
	}
	f.hosts.SetConnected(ports.HostFence{HostID: "local", Generation: 1}, "am", true)
	f.hosts.SetErr(errors.New("host map unreadable"))
	if got := f.emitOne("b1"); !strings.Contains(got, `"connected":false`) {
		t.Fatalf("an unreadable host is not connected: %s", got)
	}
}

func TestARemoteBotReportsItsHost(t *testing.T) {
	f := newFixture(t)
	f.exec("INSERT INTO projects (id,path,label,host,created_at) VALUES ('rp','/r/p','r','remote1','2026-10-04T00:00:00.000Z')")
	f.exec("INSERT INTO bots (id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,created_at) VALUES ('rb','rp','rb','codex','[]',0,1,'tok','2026-10-04T00:00:00.000Z')")
	f.connect("remote1", "rb", "am-remote")
	want := `{"bot_id":"rb","connected":true,"herdr_session":null,"host":"remote1","limit_hit":null,"run":null}`
	if got := f.emitOne("rb"); got != want {
		t.Fatalf("payload drifted\n got %s\nwant %s", got, want)
	}
}

func TestSendNowSupportedFollowsTheGate(t *testing.T) {
	one := int64(1)
	version := "0.130.0"
	codex := db.Run{ID: "send-now-codex", CliVersion: &version, CodexInstantInterrupt: &one}
	if SendNowSupported("grok", codex, true, true) {
		t.Fatal("grok has no send-now")
	}
	if SendNowSupported("codex", codex, false, true) {
		t.Fatal("the codex switch is off")
	}
	f := newFixture(t)
	f.bot("b1")
	f.run("r1", "b1")
	if got := f.emitOne("b1"); !strings.Contains(got, `"send_now_supported":false`) {
		t.Fatalf("an unknown claude version cannot send now: %s", got)
	}
	f.exec(`UPDATE runs SET status_json='{"version":"2.1.300"}' WHERE id='r1'`)
	if got := f.emitOne("b1"); !strings.Contains(got, `"send_now_supported":true`) {
		t.Fatalf("a claude run supports send-now: %s", got)
	}
	f.exec("UPDATE bots SET kind='grok' WHERE id='b1'")
	if got := f.emitOne("b1"); !strings.Contains(got, `"send_now_supported":false`) {
		t.Fatalf("grok does not: %s", got)
	}
}

func TestSQLIsVerbatim(t *testing.T) {
	f := newFixture(t)
	f.bot("b1")
	f.run("r1", "b1")
	f.store.stmts = nil
	f.emitOne("b1")
	if len(f.store.stmts) != 4 {
		t.Fatalf("one read each for bot, active run, host and last turn: %q", f.store.stmts)
	}
	base := read(t, "../../../crates/am-base/src/db.rs")
	star := func(stmt string) string {
		from := strings.Index(stmt, " FROM ")
		if !strings.HasPrefix(stmt, "SELECT ") || from < 0 {
			t.Fatalf("not a SELECT: %s", stmt)
		}
		return "SELECT *" + strings.ReplaceAll(stmt[from:], `"`, "")
	}
	for i, want := range []string{
		"SELECT * FROM bots WHERE id = ?",
		"SELECT * FROM runs WHERE bot_id = ? AND state IN ('starting','running','stopping') LIMIT 1",
	} {
		if got := star(f.store.stmts[i]); got != want || !strings.Contains(base, `"`+want+`"`) {
			t.Errorf("statement %d drifted from db.rs: %s", i, got)
		}
	}
	host := "SELECT p.host FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?"
	if f.store.stmts[2] != host || !strings.Contains(base, `"`+host+`"`) {
		t.Errorf("bot_host drifted from db.rs: %s", f.store.stmts[2])
	}
	clock := read(t, "../../../crates/am-base/src/cache_clock.rs")
	if !strings.HasSuffix(f.store.stmts[3], " WHERE c.bot_id = ?") || !strings.Contains(clock, `format!("{} WHERE c.bot_id = ?", *LAST_TURN_SQL)`) {
		t.Errorf("last_turn_for_bot drifted from cache_clock.rs: %s", f.store.stmts[3])
	}
}

func TestProjectionMatchesRustSource(t *testing.T) {
	state := read(t, "../../../daemon/src/state.rs")
	for _, lit := range []string{
		`Ok(None) => return,`,
		`tracing::warn!(bot_id, error = %error, "bot_status not emitted: bot unreadable");`,
		`tracing::warn!(bot_id, error = %error, "bot_status not emitted: active run unreadable");`,
		`tracing::warn!(bot_id, "bot_status not emitted: bot host unreadable");`,
		`let mut run_v = crate::background_jobs::run_json(self, &run, run.as_ref().map(|r| r.id.as_str()));`,
		`let last_turn = crate::cache_clock::last_turn_for_bot(&self.db, bot_id).await.ok().flatten();`,
		`crate::cache_clock::annotate(&mut run_v, &bot.kind, last_turn.as_ref());`,
		`crate::send_now_capability::annotate(&mut run_v, &bot.kind, run.as_ref(), cfg.codex.instant_interrupt, cfg.agy.send_now_steer);`,
		`"bot_status",
            json!({
                "bot_id": bot.id,
                "limit_hit": limit_hit,
                "run": run_v,
                "host": host,
                "herdr_session": bot.herdr_session,
                "connected": self.bot_connected(bot_id).await,
            }),`,
		`if bot.parent_bot_id.is_some() {
        return Value::Null;
    }
    match crate::runners::quota::try_limit_hit_for_bot(app, bot).await {`,
		`Some(hit) if bot.parent_bot_id.is_none() => json!({"until": hit.until, "message": hit.message, "bucket": hit.bucket}),`,
		`let Some(session) = self.session_for_bot(bot, host).await else { return false };
        self.session_connected(host, &session).await`,
	} {
		if !strings.Contains(state, lit) {
			t.Errorf("state.rs drifted: %s", lit)
		}
	}
	sendNow := read(t, "../../../daemon/src/send_now_capability.rs")
	for _, lit := range []string{
		`let (Some(object), Some(run)) = (value.as_object_mut(), run) else { return };`,
		`let codex_running = crate::codex_update::running_version_or(&run.id, run.cli_version.as_deref());`,
		`let supported = crate::lifecycle::send_now::gate_for_run(kind, run, codex_running, codex_on, agy_on).is_ok();`,
		`object.insert("send_now_supported".into(), Value::Bool(supported));`,
	} {
		if !strings.Contains(sendNow, lit) {
			t.Errorf("send_now_capability.rs drifted: %s", lit)
		}
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
