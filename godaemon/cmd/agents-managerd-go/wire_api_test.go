package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
)

func TestTheAPIHookInboxWritesTheSharedShadowStore(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, "INSERT INTO projects(id,path,label,created_at) VALUES('p1','/tmp','p','t')"); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','b1','claude','tok','t')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if c.api.hookInbox.DB != c.store {
		t.Fatal("the hook inbox must write the one shadow store the core owns")
	}
	body := hookrecv.HookBody{BotID: "b1", Provider: "claude", Payload: map[string]any{"hook_event_name": "Stop", "session_id": "s1"}}
	first, err := c.api.hookInbox.Accept(ctx, body, hookinbox.SourceHTTP)
	if err != nil || first != hookinbox.Stored {
		t.Fatalf("first accept = %v, %v", first, err)
	}
	var n int64
	if err := c.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM hook_events WHERE bot_id='b1' AND source='http'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("hook_events rows = %d, want 1", n)
	}
}
