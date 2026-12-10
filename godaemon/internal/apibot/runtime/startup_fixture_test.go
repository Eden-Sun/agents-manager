package runtime

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	startupFinalText  = "VISIBLE_FINAL_SENTINEL"
	startupCheckpoint = `{"messages":[{"role":"user","content":"PRIVATE_PROMPT_SENTINEL"}],"responses":[],"api_pending":false,"tool_pending":null,"completed_tool_ids":[]}`
)

var startupID = core.AdapterIdentity{SessionID: "s", BotID: "b", RunID: "r", TurnID: "t", Generation: 1}

type fixtureTemplate struct {
	once  sync.Once
	bytes []byte
}

var startupTemplates [2]fixtureTemplate

func shadowFromBytes(t *testing.T, image []byte, oneConn bool) (*rig, *sql.DB) {
	t.Helper()
	live := t.TempDir()
	path := filepath.Join(t.TempDir(), db.FileName)
	for _, p := range []string{db.Path(live), path} {
		if err := os.WriteFile(p, image, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rw, err := db.OpenShadowRW(path, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	if oneConn {
		rw.SetMaxOpenConns(1)
	}
	store, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	gate := NewStartupGate()
	gate.state.Store(gateReady)
	g := &rig{t: t, rt: New(Config{Store: store, Shutdown: ctx, Gate: gate, ShutdownJoinTimeout: 300 * time.Millisecond}), store: store, shutdown: cancel}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { raw.Close() })
	return g, raw
}

func rawExec(t *testing.T, raw *sql.DB, stmt string) {
	t.Helper()
	if _, err := raw.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

func startupFixture(t *testing.T, pending bool) *rig {
	g, _ := startupRawFixture(t, pending)
	return g
}

func startupRawFixture(t *testing.T, pending bool) (*rig, *sql.DB) {
	t.Helper()
	return startupFixtureOn(t, pending, false)
}

func startupFixtureOn(t *testing.T, pending, oneConn bool) (*rig, *sql.DB) {
	t.Helper()
	i := 0
	if pending {
		i = 1
	}
	tpl := &startupTemplates[i]
	tpl.once.Do(func() { tpl.bytes = buildStartupFixture(t, pending) })
	if tpl.bytes == nil {
		t.Fatal("no startup fixture template")
	}
	return shadowFromBytes(t, tpl.bytes, oneConn)
}

func buildStartupFixture(t *testing.T, pending bool) []byte {
	t.Helper()
	live, _ := testdb.Fresh(t, seed)
	seeded := filepath.Join(t.TempDir(), "seed.sqlite3")
	ro, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.Exec("VACUUM INTO '" + seeded + "'"); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(seeded)
	if err != nil {
		t.Fatal(err)
	}
	g, raw := shadowFromBytes(t, src, false)
	value, err := serdejson.DecodeAny(startupCheckpoint)
	if err != nil {
		t.Fatal(err)
	}
	cp, err := db.NewCheckpoint(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.APIBotCreate(context.Background(), g.store, db.Fence{Session: "s", Bot: "b", Run: "r", Turn: "t", Generation: 1}, cp); err != nil {
		t.Fatal(err)
	}
	g.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at) VALUES('a0','s','b','r','t',1,0,'hash','fast','reserved',123,'fixture',?)", t0)
	if pending {
		rawExec(t, raw, "CREATE TRIGGER stop_startup_completion BEFORE INSERT ON messages WHEN NEW.role='assistant' BEGIN SELECT RAISE(ABORT,'synthetic startup storage failure'); END")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var retries atomic.Int32
	text := startupFinalText
	owner := &CompletionOwner{
		Store:    DBCompletionStore{DB: g.store},
		Key:      runner.TurnKey{BotID: "b", RunID: "r", TurnID: "t"},
		Identity: startupID,
		Hooks: SettleHooks{
			Delay: func(int) time.Duration { return time.Millisecond },
			RetryObserved: func(n int) {
				if retries.Add(1) >= 3 {
					cancel()
				}
			},
		},
	}
	settled := g.rt.Settle(ctx, owner, CompletionCompleted, &text, nil)
	if pending != (settled == nil) {
		t.Fatalf("pending=%v settled=%+v", pending, settled)
	}
	if pending {
		rawExec(t, raw, "DROP TRIGGER stop_startup_completion")
	}
	image := filepath.Join(t.TempDir(), "fixture.sqlite3")
	rawExec(t, raw, "VACUUM INTO '"+image+"'")
	out, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (g *rig) restart() *Recovery {
	g.t.Helper()
	gate := NewStartupGate()
	ctx, cancel := context.WithCancel(context.Background())
	g.t.Cleanup(cancel)
	g.rt = New(Config{Store: g.store, Shutdown: ctx, Gate: gate, ShutdownJoinTimeout: 300 * time.Millisecond})
	g.shutdown = cancel
	return g.recovery(false)
}

func (g *rig) recover(rc *Recovery) RecoveryCounts {
	g.t.Helper()
	page, err := rc.RecoverPage(context.Background(), nil, 64, true)
	if err != nil {
		g.t.Fatalf("recover: %s", RecoveryCode(err))
	}
	return page.Counts
}

func (g *rig) ledger() string {
	return g.scalar("SELECT COALESCE(group_concat(state||':'||COALESCE(estimated_microusd,'null')||':'||reserved_microusd, ','), '') FROM (SELECT * FROM api_bot_attempts ORDER BY id)")
}

func (g *rig) assistants() string {
	return g.scalar("SELECT COUNT(*) FROM messages WHERE turn_id='t' AND role='assistant'")
}

func (g *rig) turnStatus() string { return g.scalar("SELECT status FROM turns WHERE id='t'") }

func (g *rig) noCursor() bool {
	_, ok := g.rt.SessionCursorOf("b")
	return !ok
}
