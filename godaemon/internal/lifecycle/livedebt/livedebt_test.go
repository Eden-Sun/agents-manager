package livedebt

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var testCtx = db.WithWriteTxBudget(context.TODO(), 30*time.Second)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','debt-lock','claude','h1','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at, launch_rev) VALUES ('r','b','running','idle','t','base');
`

type status struct {
	mu   sync.Mutex
	bots []string
}

func (s *status) EmitBotStatus(_ context.Context, bot ports.BotID) {
	s.mu.Lock()
	s.bots = append(s.bots, bot)
	s.mu.Unlock()
}

func (s *status) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bots)
}

type env struct {
	s      *Service
	store  *db.CoreStore
	path   string
	status *status
	tasks  *portstest.FakeBgTasks
}

func newEnv(t *testing.T, extra string) *env {
	t.Helper()
	store, path := testdb.ShadowStore(t, seed+extra)
	e := &env{store: store, path: path, status: &status{}, tasks: &portstest.FakeBgTasks{}}
	s, err := New(Deps{Store: store, Clock: apibotcore.NewLiveClock(), Tasks: e.tasks, Status: e.status, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	e.s = s
	return e
}

func (e *env) text(t *testing.T, q string) string {
	t.Helper()
	var out sql.NullString
	if err := e.store.Read(func(c db.CoreConn) error {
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
	return out.String
}

func (e *env) exec(t *testing.T, q string) {
	t.Helper()
	if err := e.store.Write(testCtx, func(c db.CoreConn) error {
		_, err := c.ExecContext(testCtx, q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func debt(run, baseline, target string) prompt.RuntimeDebt {
	model := "claude-opus-5-5"
	return prompt.RuntimeDebt{RunID: run, BotID: "b", BaselineRev: baseline, TargetRev: target, RuntimeModel: &model, CreatedAt: db.Now()}
}

const runState = "SELECT COALESCE(runtime_model,'-') || '|' || COALESCE(launch_rev,'-') || '|' || COALESCE(live_rev,'-') FROM runs WHERE id='r'"

func TestSQLMatchesTheRustSource(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/live_apply_debt.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{StoreSQL, SelectSQL, CommitSQL, DeleteSQL, RecoverSQL} {
		if !strings.Contains(string(src), q) {
			t.Fatalf("SQL 與 Rust 原始碼不一致：%q", q)
		}
	}
}

func TestARetryWaitsForAConcurrentWriterInsteadOfFailingAsLocked(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	bot := db.Bot{ArgsJSON: "[]", EnvJSON: "{}"}
	rev := launchrev.Of(bot)
	e.exec(t, "UPDATE runs SET launch_rev = '"+rev+"' WHERE id='r'")
	if err := e.s.store(testCtx, debt("r", rev, rev)); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("sqlite", "file:"+e.path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	writer, err := other.Conn(testCtx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.ExecContext(testCtx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(testCtx, "UPDATE runs SET agent_status = 'working' WHERE id = 'r'"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.s.Retry(testCtx, "r")
		done <- err
	}()
	time.Sleep(300 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("the retry must wait for the writer, got %v", err)
	default:
	}
	if _, err := writer.ExecContext(testCtx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("a busy writer only delays the retry; it is not a failure: %v", err)
	}
	if got := e.text(t, "SELECT runtime_model FROM runs WHERE id='r'"); got != "claude-opus-5-5" {
		t.Fatal(got)
	}
}

func TestPersistAndCommitWritesTheSnapshotAndStampsTheRevision(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	reason, ok := e.s.PersistAndCommit(testCtx, debt("r", "base", "next"))
	if !ok || reason != "" {
		t.Fatalf("ok=%v reason=%q", ok, reason)
	}
	if got := e.text(t, runState); got != "claude-opus-5-5|next|-" {
		t.Fatal(got)
	}
	if got := e.text(t, "SELECT COUNT(*) FROM live_apply_debts"); got != "0" {
		t.Fatal(got)
	}
	e.exec(t, "UPDATE runs SET launch_rev = 'someone-else' WHERE id='r'")
	if _, ok := e.s.PersistAndCommit(testCtx, debt("r", "base", "newer")); !ok {
		t.Fatal("the snapshot still commits when the launch revision moved")
	}
	if got := e.text(t, runState); got != "claude-opus-5-5|someone-else|-" {
		t.Fatalf("a revision that is neither baseline nor target must not be stamped: %s", got)
	}
}

func TestADebtForAnotherBotsRunIsNeverApplied(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	d := debt("r", "base", "next")
	d.BotID = "other"
	reason, ok := e.s.PersistAndCommit(testCtx, d)
	if ok || !strings.HasPrefix(reason, "live_runtime_write_failed: ") {
		t.Fatalf("ok=%v reason=%q", ok, reason)
	}
	e.tasks.Wait()
	if got := e.text(t, runState); got != "-|base|-" {
		t.Fatal(got)
	}
	if e.s.Pending("r") {
		t.Fatal("the retry gives up once the target run is gone")
	}
	if e.status.count() != 0 {
		t.Fatal("nothing changed, so no status is emitted")
	}
}

func TestRetryStoresTheMemoryDebtThenCommitsAndEmits(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.s.memory["r"] = debt("r", "base", "next")
	done, err := e.s.Retry(testCtx, "r")
	if err != nil || !done {
		t.Fatalf("done=%v err=%v", done, err)
	}
	if e.s.Pending("r") || e.status.count() != 1 {
		t.Fatalf("pending=%v emits=%d", e.s.Pending("r"), e.status.count())
	}
	if got := e.text(t, runState); got != "claude-opus-5-5|next|-" {
		t.Fatal(got)
	}
	if done, err := e.s.Retry(testCtx, "r"); err != nil || done {
		t.Fatalf("nothing is left: done=%v err=%v", done, err)
	}
	if err := e.s.RetryOnce(testCtx, "gone"); err == nil {
		t.Fatal("a missing run is an error")
	}
}

func TestRecoverFinishesStoredDebtsAndLeftoverLiveRevisions(t *testing.T) {
	t.Parallel()
	e := newEnv(t, `INSERT INTO runs (id, bot_id, state, agent_status, started_at, launch_rev, live_rev) VALUES ('r2','b','exited','idle','t','old','fresh');`)
	if err := e.s.store(testCtx, debt("r", "base", "next")); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Recover(testCtx); err != nil {
		t.Fatal(err)
	}
	e.tasks.Wait()
	if got := e.text(t, runState); got != "claude-opus-5-5|next|-" {
		t.Fatal(got)
	}
	if got := e.text(t, "SELECT launch_rev || '|' || COALESCE(live_rev,'-') FROM runs WHERE id='r2'"); got != "fresh|-" {
		t.Fatal(got)
	}
	if e.status.count() != 2 {
		t.Fatalf("emits=%d", e.status.count())
	}
}

func TestNewRefusesMissingDeps(t *testing.T) {
	t.Parallel()
	if _, err := New(Deps{}); err != ErrMissingDeps {
		t.Fatal(err)
	}
}
