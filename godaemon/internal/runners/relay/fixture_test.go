package relay

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeQueue struct {
	mu    sync.Mutex
	calls []queued
	err   error
}

type queued struct {
	Bot, Text, CRID string
	From            *string
	Class           ports.QueueClass
}

func (f *fakeQueue) PromptRelayedQueueable(_ context.Context, botID ports.BotID, text, crid string, relayFrom *string, class ports.QueueClass) (ports.PromptOut, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return ports.PromptOut{}, f.err
	}
	f.calls = append(f.calls, queued{Bot: string(botID), Text: text, CRID: crid, From: relayFrom, Class: class})
	return ports.PromptOut{TurnID: fmt.Sprintf("t-%d", len(f.calls))}, nil
}

func (f *fakeQueue) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type env struct {
	t     *testing.T
	ctx   context.Context
	store *db.CoreStore
	deps  *Deps
	pid   string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, "")
	e := &env{t: t, ctx: context.Background(), store: store, pid: "p1"}
	e.deps = &Deps{Store: store, Locks: NewLocks()}
	e.exec("INSERT INTO projects(id,path,label,created_at) VALUES(?,?,?,?)", e.pid, "/tmp/p1", "p1", db.Now())
	return e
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

func (e *env) str(stmt string, args ...any) *string {
	e.t.Helper()
	var out *string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(e.ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		var s sql.NullString
		if rows.Next() {
			if err := rows.Scan(&s); err != nil {
				return err
			}
		}
		if s.Valid {
			v := s.String
			out = &v
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
	return out
}

func (e *env) bot(name, kind string) string {
	e.t.Helper()
	id := db.NewULID()
	e.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES(?,?,?,?,?,?)", id, e.pid, name, kind, "tok-"+id, db.Now())
	e.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES(?,?,?)", db.NewULID(), id, db.Now())
	return id
}

func (e *env) run(botID string) string {
	e.t.Helper()
	id := db.NewULID()
	e.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES(?,?,'running','idle',?)", id, botID, db.Now())
	return id
}

func (e *env) conv(botID string) string {
	e.t.Helper()
	c := e.str("SELECT id FROM conversations WHERE bot_id=?", botID)
	if c == nil {
		e.t.Fatalf("no conversation for %s", botID)
	}
	return *c
}

func iso(d time.Duration) string {
	return time.Now().UTC().Add(d).Format("2006-01-02T15:04:05.000Z")
}
