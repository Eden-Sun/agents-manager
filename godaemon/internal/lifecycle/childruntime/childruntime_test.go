package childruntime

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type env struct {
	t      *testing.T
	store  *db.CoreStore
	raw    *sql.DB
	events []string
}

func setup(t *testing.T) *env {
	store, path := testdb.ShadowStore(t, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort, fast) VALUES ('kid','p','kid','codex','h1','t','child','gpt-a','high',0);
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort, fast) VALUES ('top','p','top','codex','h2','t','user','gpt-a','high',0);`)
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return &env{t: t, store: store, raw: raw}
}

func (e *env) emit(_ context.Context, event string, data map[string]any) {
	e.events = append(e.events, event+":"+data["bot_id"].(string))
}

func (e *env) settings(id string) string {
	e.t.Helper()
	var out string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT COALESCE(model,'∅') || '/' || COALESCE(effort,'∅') || '/' || fast FROM bots WHERE id=?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&out)
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func sp(s string) *string { return &s }
func bp(b bool) *bool     { return &b }

func TestOnlyAChildsSettingsFollowAndOnlyTheFieldsThatChanged(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for _, id := range []string{"kid", "top"} {
		if err := Follow(ctx, e.store, e.emit, id, sp("gpt-b"), nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.settings("kid"); got != "gpt-b/high/0" {
		t.Fatalf("kid = %s", got)
	}
	if got := e.settings("top"); got != "gpt-a/high/0" {
		t.Fatalf("a top-level bot's settings are the user's: %s", got)
	}
	if strings.Join(e.events, ",") != "bot_changed:kid" {
		t.Fatalf("events = %v", e.events)
	}
	if err := Follow(ctx, e.store, e.emit, "kid", sp("gpt-b"), sp("high")); err != nil {
		t.Fatal(err)
	}
	if len(e.events) != 1 {
		t.Fatalf("an unchanged value writes nothing and emits nothing: %v", e.events)
	}
	if err := Follow(ctx, e.store, e.emit, "kid", nil, nil); err != nil || len(e.events) != 1 {
		t.Fatalf("nothing to follow: %v %v", err, e.events)
	}
}

func TestEffortCanBeSetClearedOrKeptAndFastFollowsOnlyWhenObserved(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if err := FollowWith(ctx, e.store, e.emit, "kid", nil, Set("low")); err != nil {
		t.Fatal(err)
	}
	if got := e.settings("kid"); got != "gpt-a/low/0" {
		t.Fatalf("set: %s", got)
	}
	if err := FollowWith(ctx, e.store, e.emit, "kid", nil, Clear()); err != nil {
		t.Fatal(err)
	}
	if got := e.settings("kid"); got != "gpt-a/∅/0" {
		t.Fatalf("clear means the CLI default: %s", got)
	}
	if err := FollowWith(ctx, e.store, e.emit, "kid", nil, Keep()); err != nil || len(e.events) != 2 {
		t.Fatalf("keep touches nothing: %v %v", err, e.events)
	}
	if err := FollowWithFast(ctx, e.store, e.emit, "kid", nil, Keep(), bp(true)); err != nil {
		t.Fatal(err)
	}
	if got := e.settings("kid"); got != "gpt-a/∅/1" {
		t.Fatalf("fast: %s", got)
	}
	if err := FollowWithFast(ctx, e.store, e.emit, "kid", sp("gpt-c"), Keep(), nil); err != nil {
		t.Fatal(err)
	}
	if got := e.settings("kid"); got != "gpt-c/∅/1" {
		t.Fatalf("an unobserved fast stays: %s", got)
	}
}

func TestAWriteThatFailsIsReportedSoTheCallerLeavesTheRuntimeAlone(t *testing.T) {
	e := setup(t)
	if _, err := e.raw.Exec("CREATE TRIGGER refuse BEFORE UPDATE ON bots BEGIN SELECT RAISE(ABORT, 'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if err := Follow(context.Background(), e.store, e.emit, "kid", sp("gpt-b"), nil); err == nil {
		t.Fatal("a failed write must be an error")
	}
	if len(e.events) != 0 {
		t.Fatalf("events = %v", e.events)
	}
}

func TestTheSQLIsTakenVerbatimFromRust(t *testing.T) {
	raw, err := os.ReadFile("../../../../crates/am-base/src/child_runtime.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(strings.Fields(string(raw)), " "), strings.Join(strings.Fields(sqlFollow), " ")) {
		t.Errorf("not in child_runtime.rs: %s", sqlFollow)
	}
}
