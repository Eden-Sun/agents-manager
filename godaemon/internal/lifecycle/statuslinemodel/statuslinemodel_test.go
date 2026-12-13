package statuslinemodel

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agylive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

type env struct {
	t        *testing.T
	store    *db.CoreStore
	raw      *sql.DB
	svc      *Service
	statuses []string
	changed  []string
}

func setup(t *testing.T) *env {
	store, path := testdb.ShadowStore(t, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');`)
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	e := &env{t: t, store: store, raw: raw}
	e.svc = New(Deps{
		Store:         store,
		EmitBotStatus: func(_ context.Context, bot ports.BotID) { e.statuses = append(e.statuses, string(bot)) },
		Agy: agylive.Store{
			DB:       store,
			Emit:     func(_ context.Context, event string, _ map[string]any) { e.changed = append(e.changed, event) },
			EmitStat: func(_ context.Context, bot string) { e.statuses = append(e.statuses, bot) },
		},
	})
	return e
}

func (e *env) exec(sqlText string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), sqlText, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", sqlText, err)
	}
}

func (e *env) bot(kind, managedBy string, model *string) string {
	id := db.NewULID()
	e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model) VALUES (?,'p',?,?,?,'t',?,?)", id, "b-"+id, kind, "h-"+id, managedBy, model)
	return id
}

func (e *env) run(bot string, runtime *string) string {
	id := db.NewULID()
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at, runtime_model) VALUES (?,?,'running','idle',?,?)", id, bot, db.Now(), runtime)
	return id
}

func (e *env) fetchRun(id string) db.Run {
	e.t.Helper()
	var r *db.Run
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		r, err = db.Fetch[db.Run](context.Background(), q, id)
		return err
	}); err != nil || r == nil {
		e.t.Fatal(err)
	}
	return *r
}

func (e *env) botModel(id string) string {
	var b *db.Bot
	_ = e.store.Read(func(q db.CoreConn) (err error) {
		b, err = db.Fetch[db.Bot](context.Background(), q, id)
		return err
	})
	if b == nil || b.Model == nil {
		return "<nil>"
	}
	return *b.Model
}

func (e *env) runtime(run string) string {
	r := e.fetchRun(run)
	if r.RuntimeModel == nil {
		return "<nil>"
	}
	return *r.RuntimeModel
}

func (e *env) send(run string, model any) {
	e.svc.AdoptStatuslineModel(context.Background(), e.fetchRun(run), map[string]any{"hook_event_name": "StatusLine", "session_id": "s-750", "model": model})
}

func sp(s string) *string { return &s }

func TestTheStatuslineModelCorrectsRuntimeModelButNeverTheConfiguredOne(t *testing.T) {
	e := setup(t)
	bot := e.bot("claude", "user", sp("claude-opus-5-5"))
	run := e.run(bot, sp("claude-opus-5-5"))
	e.send(run, map[string]any{"id": "claude-opus-5", "display_name": "Opus 5"})
	if got := e.runtime(run); got != "claude-opus-5" {
		t.Fatalf("what runs is the fallback version, got %s", got)
	}
	if got := e.botModel(bot); got != "claude-opus-5-5" {
		t.Fatalf("the configured model stays so the UI can draw the drift, got %s", got)
	}
	if len(e.statuses) != 1 {
		t.Fatalf("one bot_status, got %v", e.statuses)
	}
	e.send(run, map[string]any{"display_name": "Opus 5.5"})
	e.send(run, map[string]any{"id": "  "})
	e.send(run, nil)
	if got := e.runtime(run); got != "claude-opus-5" {
		t.Fatalf("no id, blank id and no model keep the value, got %s", got)
	}
	e.send(run, map[string]any{"id": "claude-opus-5-5"})
	if got := e.runtime(run); got != "claude-opus-5-5" {
		t.Fatalf("back to the configured version converges, got %s", got)
	}
	e.exec("UPDATE runs SET runtime_model = 'opus' WHERE id = ?", run)
	e.send(run, map[string]any{"id": "claude-opus-5-5"})
	if got := e.runtime(run); got != "opus" {
		t.Fatalf("an alias of the same family is not a divergence, got %s", got)
	}
	e.send(run, map[string]any{"id": "claude-sonnet-5-5"})
	if got := e.runtime(run); got != "claude-sonnet-5-5" {
		t.Fatalf("another family is a real switch, got %s", got)
	}
}

func TestStatuslineModelDoesNotOverwriteContext1MVariantsOfSameFamily(t *testing.T) {
	e := setup(t)
	bot := e.bot("claude", "user", nil)
	run := e.run(bot, nil)
	e.exec("UPDATE runs SET runtime_model = 'sonnet[1m]' WHERE id = ?", run)
	e.send(run, map[string]any{"id": "claude-sonnet-5-5"})
	if got := e.runtime(run); got != "sonnet[1m]" {
		t.Fatalf("the [1m] variant is not overwritten by a same-family full id, got %s", got)
	}
	e.exec("UPDATE runs SET runtime_model = 'claude-sonnet-5-5[1m]' WHERE id = ?", run)
	e.send(run, map[string]any{"id": "claude-sonnet-5-5"})
	if got := e.runtime(run); got != "claude-sonnet-5-5[1m]" {
		t.Fatalf("got %s", got)
	}
	e.send(run, map[string]any{"id": "claude-opus-5-5"})
	if got := e.runtime(run); got != "claude-opus-5-5" {
		t.Fatalf("another family overwrites the [1m] variant, got %s", got)
	}
}

