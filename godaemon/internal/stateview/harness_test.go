package stateview

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type env struct {
	t     *testing.T
	ctx   context.Context
	store *db.CoreStore
	src   *fakeSources
	n     int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	live, ro := testdb.Fresh(t, "INSERT INTO projects (id,path,label,host,created_at) VALUES ('p','/tmp/p','p','local','2026-09-15T00:00:00.000Z');")
	_ = ro.Close()
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	_ = src.Close()
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, ctx: context.Background(), store: s, src: &fakeSources{connected: true}}
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(e.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(e.ctx, stmt, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) bot(project, name string) string {
	e.t.Helper()
	e.n++
	id := fmt.Sprintf("01BOT%021d", e.n)
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,position) VALUES (?,?,?,'claude','t',?,?)", id, project, name, "2026-09-15T00:00:00.000Z", e.n)
	return id
}

func (e *env) run(botID string) string {
	e.t.Helper()
	id := "run-" + botID
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES (?,?,'running','idle','ws-1',?, 'agent', 'test', ?)",
		id, botID, "pane-"+botID, "2026-09-15T00:00:00.000Z")
	return id
}

func (e *env) views() Views {
	return Views{Builder: Builder{Store: e.store, Sources: e.src}, Baseline: e.src}
}

func (e *env) state() map[string]any {
	e.t.Helper()
	st, err := e.views().StateJSON(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

func botsOf(st map[string]any) []map[string]any {
	var out []map[string]any
	for _, p := range st["projects"].([]any) {
		for _, b := range p.(map[string]any)["bots"].([]any) {
			out = append(out, b.(map[string]any))
		}
	}
	return out
}

func botByID(t *testing.T, st map[string]any, id string) map[string]any {
	t.Helper()
	for _, b := range botsOf(st) {
		if b["id"] == id {
			return b
		}
	}
	t.Fatalf("bot %s not in state", id)
	return nil
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	s, err := serdejson.MarshalString(v)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type fakeSources struct {
	connected   bool
	configCalls atomic.Int64
	identities  any
	hosts       any
	limitHits   map[string]quota.LimitHit
	baseline    BaselineConfig
}

func (f *fakeSources) Config(context.Context) (Config, error) {
	f.configCalls.Add(1)
	return Config{CreateRequestIDs: map[string]string{}, Identities: f.identities}, nil
}
func (f *fakeSources) Connected() bool                                  { return f.connected }
func (f *fakeSources) Asleep(context.Context) map[string]SleepMarker    { return nil }
func (f *fakeSources) Previews(context.Context) (map[string]any, error) { return nil, nil }
func (f *fakeSources) LimitHits(context.Context, []db.Bot) map[string]quota.LimitHit {
	return f.limitHits
}
func (f *fakeSources) StaleHosts() map[string]bool                              { return nil }
func (f *fakeSources) LocalShimStale(string, bool) bool                         { return false }
func (f *fakeSources) BotConnected(context.Context, db.Bot, string) bool        { return f.connected }
func (f *fakeSources) PolicyRevNow(db.Bot, map[string]any, bool) (string, bool) { return "", true }
func (f *fakeSources) LaunchStale(db.Bot, db.Run) bool                          { return false }
func (f *fakeSources) Deferred(string) bool                                     { return false }
func (f *fakeSources) LowPriority(string) any                                   { return nil }
func (f *fakeSources) GitHub(context.Context, string) any                       { return nil }
func (f *fakeSources) Turbo(_ context.Context, bot db.Bot, _ *db.Run) (any, any) {
	return optStr(bot.Model), nil
}
func (f *fakeSources) ClusterNames(string, []db.Bot, map[string]db.Run) map[string]string {
	return nil
}
func (f *fakeSources) RunValue(_ context.Context, _ db.Bot, run *db.Run, _ *cacheclock.LastTurn) (any, error) {
	if run == nil {
		return nil, nil
	}
	return map[string]any{"id": run.ID, "state": run.State, "agent_status": run.AgentStatus}, nil
}
func (f *fakeSources) Top(context.Context) (Top, error) {
	return Top{HerdrSession: "am-test", Hosts: f.hosts}, nil
}
func (f *fakeSources) Baseline(context.Context) (BaselineConfig, error) { return f.baseline, nil }
