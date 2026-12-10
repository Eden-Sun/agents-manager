package projection

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var bg = context.Background()

type alert struct{ reason, subject, detail string }

type fakeOwned struct {
	bots     map[string]bool
	projects map[string]bool
	alerts   []alert
}

func (o *fakeOwned) Owns(b db.Bot) bool {
	return o.bots[b.ID] || (b.ParentBotID != nil && o.bots[*b.ParentBotID]) || o.projects[b.ProjectID]
}

func (o *fakeOwned) LoadOwned(context.Context) (Owned, error) { return o, nil }

func (o *fakeOwned) OpsAlert(_ context.Context, reason, subject, detail string) {
	o.alerts = append(o.alerts, alert{reason, subject, detail})
}

type env struct {
	t     *testing.T
	dir   string
	path  string
	db    *db.CoreStore
	raw   *sql.DB
	owned *fakeOwned
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, shadow := testdb.ShadowStore(t, "")
	raw, err := sql.Open("sqlite", "file:"+shadow+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return &env{t: t, dir: dir, path: filepath.Join(dir, "config.toml"), db: store, raw: raw, owned: &fakeOwned{bots: map[string]bool{}, projects: map[string]bool{}}}
}

func seeded(t *testing.T, bots ...string) (*env, *config.Store) {
	t.Helper()
	e := newEnv(t)
	if err := e.projectText(configText(bots...)); err != nil {
		t.Fatal(err)
	}
	return e, e.load()
}

func configText(bots ...string) string {
	text := "[server]\nlisten = '127.0.0.1:7788'\n\n[[projects]]\nid = 'p1'\npath = '/tmp'\nlabel = 'demo'\nhost = 'remote'\n"
	for _, b := range bots {
		text += fmt.Sprintf("\n[[projects.bots]]\nid = '%s'\nname = '%s'\nkind = 'claude'\n", b, b)
	}
	return text
}

const bareServer = "[server]\nlisten = '127.0.0.1:7788'\n"

func (e *env) write(text string) {
	e.t.Helper()
	if err := os.WriteFile(e.path, []byte(text), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) text() string {
	e.t.Helper()
	raw, err := os.ReadFile(e.path)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(raw)
}

func (e *env) load() *config.Store {
	e.t.Helper()
	s, err := config.OpenShadowStore(bg, e.path, localfs.New())
	if err != nil {
		e.t.Fatalf("open config: %v", err)
	}
	s.SetHooks(configcheck.Hooks{})
	return s
}

func (e *env) svc(store ConfigStore) *Service {
	return &Service{Config: store, Store: e.db, Owned: e.owned}
}

func (e *env) project(store *config.Store) error {
	return e.svc(store).ProjectAtStartup(bg, false)
}

func (e *env) projectText(text string) error {
	e.write(text)
	return e.project(e.load())
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if err := e.db.Write(bg, func(q db.CoreConn) error {
		_, err := q.ExecContext(bg, stmt, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) ddl(stmt string) {
	e.t.Helper()
	if _, err := e.raw.Exec(stmt); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) rows(stmt string, args ...any) [][]string {
	e.t.Helper()
	var out [][]string
	if err := e.db.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(bg, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		cols, err := rows.Columns()
		if err != nil {
			return err
		}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return err
			}
			row := make([]string, len(cols))
			for i, v := range vals {
				switch x := v.(type) {
				case nil:
					row[i] = "<nil>"
				case []byte:
					row[i] = string(x)
				default:
					row[i] = fmt.Sprint(x)
				}
			}
			out = append(out, row)
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
	return out
}

func flat(rows [][]string) string {
	parts := make([]string, len(rows))
	for i, r := range rows {
		parts[i] = strings.Join(r, "|")
	}
	return strings.Join(parts, ",")
}

func (e *env) liveBots() []db.Bot {
	e.t.Helper()
	var out []db.Bot
	if err := e.db.Read(func(q db.CoreConn) error {
		var err error
		out, err = db.LiveBots(bg, q)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) liveBotIDs() string {
	var ids []string
	for _, b := range e.liveBots() {
		ids = append(ids, b.ID)
	}
	return strings.Join(ids, ",")
}

func (e *env) liveProjects() []db.Project {
	e.t.Helper()
	var out []db.Project
	if err := e.db.Read(func(q db.CoreConn) error {
		var err error
		out, err = db.LiveProjects(bg, q)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) deletedAt(bot string) string {
	return e.rows("SELECT deleted_at FROM bots WHERE id = ?", bot)[0][0]
}

func (e *env) insertChild() {
	e.exec(`INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at)
             VALUES ('child-review','p1','review','claude','[]',0,1,'tok','child',?)`, db.Now())
}

func mustGet(t *testing.T, s *config.Store) config.Config {
	t.Helper()
	cfg, err := s.Get()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func sp(s string) *string { return &s }

func refusedOf(err error) *ProjectionRefused {
	var r *ProjectionRefused
	errors.As(err, &r)
	return r
}

func isNotInConfig(err error) bool {
	var n *NotInConfig
	return errors.As(err, &n)
}

func isDeleteRefused(err error) bool {
	var r *DeleteRefused
	return errors.As(err, &r)
}

func wantErr(t *testing.T, err error, parts ...string) string {
	t.Helper()
	if err == nil {
		t.Fatalf("want an error containing %v", parts)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Fatalf("%q is not in %v", p, err)
		}
	}
	return err.Error()
}

type hookedStore struct {
	*config.Store
	afterChange func()
}

func (h *hookedStore) ChangeGuarded(ctx context.Context, edit func(*config.Config) error, guard func(config.Config) error) (config.Change, error) {
	c, err := h.Store.ChangeGuarded(ctx, edit, guard)
	if err == nil && c.Written != nil && h.afterChange != nil {
		h.afterChange()
	}
	return c, err
}

func sameConfig(a, b config.Config) bool {
	return reflect.DeepEqual(a, b)
}
