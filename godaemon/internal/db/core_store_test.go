package db

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

type ddlColumn struct {
	name     string
	ctype    string
	nullable bool
}

func ddlColumnsOf(t *testing.T, live, table string) []ddlColumn {
	t.Helper()
	ro := openROForTest(t, live)
	rows, err := ro.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []ddlColumn
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		out = append(out, ddlColumn{name: name, ctype: ctype, nullable: notnull == 0 && pk == 0})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCoreRecordStructsMatchTheDDL(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	cases := []struct {
		table string
		typ   reflect.Type
	}{
		{"bots", reflect.TypeFor[Bot]()},
		{"runs", reflect.TypeFor[Run]()},
		{"turns", reflect.TypeFor[Turn]()},
		{"messages", reflect.TypeFor[Message]()},
		{"conversations", reflect.TypeFor[Conversation]()},
		{"projects", reflect.TypeFor[Project]()},
	}
	for _, c := range cases {
		ddl := ddlColumnsOf(t, live, c.table)
		if len(ddl) == 0 {
			t.Fatalf("%s: no DDL columns", c.table)
		}
		byName := map[string]reflect.StructField{}
		var rowidFields int
		for i := 0; i < c.typ.NumField(); i++ {
			f := c.typ.Field(i)
			tag := f.Tag.Get("db")
			if tag == "" {
				t.Fatalf("%s.%s has no db tag", c.typ.Name(), f.Name)
			}
			if _, opt, _ := strings.Cut(tag, ","); opt == "rowid" {
				rowidFields++
				if f.Type.Kind() != reflect.Int64 {
					t.Fatalf("%s.%s rowid field must be int64", c.typ.Name(), f.Name)
				}
				continue
			}
			name, _, _ := strings.Cut(tag, ",")
			byName[name] = f
		}
		if c.table == "messages" && rowidFields != 1 {
			t.Fatalf("messages must carry exactly one rowid field, got %d", rowidFields)
		}
		if c.table != "messages" && rowidFields != 0 {
			t.Fatalf("%s must not carry a rowid field", c.table)
		}
		if len(byName) != len(ddl) {
			t.Fatalf("%s: struct has %d columns, DDL has %d", c.table, len(byName), len(ddl))
		}
		for _, col := range ddl {
			f, ok := byName[col.name]
			if !ok {
				t.Fatalf("%s: DDL column %s missing from struct %s", c.table, col.name, c.typ.Name())
			}
			isPtr := f.Type.Kind() == reflect.Pointer
			if isPtr != col.nullable {
				t.Fatalf("%s.%s: pointer=%v but DDL nullable=%v", c.table, col.name, isPtr, col.nullable)
			}
			base := f.Type
			if isPtr {
				base = f.Type.Elem()
			}
			want := map[string]reflect.Kind{"TEXT": reflect.String, "INTEGER": reflect.Int64}[col.ctype]
			if want == 0 || base.Kind() != want {
				t.Fatalf("%s.%s: DDL type %s does not match Go kind %s", c.table, col.name, col.ctype, base.Kind())
			}
		}
	}
}

func seedCoreProject(t *testing.T, q CoreConn) {
	t.Helper()
	if _, err := q.ExecContext(context.Background(), `INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/x', 'x', 't0')`); err != nil {
		t.Fatal(err)
	}
}

func TestCoreRecordsRoundTripInsideOneWriteTx(t *testing.T) {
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
		if err := Insert(ctx, q, &Bot{ID: "b1", ProjectID: "p1", Name: "a", Kind: "claude", Fast: 0, ArgsJSON: "[]", Autostart: 0, InjectHooks: 1, AutoApprove: 1, EnvJSON: "{}", ManagedBy: "user", HookToken: "h", CreatedAt: "t0", IsPrimary: 0, PrimaryPosition: 0, Position: 0, ManagerUse: 1}); err != nil {
			return err
		}
		if err := Insert(ctx, q, &Conversation{ID: "c1", BotID: "b1", CreatedAt: "t0"}); err != nil {
			return err
		}
		if err := Insert(ctx, q, &Run{ID: "r1", BotID: "b1", State: "running", AgentStatus: "unknown", Adopted: 0, StartedAt: "t0", RuntimeFast: nil, DaemonURLInjected: 0}); err != nil {
			return err
		}
		if err := Insert(ctx, q, &Turn{ID: "t1", ConversationID: "c1", RunID: strPtr("r1"), Origin: "web", Status: "in_flight", Delivery: "pending", QueueClass: "user", CreatedAt: "t0", DeliveryVerified: 1, AutoResend: 1, CacheTTLSecs: 300}); err != nil {
			return err
		}
		if err := Insert(ctx, q, &Message{ID: "m1", ConversationID: "c1", TurnID: strPtr("t1"), Role: "user", Content: "hi", Source: "web", CreatedAt: "t0", Incomplete: 0}); err != nil {
			return err
		}
		if err := Insert(ctx, q, &Message{ID: "m2", ConversationID: "c1", TurnID: strPtr("t1"), Role: "assistant", Content: "yo", Source: "hook", CreatedAt: "t1", Incomplete: 0}); err != nil {
			return err
		}

		bot, err := Fetch[Bot](ctx, q, "b1")
		if err != nil || bot == nil || bot.Name != "a" || bot.Model != nil || bot.ArgsJSON != "[]" {
			t.Fatalf("fetch bot inside tx: %#v err=%v", bot, err)
		}
		run, err := Fetch[Run](ctx, q, "r1")
		if err != nil || run == nil || run.State != "running" {
			t.Fatalf("fetch run inside tx: %#v err=%v", run, err)
		}
		run.State = "stopped"
		run.EndedAt = strPtr("t9")
		if ok, err := Replace(ctx, q, run); err != nil || !ok {
			t.Fatalf("replace run: ok=%v err=%v", ok, err)
		}
		if ok, err := Patch[Turn](ctx, q, "t1", Row{"status": "completed", "completed_at": "t8"}); err != nil || !ok {
			t.Fatalf("patch turn: ok=%v err=%v", ok, err)
		}
		if ok, err := Remove[Message](ctx, q, "m2"); err != nil || !ok {
			t.Fatalf("remove message: ok=%v err=%v", ok, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("a write tx that reads and writes through its own handle must commit: %v", err)
	}

	err = cs.Read(func(q CoreConn) error {
		run, err := Fetch[Run](ctx, q, "r1")
		if err != nil || run == nil || run.State != "stopped" || run.EndedAt == nil || *run.EndedAt != "t9" || run.AgentStatus != "unknown" {
			t.Fatalf("run after replace = %#v err=%v", run, err)
		}
		turn, err := Fetch[Turn](ctx, q, "t1")
		if err != nil || turn == nil || turn.Status != "completed" || turn.CompletedAt == nil || *turn.CompletedAt != "t8" {
			t.Fatalf("turn after patch = %#v err=%v", turn, err)
		}
		m, err := Fetch[Message](ctx, q, "m1")
		if err != nil || m == nil {
			t.Fatalf("fetch message: %v", err)
		}
		if m.Seq <= 0 {
			t.Fatalf("message seq must be the rowid, got %d", m.Seq)
		}
		gone, err := Fetch[Message](ctx, q, "m2")
		if err != nil || gone != nil {
			t.Fatalf("removed message must be absent: %#v err=%v", gone, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCoreRecordErrorClassesAndGuards(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	cs, err := NewCoreStore(openShadowForTest(t, shadowCopyOf(t, live), live))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err = cs.Write(ctx, func(q CoreConn) error {
		seedCoreProject(t, q)
		bot := &Bot{ID: "b1", ProjectID: "p1", Name: "a", Kind: "claude", ArgsJSON: "[]", EnvJSON: "{}", ManagedBy: "user", HookToken: "h", CreatedAt: "t0", InjectHooks: 1, AutoApprove: 1, ManagerUse: 1}
		if err := Insert(ctx, q, bot); err != nil {
			return err
		}
		dup := *bot
		if err := Insert(ctx, q, &dup); SQLiteCode(err) != SQLiteConstraint {
			t.Fatalf("duplicate primary key must be a constraint error, got %v", err)
		}
		if err := Insert(ctx, q, &Run{ID: "r2", BotID: "b1", State: "bogus", AgentStatus: "unknown", StartedAt: "t0"}); SQLiteCode(err) != SQLiteConstraint {
			t.Fatalf("CHECK violation must be a constraint error, got %v", err)
		}
		if _, err := Patch[Bot](ctx, q, "b1", Row{"nope": 1}); !errors.Is(err, ErrUnknownColumn) {
			t.Fatalf("unknown column must be refused, got %v", err)
		}
		if _, err := Patch[Bot](ctx, q, "b1", Row{"id": "b9"}); !errors.Is(err, ErrUnknownColumn) {
			t.Fatalf("patch must not change the primary key, got %v", err)
		}
		if _, err := Patch[Bot](ctx, q, "b1", Row{}); err == nil {
			t.Fatal("an empty patch must be refused")
		}
		if ok, err := Replace(ctx, q, &Run{ID: "missing", BotID: "b1", State: "running", AgentStatus: "unknown", StartedAt: "t0"}); err != nil || ok {
			t.Fatalf("replace of a missing row must be (false, nil): ok=%v err=%v", ok, err)
		}
		if got, err := Fetch[Bot](ctx, q, "missing"); err != nil || got != nil {
			t.Fatalf("missing row must be (nil, nil): %#v err=%v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertDatabaseIntact(t, live)
}

func TestCoreStoreRefusesAFormalHandleForWrites(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, live)
	if _, err := NewCoreStore(rw); !errors.Is(err, ErrNotShadowHandle) {
		t.Fatalf("CoreStore must refuse a formal handle, got %v", err)
	}
}

func strPtr(s string) *string { return &s }
