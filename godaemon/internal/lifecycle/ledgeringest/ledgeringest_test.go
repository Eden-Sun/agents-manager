package ledgeringest

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var testCtx = db.WithWriteTxBudget(context.TODO(), 30*time.Second)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','b1','claude','t1','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p1','b2','claude','t2','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1','b1','t');
INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES ('m1','c1','user','hi','web','t');
INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES ('m2','c1','user','hi','web','t');
INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES ('t1','c1','web','completed','ok','x','t');
INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES ('t2','c1','web','completed','ok','x','t');
`

type events struct {
	mu   sync.Mutex
	seen []map[string]any
}

func (e *events) Emit(_ context.Context, kind string, payload any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	m := payload.(map[string]any)
	m["kind"] = kind
	e.seen = append(e.seen, m)
	return nil
}

type env struct {
	t     *testing.T
	s     *Service
	store *db.CoreStore
	ev    *events
	auto  bool
}

func newEnv(t *testing.T, extra string) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed+extra)
	e := &env{t: t, store: store, ev: &events{}}
	s, err := New(Deps{Store: store, Events: e.ev, AutoIngest: func(context.Context) bool { return e.auto }})
	if err != nil {
		t.Fatal(err)
	}
	e.s = s
	return e
}

func (e *env) count(q string) int64 {
	e.t.Helper()
	var n int64
	if err := e.store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(testCtx, q)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&n)
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) ingest(msg, text string) *Item {
	e.t.Helper()
	var item *Item
	if err := e.store.Write(testCtx, func(q db.CoreConn) (err error) {
		item, err = IngestUserMessage(testCtx, q, "p1", "b1", msg, nil, text)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return item
}

func TestIngestIsIdempotentByMessageID(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	first := e.ingest("m1", "  請查 CI 失敗\n第二行  ")
	if first == nil || first.CodeNo != 1 || first.Status != "untriaged" || first.Title != "請查 CI 失敗" {
		t.Fatalf("first ingest creates L1: %+v", first)
	}
	if again := e.ingest("m1", "請查 CI 失敗"); again != nil {
		t.Fatal("second ingest of the same message is a no-op")
	}
	if n := e.count("SELECT COUNT(*) FROM ledger_items WHERE project_id = 'p1'"); n != 1 {
		t.Fatal(n)
	}
	if n := e.count("SELECT COUNT(*) FROM ledger_events WHERE item_id = '" + first.ID + "' AND actor = 'daemon' AND action = 'ingest' AND to_owner = 'b1' AND to_status = 'untriaged' AND version = 1 AND detail_json = '{}'"); n != 1 {
		t.Fatal("one ingest event")
	}
	if second := e.ingest("m2", strings.Repeat("字", 100)); second == nil || second.CodeNo != 2 || len([]rune(second.Title)) != 80 {
		t.Fatalf("%+v", second)
	}
}

func TestAUserPromptIsNotIngestedByDefault(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.s.IngestUserPrompt(testCtx, prompt.RelaySrc{QueueClass: ports.QueueClassUser}, "b1", "m1", "t1", "請查 CI 失敗")
	if len(e.ev.seen) != 0 {
		t.Fatal("no announcement while the switch is off")
	}
	if n := e.count("SELECT COUNT(*) FROM ledger_items WHERE source_message_id = 'm1'"); n != 0 {
		t.Fatal("the message was delivered but no item was created")
	}
	none, err := New(Deps{Store: e.store, Events: e.ev})
	if err != nil {
		t.Fatal(err)
	}
	none.IngestUserPrompt(testCtx, prompt.RelaySrc{QueueClass: ports.QueueClassUser}, "b1", "m1", "t1", "請查 CI 失敗")
	if n := e.count("SELECT COUNT(*) FROM ledger_items"); n != 0 {
		t.Fatal("no config source means off")
	}
}

func TestDaemonTurnsAreNeverIngestedAsUserCommitments(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.auto = true
	from := "other"
	for _, relay := range []prompt.RelaySrc{
		{QueueClass: ports.QueueClass("daemon_notice")},
		{QueueClass: ports.QueueClassRelay},
		{QueueClass: ports.QueueClassUser, Daemon: true},
		{QueueClass: ports.QueueClassUser, Unverified: true},
		{QueueClass: ports.QueueClassUser, From: &from},
	} {
		e.s.IngestUserPrompt(testCtx, relay, "b1", "m1", "t1", "承諾帳本提醒（系統排的，不是使用者訊息）：以下事項需要你處理")
	}
	for _, text := range []string{"any updates", "  any updates ", "/compact", "/compact keep the plan"} {
		e.s.IngestUserPrompt(testCtx, prompt.RelaySrc{QueueClass: ports.QueueClassUser}, "b1", "m1", "t1", text)
	}
	if n := e.count("SELECT COUNT(*) FROM ledger_items WHERE project_id = 'p1'"); n != 0 || len(e.ev.seen) != 0 {
		t.Fatal("daemon 自己的回合不能變成承諾")
	}
}

func TestAUserPromptToTheManagementBotIsIngestedAndAnnounced(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.auto = true
	e.s.IngestUserPrompt(testCtx, prompt.RelaySrc{QueueClass: ports.QueueClassUser}, "b1", "m1", "t1", "請查 CI 失敗")
	if len(e.ev.seen) != 1 {
		t.Fatal("ledger_updated is announced after the ingest")
	}
	ev := e.ev.seen[0]
	if ev["kind"] != "ledger_updated" || ev["source_message_id"] != "m1" || ev["project_id"] != "p1" || ev["item_id"] == "" {
		t.Fatal(ev)
	}
	if n := e.count("SELECT COUNT(*) FROM ledger_items WHERE source_message_id = 'm1' AND title = '請查 CI 失敗' AND status = 'untriaged' AND source_turn_id = 't1' AND owner_bot_id = 'b1' AND accountable_role = 'manager' AND id = '" + ev["item_id"].(string) + "'"); n != 1 {
		t.Fatal("item")
	}
	e.s.IngestUserPrompt(testCtx, prompt.RelaySrc{QueueClass: ports.QueueClassUser}, "b1", "m1", "t1", "請查 CI 失敗")
	if len(e.ev.seen) != 1 {
		t.Fatal("an already ingested message is not announced again")
	}
}

func TestOnlyTheProjectManagementEntryIsIngested(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "UPDATE bots SET parent_bot_id = 'b1' WHERE id = 'b2'; UPDATE projects SET mode = 'expert' WHERE id = 'p1';")
	e.auto = true
	user := prompt.RelaySrc{QueueClass: ports.QueueClassUser}
	e.s.IngestUserPrompt(testCtx, user, "b2", "m1", "t1", "child")
	e.s.IngestUserPrompt(testCtx, user, "b1", "m1", "t1", "expert executor")
	e.s.IngestUserPrompt(testCtx, user, "nobody", "m1", "t1", "unknown bot")
	if n := e.count("SELECT COUNT(*) FROM ledger_items"); n != 0 {
		t.Fatal("a child, a non-manager in an expert project, and an unknown bot are not management entries")
	}
	if err := e.store.Write(testCtx, func(q db.CoreConn) error {
		_, err := q.ExecContext(testCtx, "UPDATE projects SET deputy_bot_id = 'b2' WHERE id = 'p1'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.s.IngestUserPrompt(testCtx, user, "b2", "m1", "t1", "deputy")
	if err := e.store.Write(testCtx, func(q db.CoreConn) error {
		_, err := q.ExecContext(testCtx, "UPDATE bots SET role = 'manager' WHERE id = 'b1'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.s.IngestUserPrompt(testCtx, user, "b1", "m2", "t2", "manager")
	if n := e.count("SELECT COUNT(*) FROM ledger_items WHERE (owner_bot_id = 'b2' AND title = 'deputy') OR (owner_bot_id = 'b1' AND title = 'manager')"); n != 2 {
		t.Fatal("the deputy and the expert manager are management entries")
	}
}

func TestSQLMatchesTheRustSource(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../../crates/am-base/src/ledger.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{BotProjectSQL, DeputySQL, TopSQL, NextCodeSQL, InsertSQL, EventSQL, `pub const ACCOUNTABLE_ROLE: &str = "` + AccountableRole + `"`} {
		if !strings.Contains(string(raw), q) {
			t.Fatalf("SQL 與 Rust 原始碼不一致：%q", q)
		}
	}
	if _, err := New(Deps{}); err != ErrMissingDeps {
		t.Fatal(err)
	}
}
