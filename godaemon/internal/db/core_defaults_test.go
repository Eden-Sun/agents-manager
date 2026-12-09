package db

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func TestConstructorsReadBackAsTheDDLDefaults(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	cs, err := NewCoreStore(openShadowForTest(t, shadowCopyOf(t, live), live))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = cs.Write(ctx, func(q CoreConn) error {
		seedCoreProject(t, q)
		for _, stmt := range []string{
			`INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1', 'p1', 'a', 'claude', 'h', 't0')`,
			`INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1', 'b1', 't0')`,
			`INSERT INTO runs (id, bot_id, state, started_at) VALUES ('r1', 'b1', 'running', 't0')`,
			`INSERT INTO turns (id, conversation_id, origin, status, created_at) VALUES ('t1', 'c1', 'web', 'in_flight', 't0')`,
			`INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES ('m1', 'c1', 'user', 'hi', 'web', 't0')`,
		} {
			if _, err := q.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("raw minimal insert %q: %v", stmt, err)
			}
		}

		gotBot, err := Fetch[Bot](ctx, q, "b1")
		if err != nil || gotBot == nil {
			t.Fatalf("fetch bot: %v", err)
		}
		wantBot := NewBot("b1", "p1", "a", "claude", "h", "t0")
		assertRecordEqual(t, "bots", gotBot, &wantBot)

		gotRun, err := Fetch[Run](ctx, q, "r1")
		if err != nil || gotRun == nil {
			t.Fatalf("fetch run: %v", err)
		}
		wantRun := NewRun("r1", "b1", "running", "t0")
		assertRecordEqual(t, "runs", gotRun, &wantRun)

		gotTurn, err := Fetch[Turn](ctx, q, "t1")
		if err != nil || gotTurn == nil {
			t.Fatalf("fetch turn: %v", err)
		}
		wantTurn := NewTurn("t1", "c1", "web", "in_flight", "t0")
		assertRecordEqual(t, "turns", gotTurn, &wantTurn)

		gotMsg, err := Fetch[Message](ctx, q, "m1")
		if err != nil || gotMsg == nil {
			t.Fatalf("fetch message: %v", err)
		}
		wantMsg := NewMessage("m1", "c1", "user", "hi", "web", "t0")
		assertRecordEqual(t, "messages", gotMsg, &wantMsg)

		gotConv, err := Fetch[Conversation](ctx, q, "c1")
		if err != nil || gotConv == nil {
			t.Fatalf("fetch conversation: %v", err)
		}
		wantConv := NewConversation("c1", "b1", "t0")
		assertRecordEqual(t, "conversations", gotConv, &wantConv)

		if err := Insert(ctx, q, ptr(NewBot("b2", "p1", "b", "codex", "h2", "t0"))); err != nil {
			return err
		}
		back, err := Fetch[Bot](ctx, q, "b2")
		if err != nil || back == nil {
			t.Fatalf("fetch constructed bot: %v", err)
		}
		want2 := NewBot("b2", "p1", "b", "codex", "h2", "t0")
		assertRecordEqual(t, "bots(constructed insert)", back, &want2)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func ptr[T any](v T) *T { return &v }

func assertRecordEqual[T any](t *testing.T, name string, got, want *T) {
	t.Helper()
	if m, ok := any(got).(*Message); ok {
		any(want).(*Message).Seq = m.Seq
	}
	if !reflect.DeepEqual(*got, *want) {
		t.Fatalf("%s: read-back differs from the constructor (DDL default drift):\n got  %#v\n want %#v", name, *got, *want)
	}
}
