package runwire

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t'), ('p2','/p2','p2','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','alfa','claude','h1','t'), ('gone','p2','gone','claude','h2','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, tab_id, pane_id, agent_name, herdr_session, started_at)
  VALUES ('r','b','running','idle','ws','tab','p1','proj-alfa','s','t');
UPDATE projects SET handed_off_to = 'm4p' WHERE id = 'p2';
`

type env struct {
	t     *testing.T
	ctx   context.Context
	raw   *sql.DB
	host  *portstest.FakeHost
	tasks *appstate.Background
	b     *Base
	auth  *hostauth.Manager
	ro    *sql.DB
}

func newEnv(t *testing.T) *env {
	t.Helper()
	live, ro := testdb.Fresh(t, seed)
	path := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + path + "'"); err != nil {
		t.Fatal(err)
	}
	src.Close()
	shadow, err := db.OpenShadowRW(path, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shadow.Close() })
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	store, err := db.NewCoreStore(shadow)
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	host := portstest.NewFakeHost(ro, data, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC).UnixMilli())
	rt := host.RuntimeSet()
	tasks := appstate.NewBackground()
	rt.BgTasks = tasks
	rt.BotLock = appstate.NewBotLocks()
	rt.LocalFS = localfs.New()
	t.Cleanup(func() {
		tasks.Stop()
		tasks.Wait()
	})
	auth := hostauth.New(os.TempDir(), hostauth.Hooks{})
	fence, err := auth.CurrentFence(context.Background(), LocalHost)
	if err != nil || fence == nil {
		t.Fatalf("local fence: %v %v", fence, err)
	}
	host.HostRuntime.SetFence(LocalHost, *fence)
	host.HostRuntime.SetConnected(*fence, "s", true)
	host.HostRuntime.SetRunSession("r", "s")
	b := &Base{
		RT: rt, Store: store, State: appstate.New("boot-1"),
		Auth: auth, Holds: intents.NewHolds(), Intents: &intents.Store{Core: store, Inbox: intents.SupervisorInbox{}},
		DataDir: data, Instance: "shadow", LocalSession: "s", Counts: lcaux.NewBackgroundCounts(rt.Clock), Peers: &Peers{},
	}
	return &env{auth: auth, t: t, ctx: context.Background(), raw: raw, host: host, tasks: tasks, b: b, ro: ro}
}

func (e *env) scalar(q string, args ...any) string {
	e.t.Helper()
	var out sql.NullString
	if err := e.raw.QueryRow(q, args...).Scan(&out); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return out.String
}

func (e *env) run() db.Run {
	e.t.Helper()
	var run *db.Run
	err := e.b.Store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.Fetch[db.Run](e.ctx, q, "r")
		return err
	})
	if err != nil || run == nil {
		e.t.Fatalf("run: %v", err)
	}
	return *run
}

func (e *env) localFence() ports.HostFence {
	e.t.Helper()
	f, err := e.b.Auth.CurrentFence(e.ctx, LocalHost)
	if err != nil || f == nil {
		e.t.Fatal("no local fence")
	}
	return *f
}
