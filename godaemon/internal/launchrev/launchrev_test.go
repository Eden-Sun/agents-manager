package launchrev

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var testCtx = db.WithWriteTxBudget(context.TODO(), 30*time.Second)

func ptr(s string) *string { return &s }

func TestSQLMatchesTheRustSource(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../crates/am-base/src/launch_rev.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{StampSQL, StampLiveSQL, RunExistsSQL} {
		if !strings.Contains(string(src), q) {
			t.Fatalf("SQL 與 Rust 原始碼不一致：%q", q)
		}
	}
	for _, part := range []string{"0xcbf29ce484222325u64", "0x100000001b3", `"{:016x}"`,
		"bot.model, bot.effort, bot.fast, bot.persona, serde_json::Value::Null, bot.args_json,", "bot.identity, bot.env(), bot.inject_hooks, bot.auto_approve,"} {
		if !strings.Contains(string(src), part) {
			t.Fatalf("launch_rev.rs 的版本公式變了：%q", part)
		}
	}
}

func TestOfHashesTheCanonicalLaunchSettings(t *testing.T) {
	t.Parallel()
	plain := db.Bot{ArgsJSON: "[]", EnvJSON: "{}", InjectHooks: 1}
	if got := Canon(plain); got != `[null,null,0,null,null,"[]",null,{},1,0]` {
		t.Fatal(got)
	}
	if got := Of(plain); got != "e0dfe9496cacd9d5" {
		t.Fatal(got)
	}
	full := db.Bot{Model: ptr("claude-opus-5-5"), Effort: ptr("high"), Fast: 1, Persona: ptr("你是「測試」\n\"x\""), ArgsJSON: `["--foo"]`,
		Identity: ptr("cc1"), EnvJSON: `{"B":"<2>","A":"1"}`, InjectHooks: 1, AutoApprove: 1, InstructionFiles: ptr("ignored")}
	if got := Canon(full); got != `["claude-opus-5-5","high",1,"你是「測試」\n\"x\"",null,"[\"--foo\"]","cc1",{"A":"1","B":"<2>"},1,1]` {
		t.Fatal(got)
	}
	if got := Of(full); got != "ed41ca70e9b03aee" {
		t.Fatal(got)
	}
	broken := plain
	broken.EnvJSON = `{"A":1}`
	if Of(broken) != Of(plain) {
		t.Fatal("an env that does not parse as string→string counts as empty")
	}
	renamed := plain
	renamed.Name, renamed.Cwd = "other", ptr("/x")
	if Of(renamed) != Of(plain) {
		t.Fatal("settings outside the launch set must not change the revision")
	}
}

func TestIsStaleNeverFiresWithoutARecordedRevision(t *testing.T) {
	t.Parallel()
	bot := db.Bot{ArgsJSON: "[]", EnvJSON: "{}"}
	now := Of(bot)
	for _, c := range []struct {
		launch, live *string
		want         bool
	}{
		{nil, nil, false},
		{&now, nil, false},
		{ptr("old"), nil, true},
		{ptr("old"), &now, false},
		{ptr("old"), ptr("other"), true},
		{nil, ptr("other"), false},
	} {
		if got := IsStale(bot, db.Run{LaunchRev: c.launch, LiveRev: c.live}); got != c.want {
			t.Fatalf("launch=%v live=%v: %v", c.launch, c.live, got)
		}
	}
}