func TestAnEndedRunAndADBErrorKeepTheOldValue(t *testing.T) {
	e := setup(t)
	bot := e.bot("claude", "user", nil)
	old := e.run(bot, sp("claude-opus-5-5"))
	e.exec("UPDATE runs SET state='exited', ended_at=? WHERE id=?", db.Now(), old)
	e.send(old, map[string]any{"id": "claude-haiku-4-5"})
	if got := e.runtime(old); got != "claude-opus-5-5" {
		t.Fatalf("an ended run is not rewritten, got %s", got)
	}
	cur := e.run(bot, sp("claude-opus-5-5"))
	if _, err := e.raw.Exec("CREATE TRIGGER refuse_runtime BEFORE UPDATE OF runtime_model ON runs BEGIN SELECT RAISE(ABORT, 'boom'); END"); err != nil {
		t.Fatal(err)
	}
	e.send(cur, map[string]any{"id": "claude-opus-5"})
	if got := e.runtime(cur); got != "claude-opus-5-5" || len(e.statuses) != 0 {
		t.Fatalf("a DB error keeps the old value, got %s statuses=%v", got, e.statuses)
	}
}

func TestAnAgyStatuslineModelCorrectsTheRuntimeAndAChildsSettings(t *testing.T) {
	e := setup(t)
	kid := e.bot("agy", "child", sp("gemini-3.8-flash-low"))
	run := e.run(kid, nil)
	e.send(run, map[string]any{"id": "gemini-3.8-flash-high"})
	if got := e.runtime(run); got != "gemini-3.8-flash-high" {
		t.Fatalf("runtime = %s", got)
	}
	if got := e.botModel(kid); got != "gemini-3.8-flash-high" {
		t.Fatalf("the child's settings follow, got %s", got)
	}
	if len(e.changed) != 1 || len(e.statuses) != 1 {
		t.Fatalf("changed=%v statuses=%v", e.changed, e.statuses)
	}
	e.send(run, map[string]any{"id": "gemini-3.8-flash-high"})
	if len(e.statuses) != 1 {
		t.Fatal("the same model writes nothing")
	}
	top := e.bot("agy", "user", sp("gemini-3.8-flash-low"))
	run2 := e.run(top, nil)
	e.send(run2, map[string]any{"id": "gemini-3.8-flash-high"})
	if got := e.runtime(run2); got != "<nil>" {
		t.Fatalf("a user bot with no runtime yet is not filled, got %s", got)
	}
	if _, err := e.raw.Exec("CREATE TRIGGER refuse_follow BEFORE UPDATE ON bots BEGIN SELECT RAISE(ABORT, 'boom'); END"); err != nil {
		t.Fatal(err)
	}
	e.send(run, map[string]any{"id": "gemini-3.8-flash-medium"})
	if got := e.runtime(run); got != "gemini-3.8-flash-high" {
		t.Fatalf("a child whose settings cannot follow keeps the runtime so the next sweep retries, got %s", got)
	}
}

func TestAHookStyleStringModelIsAdopted(t *testing.T) {
	e := setup(t)
	bot := e.bot("claude", "user", sp("claude-opus-5-5"))
	run := e.run(bot, sp("claude-opus-5-5"))
	e.send(run, "claude-sonnet-5-5")
	if got := e.runtime(run); got != "claude-sonnet-5-5" {
		t.Fatalf("a plain string model from a tool hook is adopted, got %s", got)
	}
	e.send(run, "  ")
	e.send(run, 123)
	if got := e.runtime(run); got != "claude-sonnet-5-5" {
		t.Fatalf("blank or non-string models keep the value, got %s", got)
	}
	e.send(run, map[string]any{"id": "claude-opus-5-5"})
	if got := e.runtime(run); got != "claude-opus-5-5" {
		t.Fatalf("the statusline object form still converges, got %s", got)
	}
}

func TestAHookModelIsReadAsAStringOrAnObject(t *testing.T) {
	cases := []struct {
		model any
		want  string
		ok    bool
	}{
		{"claude-opus-5", "claude-opus-5", true},
		{" claude-opus-5 ", "claude-opus-5", true},
		{map[string]any{"id": "claude-sonnet-5-5", "display_name": "Sonnet 5.5"}, "claude-sonnet-5-5", true},
		{"", "", false},
		{"Opus 5.5", "Opus 5.5", false},
		{map[string]any{"display_name": "Opus 5"}, "", false},
		{nil, "", false},
	}
	for _, c := range cases {
		got, ok := ClaudeModelID(map[string]any{"model": c.model})
		if got != c.want || ok != c.ok {
			t.Errorf("%v: got %q %v", c.model, got, ok)
		}
	}
	if _, ok := ClaudeModelID(map[string]any{"hook_event_name": "Stop"}); ok {
		t.Error("an older CLI's hook has no model")
	}
}