func scalar(t *testing.T, s *db.CoreStore, q string) (out sql.NullString) {
	t.Helper()
	if err := s.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(testCtx, q)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&out)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestStampsAreBoundToTheirRun(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','rev','claude','h1','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at, live_rev) VALUES ('r','b','running','idle','t','new');`)
	write := func(fn func(q db.CoreConn) error) error { return store.Write(testCtx, fn) }
	var stamped bool
	if err := write(func(q db.CoreConn) (err error) { stamped, err = StampLiveRevision(testCtx, q, "r"); return err }); err != nil || !stamped {
		t.Fatalf("stamped=%v err=%v", stamped, err)
	}
	if got := scalar(t, store, "SELECT launch_rev || '|' || COALESCE(live_rev,'-') FROM runs WHERE id='r'"); got.String != "new|-" {
		t.Fatal(got)
	}
	if err := write(func(q db.CoreConn) (err error) { stamped, err = StampLiveRevision(testCtx, q, "r"); return err }); err != nil || stamped {
		t.Fatalf("a second stamp has nothing to do: stamped=%v err=%v", stamped, err)
	}
	if err := write(func(q db.CoreConn) (err error) { _, err = StampLiveRevision(testCtx, q, "gone"); return err }); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a missing run is RowNotFound, got %v", err)
	}
	if err := write(func(q db.CoreConn) error { return Stamp(testCtx, q, "gone", "x") }); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stamping a missing run is RowNotFound, got %v", err)
	}
	before := db.Bot{ArgsJSON: "[]", EnvJSON: "{}"}
	if err := write(func(q db.CoreConn) error {
		return StampIfMissing(testCtx, q, db.Run{ID: "r", LaunchRev: ptr("new")}, before)
	}); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, store, "SELECT launch_rev FROM runs WHERE id='r'"); got.String != "new" {
		t.Fatal("a recorded revision must not be overwritten")
	}
	if err := write(func(q db.CoreConn) error { return StampIfMissing(testCtx, q, db.Run{ID: "r"}, before) }); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, store, "SELECT launch_rev FROM runs WHERE id='r'"); got.String != Of(before) {
		t.Fatal(got)
	}
}

type faultConn struct {
	db.CoreConn
	execErr, queryErr error
	query             string
}

func (f faultConn) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if f.execErr != nil {
		return nil, f.execErr
	}
	return f.CoreConn.ExecContext(ctx, query, args...)
}

func (f faultConn) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if f.queryErr != nil {
		return nil, f.queryErr
	}
	if f.query != "" {
		query = f.query
	}
	return f.CoreConn.QueryContext(ctx, query, args...)
}

func TestStampErrorsAreReturnedAndNeverReportAStamp(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','rev','claude','h1','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r','b','running','idle','t');`)
	boom := errors.New("boom")
	for name, conn := range map[string]func(db.CoreConn) db.CoreConn{
		"exec":  func(q db.CoreConn) db.CoreConn { return faultConn{CoreConn: q, execErr: boom} },
		"query": func(q db.CoreConn) db.CoreConn { return faultConn{CoreConn: q, queryErr: boom} },
		"scan": func(q db.CoreConn) db.CoreConn {
			return faultConn{CoreConn: q, query: "SELECT 'not a number' WHERE ? IS NOT NULL"}
		},
	} {
		var stamped bool
		var got error
		_ = store.Write(testCtx, func(q db.CoreConn) error {
			stamped, got = StampLiveRevision(testCtx, conn(q), "r")
			return nil
		})
		if got == nil || stamped || errors.Is(got, sql.ErrNoRows) {
			t.Fatalf("%s: a failed stamp must return its own error and no stamp: stamped=%v err=%v", name, stamped, got)
		}
	}
	_ = store.Write(testCtx, func(q db.CoreConn) error {
		if err := Stamp(testCtx, faultConn{CoreConn: q, execErr: boom}, "r", "x"); !errors.Is(err, boom) {
			t.Fatalf("stamp must return the exec error, got %v", err)
		}
		if stamped, err := StampLiveRevision(testCtx, q, "gone"); stamped || !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("a missing run is never stamped: %v %v", stamped, err)
		}
		return nil
	})
	if got := scalar(t, store, "SELECT COALESCE(launch_rev,'-') FROM runs WHERE id='r'"); got.String != "-" {
		t.Fatalf("nothing may be stamped: %q", got.String)
	}
}

func TestANullEnvHashesLikeAnEmptyOne(t *testing.T) {
	t.Parallel()
	if Of(db.Bot{ArgsJSON: "[]", EnvJSON: "null"}) != Of(db.Bot{ArgsJSON: "[]", EnvJSON: "{}"}) {
		t.Fatal("a null env must hash like an empty map, as Rust's unwrap_or_default does")
	}
}

func TestAnEnvThatFailsHalfwayHashesLikeAnEmptyOne(t *testing.T) {
	t.Parallel()
	if Of(db.Bot{ArgsJSON: "[]", EnvJSON: `{"A":"x","Z":1}`}) != Of(db.Bot{ArgsJSON: "[]", EnvJSON: "{}"}) {
		t.Fatal("an env that does not decode as a whole is dropped whole, as Rust's unwrap_or_default does")
	}
}

type nextFailsDriver struct{ err error }

func (d nextFailsDriver) Open(string) (driver.Conn, error) { return nextFailsConn(d), nil }

type nextFailsConn struct{ err error }

func (c nextFailsConn) Prepare(string) (driver.Stmt, error) { return nextFailsStmt(c), nil }
func (nextFailsConn) Close() error                          { return nil }
func (nextFailsConn) Begin() (driver.Tx, error)             { return nil, errors.New("no tx") }

type nextFailsStmt struct{ err error }

func (nextFailsStmt) Close() error                               { return nil }
func (nextFailsStmt) NumInput() int                              { return -1 }
func (nextFailsStmt) Exec([]driver.Value) (driver.Result, error) { return nil, errors.New("no exec") }
func (s nextFailsStmt) Query([]driver.Value) (driver.Rows, error) {
	return nextFailsRows(s), nil
}

type nextFailsRows struct{ err error }

func (nextFailsRows) Columns() []string           { return []string{"exists"} }
func (nextFailsRows) Close() error                { return nil }
func (r nextFailsRows) Next([]driver.Value) error { return r.err }

type splitConn struct {
	db.CoreConn
	query *sql.DB
}

func (s splitConn) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return s.query.QueryContext(ctx, query, args...)
}

func TestARowIterationErrorIsReturnedAsIs(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','rev','claude','h1','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r','b','running','idle','t');`)
	boom := errors.New("cursor broke")
	broken := sql.OpenDB(connector{nextFailsDriver{boom}})
	defer broken.Close()
	var stamped bool
	var got error
	_ = store.Write(testCtx, func(q db.CoreConn) error {
		stamped, got = StampLiveRevision(testCtx, splitConn{CoreConn: q, query: broken}, "r")
		return nil
	})
	if stamped || !errors.Is(got, boom) {
		t.Fatalf("a failing cursor must surface its own error and no stamp: stamped=%v err=%v", stamped, got)
	}
}

type connector struct{ d driver.Driver }

func (c connector) Connect(context.Context) (driver.Conn, error) { return c.d.Open("") }
func (c connector) Driver() driver.Driver                        { return c.d }
