package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
)

const (
	endedRun   = "INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, started_at, ended_at) VALUES (?,?,'stopped','idle',?,?,'2026-09-01T00:01:00Z')"
	insertKid  = "INSERT INTO bots (id, project_id, name, kind, hook_token, managed_by, parent_bot_id, created_at) VALUES (?,?,?,'claude','tok','child',?,?)"
	membersURL = "/api/projects/p1/members"
)

type nobodyOwned struct{}

func (nobodyOwned) LoadOwned(context.Context) (projection.Owned, error) {
	return projection.NothingOwned{}, nil
}
func (nobodyOwned) OpsAlert(context.Context, string, string, string) {}

type projectedConfig struct {
	*fakeConfig
	svc              *projection.Service
	store            *config.Store
	fail             map[string]error
	after            map[string]func()
	beforeTrackedAdd func()
}

func (c *projectedConfig) step(name string, run func() error) error {
	if err := c.fail[name]; err != nil {
		return err
	}
	if err := run(); err != nil {
		return err
	}
	if f := c.after[name]; f != nil {
		f()
	}
	return nil
}

func (c *projectedConfig) BotEntryJSON(ctx context.Context, pid, id string) *string {
	cfg, err := c.store.Get()
	if err != nil {
		return nil
	}
	for _, p := range cfg.Projects {
		if p.ID == nil || *p.ID != pid {
			continue
		}
		for _, b := range p.Bots {
			if b.ID != nil && *b.ID == id {
				s := `{"name":"entry"}`
				return &s
			}
		}
	}
	return nil
}

func (c *projectedConfig) AddBotEntry(ctx context.Context, pid string, b config.BotCfg) error {
	return c.step("add", func() error { return c.svc.AddBotEntry(ctx, pid, b) })
}

func (c *projectedConfig) RemoveBotEntry(ctx context.Context, pid, id string) error {
	return c.step("remove", func() error { return c.svc.RemoveBotEntry(ctx, pid, id) })
}

func (c *projectedConfig) AddBotEntryTracked(ctx context.Context, pid string, b config.BotCfg) ([]byte, error) {
	var written []byte
	if c.beforeTrackedAdd != nil {
		c.beforeTrackedAdd()
	}
	err := c.step("add", func() error { var err error; written, err = c.svc.AddBotEntryTracked(ctx, pid, b); return err })
	return written, err
}

func (c *projectedConfig) RemoveBotEntryIfUnchanged(ctx context.Context, pid, id string, written []byte) error {
	return c.step("remove", func() error { return c.svc.RemoveBotEntryIfUnchanged(ctx, pid, id, written) })
}

func (c *projectedConfig) SetBotForkFrom(ctx context.Context, pid, id string, from *string) error {
	return c.step("fork", func() error { return c.svc.SetBotForkFrom(ctx, pid, id, from) })
}

func (c *projectedConfig) CreateBot(ctx context.Context, pid string, b NewBotCfg) (CreatedBot, error) {
	name, err := b.PickName(func(string) bool { return false })
	if err != nil {
		return CreatedBot{}, err
	}
	err = c.step("create", func() error {
		return c.svc.AddBotEntry(ctx, pid, config.BotCfg{ID: &b.ID, Name: name, Kind: b.Kind, Role: b.Role, Track: b.Track, ForkFrom: b.ForkFrom, ManagerUse: true, Model: b.Model, Effort: b.Effort,
			Args: b.Args, Autostart: b.Autostart, InjectHooks: b.InjectHooks, AutoApprove: b.AutoApprove, Identity: b.Identity, Env: b.Env})
	})
	return CreatedBot{BotID: b.ID, Name: name}, err
}

func (c *projectedConfig) PatchBot(ctx context.Context, id string, p BotPatch) error {
	return c.step("patch", func() error {
		return c.svc.UpdateAndProject(ctx, func(cfg *config.Config) error {
			for i := range cfg.Projects {
				for j := range cfg.Projects[i].Bots {
					if b := &cfg.Projects[i].Bots[j]; b.ID != nil && *b.ID == id {
						if p.Role != nil {
							b.Role = *p.Role
						}
						if p.Track != nil {
							b.Track = *p.Track
						}
						return nil
					}
				}
			}
			return ErrNoBot
		})
	})
}

type hireEnv struct {
	*coreEnv
	cfg *projectedConfig
}

func newHireEnv(t *testing.T) *hireEnv {
	t.Helper()
	e := newCoreEnv(t)
	path := filepath.Join(t.TempDir(), "config.toml")
	text := "[server]\nlisten = '127.0.0.1:7788'\n" +
		"\n[[projects]]\nid = 'p1'\npath = '/tmp/p1'\nlabel = 'P1'\nhost = 'local'\nmode = 'expert'\n"
	for _, b := range []struct{ id, kind, role, extra string }{
		{"boss", "claude", "manager", ""}, {"worker", "claude", "executor", ""},
		{"codex-src", "codex", "executor", "model = 'gpt-6.1-terra'\neffort = 'medium'\nidentity = 'co0'\n"},
		{"codex-fresh", "codex", "executor", ""}, {"codex-gone", "codex", "executor", ""},
	} {
		text += fmt.Sprintf("\n[[projects.bots]]\nid = '%s'\nname = '%s'\nkind = '%s'\nrole = '%s'\n%s", b.id, b.id, b.kind, b.role, b.extra)
	}
	for _, p := range []string{"p2", "flat", "closed"} {
		mode := "expert"
		if p == "flat" {
			mode = "parent_child"
		}
		text += fmt.Sprintf("\n[[projects]]\nid = '%s'\npath = '/tmp/%s'\nlabel = '%s'\nhost = 'local'\nmode = '%s'\n"+
			"\n[[projects.bots]]\nid = '%s-boss'\nname = 'boss'\nkind = 'claude'\nrole = 'manager'\n", p, p, p, mode, p)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := config.OpenShadowStore(e.ctx, path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	svc := &projection.Service{Config: store, Store: e.store, Owned: nobodyOwned{}}
	if err := svc.ProjectAtStartup(e.ctx, false); err != nil {
		t.Fatal(err)
	}
	m := &hireEnv{coreEnv: e, cfg: &projectedConfig{fakeConfig: e.cfg, svc: svc, store: store, fail: map[string]error{}, after: map[string]func(){}}}
	e.rt.Config = m.cfg
	e.rt.RefuseHandedOff = func(context.Context, string) error { return nil }
	e.create.identities["co0"] = "codex"
	e.exec(endedRun, "r-src", "codex-src", "sid-src", "2026-09-01T00:00:00Z")
	e.exec(endedRun, "r-worker", "worker", "sid-worker", "2026-09-01T00:00:00Z")
	e.exec(endedRun, "r-gone", "codex-gone", "sid-gone", "2026-09-01T00:00:00Z")
	e.exec("UPDATE bots SET deleted_at='t' WHERE id IN ('codex-gone','closed-boss')")
	e.exec("UPDATE projects SET deleted_at='t' WHERE id='closed'")
	return m
}

func (e *hireEnv) kid(id, name, project, parent string) {
	e.exec(insertKid, id, project, name, parent, db.Now())
}

func (e *hireEnv) ddl(stmt string) {
	e.t.Helper()
	raw, err := sql.Open("sqlite", "file:"+e.path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		e.t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(stmt); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *hireEnv) configText() string {
	e.t.Helper()
	cfg, err := e.cfg.store.Get()
	if err != nil {
		e.t.Fatal(err)
	}
	var out strings.Builder
	for _, p := range cfg.Projects {
		for _, b := range p.Bots {
			fmt.Fprintf(&out, "%s/%s role=%s track=%s fork=%s\n", *p.ID, b.Name, strOr(b.Role), strOr(b.Track), strOr(b.ForkFrom))
		}
	}
	return out.String()
}

func (e *hireEnv) entry(id string) *config.BotCfg {
	e.t.Helper()
	cfg, err := e.cfg.store.Get()
	if err != nil {
		e.t.Fatal(err)
	}
	for _, p := range cfg.Projects {
		for i := range p.Bots {
			if b := p.Bots[i]; b.ID != nil && *b.ID == id {
				return &b
			}
		}
	}
	return nil
}

func (e *hireEnv) dump(query string) string {
	e.t.Helper()
	rows, err := e.conn.Query(query)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out strings.Builder
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			e.t.Fatal(err)
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = string(b)
			}
		}
		fmt.Fprintln(&out, vals...)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out.String()
}

func (e *hireEnv) world() string {
	return e.configText() + e.dump("SELECT id, name, kind, role, track, model, effort, identity, managed_by, parent_bot_id, deleted_at FROM bots ORDER BY id") +
		e.dump("SELECT id, bot_id, state, native_session_id FROM runs ORDER BY id") + strings.Join(e.emits.kinds(), ",")
}

func (e *hireEnv) hire(p auth.Principal, body string) (map[string]any, error) {
	e.t.Helper()
	return e.call(p, postMember, http.MethodPost, membersURL, body)
}

func (e *hireEnv) adopt(p auth.Principal, id, body string) (map[string]any, error) {
	e.t.Helper()
	return e.call(p, postAdoptMember, http.MethodPost, "/api/bots/"+id+"/member", body)
}

func saying(err error) string {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return fmt.Sprint(err)
	}
	s := fmt.Sprintf("%d %s", lc.HTTPStatus(), lc.Message)
	if lc.Body != nil {
		s = fmt.Sprintf("%d %v", lc.HTTPStatus(), lc.Body["error"])
		for _, k := range []string{"reason", "fork_from", "name"} {
			if v, ok := lc.Body[k]; ok {
				s += fmt.Sprintf(" %v", v)
			}
		}
	}
	return s
}

func TestHiringIsRefusedInTheSameOrderAsRustAndChangesNothing(t *testing.T) {
	e := newHireEnv(t)
	e.kid("kid-boss", "kid-boss", "p1", "boss")
	e.exec("UPDATE bots SET role='manager' WHERE id='kid-boss'")
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,role,managed_by,deleted_at,created_at) VALUES ('old-boss','p1','old-boss','claude','t','manager','child','t',?)", db.Now())
	manager := asBot("boss")
	scope := "403 forbidden manager_role_scope"
	before := e.world()
	for _, c := range []struct {
		name, project, body, want string
		who                       auth.Principal
	}{
		{"missing project before the caller is looked at", "nope", `{"name":"w","kind":"claude"}`, "404 project", asBot("worker")},
		{"deleted project", "closed", `{"name":"w","kind":"claude"}`, "404 project", user},
		{"an executor", "p1", `{"name":"w","kind":"claude","role":"manager"}`, scope, asBot("worker")},
		{"a manager of another project", "p1", `{"name":"w","kind":"claude"}`, scope, asBot("p2-boss")},
		{"a child holding the manager role", "p1", `{"name":"w","kind":"claude"}`, scope, asBot("kid-boss")},
		{"a deleted manager", "p1", `{"name":"w","kind":"claude"}`, scope, asBot("old-boss")},
		{"an unknown bot", "p1", `{"name":"w","kind":"claude"}`, scope, asBot("ghost")},
		{"a service", "p1", `{"name":"w","kind":"claude"}`, scope, asService()},
		{"a child principal", "p1", `{"name":"w","kind":"claude"}`, scope, auth.Principal{Kind: auth.Child, BotID: "boss"}},
		{"nobody", "p1", `{"name":"w","kind":"claude"}`, scope, auth.Principal{Kind: auth.Unauthenticated}},
		{"the user outside an expert project", "flat", `{"name":"w","kind":"claude"}`, scope, user},
		{"the manager outside an expert project", "flat", `{"name":"w","kind":"claude"}`, scope, asBot("flat-boss")},
		{"another manager", "p1", `{"name":"w","role":"manager"}`, "400 role must be executor, advisor, specialist or scheduler", user},
		{"an unknown role", "p1", `{"name":"w","role":"owner","fork_from":"nope"}`, "400 role must be executor, advisor, specialist or scheduler", manager},
		{"a specialist without a track before its source", "p1", `{"name":"w","role":" specialist ","track":"  ","fork_from":"nope"}`, "400 track_required", manager},
		{"forking without a kind", "p1", `{"name":"w","fork_from":"codex-src"}`, "400 bad_request fork_target_not_codex codex-src", manager},
		{"forking an unknown source into claude", "p1", `{"name":"w","kind":"claude","fork_from":"nope"}`, "400 bad_request fork_source_not_found nope", manager},
		{"forking codex into claude", "p1", `{"name":"w","kind":"claude","fork_from":"codex-src"}`, "400 bad_request fork_target_not_codex codex-src", manager},
		{"forking claude into muse-claude", "p1", `{"name":"w","kind":"muse-claude","fork_from":"worker"}`, "400 bad_request fork_target_not_claude worker", manager},
		{"forking claude from another project", "p1", `{"name":"w","kind":"claude","fork_from":"p2-boss"}`, "400 bad_request fork_source_other_project p2-boss", manager},
		{"an executor forking claude", "p1", `{"name":"w","kind":"claude","fork_from":"worker"}`, scope, asBot("worker")},
		{"a claude source without a recorded transcript", "p1", `{"name":"w","kind":"claude","fork_from":"worker"}`, "409 conflict no_source_transcript", manager},
		{"a claude source that never ran", "p1", `{"name":"w","kind":"claude","fork_from":"boss"}`, "409 conflict fork_source_no_session boss", manager},
		{"an unknown source", "p1", `{"name":"w","kind":"codex","fork_from":"nope"}`, "400 bad_request fork_source_not_found nope", manager},
		{"a blank source", "p1", `{"name":"w","kind":"codex","fork_from":""}`, "400 bad_request fork_source_not_found ", manager},
		{"a deleted source", "p1", `{"name":"w","kind":"codex","fork_from":"codex-gone"}`, "400 bad_request fork_source_not_found codex-gone", manager},
		{"a source elsewhere before its kind", "p1", `{"name":"w","kind":"codex","fork_from":"p2-boss"}`, "400 bad_request fork_source_other_project p2-boss", user},
		{"a claude source", "p1", `{"name":"w","kind":"codex","fork_from":"worker"}`, "400 bad_request fork_source_not_codex worker", manager},
		{"a source that never ran", "p1", `{"name":"w","kind":"codex","fork_from":"codex-fresh"}`, "409 conflict fork_source_no_session codex-fresh", manager},
		{"no kind", "p1", `{"name":"w"}`, "400 kind is required", manager},
		{"a name in use", "p1", `{"name":"worker","kind":"claude"}`, "409 conflict bot name already in use worker", manager},
	} {
		_, err := e.call(c.who, postMember, http.MethodPost, "/api/projects/"+c.project+"/members", c.body)
		if got := saying(err); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if after := e.world(); after != before {
		t.Fatalf("a refused hire must not change anything:\n%s\nwas\n%s", after, before)
	}

	e.exec("UPDATE runs SET native_session_id=NULL WHERE id='r-src'")
	if _, err := e.hire(manager, `{"name":"w","kind":"codex","fork_from":"codex-src"}`); saying(err) != "409 conflict fork_source_no_session codex-src" {
		t.Fatalf("a run that never had a session cannot be forked: %v", err)
	}
}

func TestAForkSourceOnAnotherHostIsRefusedBeforeItsKind(t *testing.T) {
	e := newHireEnv(t)
	for source, kind := range map[string]string{"codex-src": "codex", "worker": "claude", "boss": "codex"} {
		err := validateForkSource(e.ctx, e.rt, &db.Project{ID: "p1", Host: "builder"}, source, kind)
		if got := saying(err); got != "400 bad_request fork_source_other_host "+source {
			t.Fatalf("got %q", got)
		}
	}
	if err := validateForkSource(e.ctx, e.rt, &db.Project{ID: "p1", Host: "local"}, "codex-src", "codex"); err != nil {
		t.Fatal(err)
	}
}

func TestAManagerHiresTopLevelMembersWithTheRoleItAskedFor(t *testing.T) {
	e := newHireEnv(t)
	for _, c := range []struct {
		who               auth.Principal
		body, role, track string
	}{
		{asBot("boss"), `{"name":"w1","kind":"claude","model":"  ","pool_entry":"retired"}`, "executor", ""},
		{asBot("boss"), `{"name":"w2","kind":"codex","model":"gpt-6.1-sol","effort":"high","role":" "}`, "executor", ""},
		{asBot("boss"), `{"name":"w3","kind":"claude","role":" specialist ","track":" infra "}`, "specialist", "infra"},
		{user, `{"name":"w4","kind":"claude","role":"scheduler"}`, "scheduler", ""},
		{asBot("boss"), `{"name":"w5","kind":"claude","role":"advisor"}`, "advisor", ""},
		{asBot("boss"), `{"name":"w6","kind":"codex","role":"advisor","track":"infra"}`, "advisor", ""},
	} {
		out, err := e.hire(c.who, c.body)
		if err != nil {
			t.Fatalf("%s: %v", c.body, err)
		}
		id, _ := out["bot_id"].(string)
		name := strings.Split(c.body, `"`)[3]
		if want := map[string]any{"bot_id": id, "name": name, "role": c.role}; id == "" || !reflect.DeepEqual(out, want) {
			t.Fatalf("got %v want %v", out, want)
		}
		b, err := botByID(e.ctx, e.store, id)
		if err != nil || b == nil {
			t.Fatal(b, err)
		}
		if b.ManagedBy != "user" || b.ParentBotID != nil || b.DeletedAt != nil || strOr(b.Role) != c.role || strOr(b.Track) != c.track || b.Autostart != 0 {
			t.Fatalf("a hired bot is a top-level member that nobody starts on its own: %+v", b)
		}
		entry := e.entry(id)
		if entry == nil || strOr(entry.Role) != c.role || strOr(entry.Track) != c.track || entry.ForkFrom != nil || !entry.ManagerUse {
			t.Fatalf("config.toml is where the role lives: %+v", entry)
		}
		if name == "w1" && (b.Model != nil || b.Effort != nil) || name == "w2" && (strOr(b.Model) != "gpt-6.1-sol" || strOr(b.Effort) != "high") {
			t.Fatalf("the settings given to the hire must be the ones stored: %+v", b)
		}
	}
}

func TestAForkedHireKeepsItsSourceAndInheritsOnlyWhatItWasNotGiven(t *testing.T) {
	e := newHireEnv(t)
	for body, want := range map[string][3]string{
		`{"name":"f1","kind":"codex","fork_from":"codex-src"}`:                                          {"gpt-6.1-terra", "medium", "co0"},
		`{"name":"f2","kind":"codex","fork_from":"codex-src","model":" ","effort":" high "}`:            {"gpt-6.1-terra", "high", "co0"},
		`{"name":"f3","kind":"codex","fork_from":"codex-src","model":" gpt-6.1-sol ","identity":"co1"}`: {"gpt-6.1-sol", "medium", "co1"},
	} {
		e.create.identities["co1"] = "codex"
		out, err := e.hire(asBot("boss"), body)
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		id := out["bot_id"].(string)
		b, err := botByID(e.ctx, e.store, id)
		if err != nil || b == nil {
			t.Fatal(b, err)
		}
		if got := [3]string{strOr(b.Model), strOr(b.Effort), strOr(b.Identity)}; got != want {
			t.Fatalf("%s: got %v want %v", body, got, want)
		}
		if entry := e.entry(id); strOr(entry.ForkFrom) != "codex-src" || strOr(entry.Role) != "executor" {
			t.Fatalf("the first start reads fork_from out of config.toml: %+v", entry)
		}
	}
}

func TestForkKindsForHire(t *testing.T) {
	for _, c := range [][3]string{
		{"codex", "codex", ""}, {"claude", "claude", ""},
		{"claude", "codex", "fork_source_not_codex"}, {"codex", "claude", "fork_target_not_codex"}, {"codex", "", "fork_target_not_codex"},
		{"muse-claude", "claude", "fork_source_not_claude"}, {"claude", "muse-claude", "fork_target_not_claude"},
		{"agy", "agy", "fork_kind_unsupported"}, {"muse", "muse", "fork_kind_unsupported"}, {"grok", "grok", "fork_kind_unsupported"},
		{"muse-claude", "muse-claude", "fork_kind_unsupported"},
	} {
		if got := forkKindRefusal(c[0], c[1]); got != c[2] {
			t.Errorf("%s into %s: got %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestAManagerForksAClaudeMemberThatIsMidTurn(t *testing.T) {
	e := newHireEnv(t)
	transcript := filepath.Join(t.TempDir(), "sid-worker.jsonl")
	body := `{"name":"w-fork","kind":"claude","fork_from":"worker"}`
	hire := func(want string) {
		t.Helper()
		before := e.world()
		if _, err := e.hire(asBot("boss"), body); saying(err) != want {
			t.Fatalf("got %q, want %q", saying(err), want)
		}
		if after := e.world(); after != before {
			t.Fatalf("a refused fork must not change anything:\n%s\nwas\n%s", after, before)
		}
	}
	e.exec("UPDATE runs SET transcript_path=?, state='running', agent_status='working', ended_at=NULL WHERE id='r-worker'", transcript)
	e.rt.RefuseHandedOff = nil
	hire("503 unavailable not_wired")
	e.rt.RefuseHandedOff = func(context.Context, string) error { return nil }
	hire("409 conflict transcript_missing")
	if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.rt.RefuseHandedOff = func(_ context.Context, id string) error {
		return conflict("handed_off", map[string]any{"bot_id": id})
	}
	hire("409 conflict handed_off")
	e.rt.RefuseHandedOff = func(context.Context, string) error { return nil }
	e.exec("UPDATE bots SET managed_by='child' WHERE id='worker'")
	hire("409 conflict fork_child")
	e.exec("UPDATE bots SET managed_by='user', herdr_session='default' WHERE id='worker'")
	hire("409 conflict default_session")
	e.create.identities["cc0"], e.create.identities["cc1"] = "claude", "claude"

	for want, b := range map[string]string{"cc0": body, "cc1": `{"name":"w-fork2","kind":"claude","fork_from":"worker","identity":"cc1"}`} {
		e.exec("UPDATE bots SET herdr_session=NULL, persona='secret persona', args_json='[\"--add-dir\",\"/x\"]', env_json='{\"K\":\"V\"}', model='claude-opus-5-6', identity='cc0' WHERE id='worker'")
		out, err := e.hire(asBot("boss"), b)
		if err != nil {
			t.Fatal(err)
		}
		id := out["bot_id"].(string)
		made, err := botByID(e.ctx, e.store, id)
		if err != nil || made == nil {
			t.Fatal(made, err)
		}
		if strOr(made.Role) != "executor" || strOr(made.Model) != "claude-opus-5-6" || strOr(made.Identity) != want {
			t.Fatalf("%+v", made)
		}
		if strOr(made.Persona) != "" || strings.Contains(made.ArgsJSON, "/x") || strings.Contains(made.EnvJSON, "V") {
			t.Fatalf("persona, args and env stay with the source: %+v", made)
		}
		if entry := e.entry(id); strOr(entry.ForkFrom) != "worker" {
			t.Fatalf("%+v", entry)
		}
	}
	if got := e.dump("SELECT state, agent_status, native_session_id FROM runs WHERE id='r-worker'"); got != "running working sid-worker\n" {
		t.Fatalf("the source must be left alone: %q", got)
	}
}

func TestAHireIsOneConfigWriteThatLandsWhole(t *testing.T) {
	e := newHireEnv(t)
	e.cfg.fail["patch"] = errors.New("a second write must not be needed")
	e.cfg.fail["fork"] = errors.New("a third write must not be needed")
	out, err := e.hire(asBot("boss"), `{"name":"whole","kind":"codex","role":"specialist","track":" db ","fork_from":"codex-src"}`)
	if err != nil {
		t.Fatal(err)
	}
	id := out["bot_id"].(string)
	if entry := e.entry(id); entry == nil || strOr(entry.Role) != "specialist" || strOr(entry.Track) != "db" || strOr(entry.ForkFrom) != "codex-src" {
		t.Fatalf("role, track and fork_from go in with the bot: %+v", entry)
	}
	if got := e.dump("SELECT role, track FROM bots WHERE id='" + id + "'"); got != "specialist db\n" {
		t.Fatalf("row %q", got)
	}
	out, err = e.hire(asBot("boss"), `{"name":"plain","kind":"codex","role":"executor","track":"ignored"}`)
	if err != nil {
		t.Fatal(err)
	}
	if entry := e.entry(out["bot_id"].(string)); entry == nil || strOr(entry.Role) != "executor" || entry.Track != nil {
		t.Fatalf("only a specialist keeps a track: %+v", entry)
	}
	e.cfg.fail = map[string]error{"create": errors.New("disk is gone")}
	before := e.world()
	if _, err := e.hire(asBot("boss"), `{"name":"none","kind":"codex","role":"specialist","track":"db"}`); err == nil {
		t.Fatal("a failed create must fail the hire")
	}
	if after := e.world(); after != before {
		t.Fatalf("a failed hire leaves nothing half-made:\n%s\nwas\n%s", after, before)
	}
}

func TestAChildIsRefusedAsAMemberInTheSameOrderAsRustAndChangesNothing(t *testing.T) {
	e := newHireEnv(t)
	e.kid("kid", "kid", "p1", "boss")
	var unique string
	if err := e.conn.QueryRow("SELECT name FROM sqlite_master WHERE type='index' AND tbl_name='bots' AND sql LIKE '%UNIQUE%name%'").Scan(&unique); err != nil {
		t.Fatal(err)
	}
	e.ddl("DROP INDEX " + unique)
	e.kid("kid-twin", "worker", "p1", "boss")
	e.kid("kid-odd", "odd: name", "p1", "boss")
	e.kid("kid-flat", "kid", "flat", "flat-boss")
	e.kid("kid-closed", "kid", "closed", "closed-boss")
	e.kid("kid-gone", "kid-gone", "p1", "boss")
	e.exec("UPDATE bots SET deleted_at='t' WHERE id='kid-gone'")
	scope, roleRule := "403 forbidden manager_role_scope", "400 "+adoptRoleMessage
	before := e.world()
	for _, c := range []struct {
		name, id, body, want string
		who                  auth.Principal
	}{
		{"missing bot", "nope", `{}`, "404 bot", asBot("worker")},
		{"deleted bot", "kid-gone", `{}`, "404 bot", user},
		{"deleted project", "kid-closed", `{}`, "404 project", user},
		{"a member already", "worker", `{"role":"manager"}`, "409 conflict not_expert_child", asBot("worker")},
		{"a child outside an expert project", "kid-flat", `{}`, "409 conflict not_expert_child", user},
		{"the user naming a manager", "kid", `{"role":"manager"}`, roleRule, user},
		{"the user naming a scheduler", "kid", `{"role":"scheduler"}`, roleRule, user},
		{"a padded role", "kid", `{"role":" executor "}`, roleRule, user},
		{"an executor", "kid", `{}`, scope, asBot("worker")},
		{"a manager of another project", "kid", `{}`, scope, asBot("p2-boss")},
		{"the child itself", "kid", `{}`, scope, asBot("kid")},
		{"the manager naming a manager", "kid", `{"role":"manager"}`, scope, asBot("boss")},
		{"a service", "kid", `{}`, "403 forbidden user_only", asService()},
		{"a child principal", "kid", `{}`, "403 forbidden user_only", auth.Principal{Kind: auth.Child, BotID: "boss"}},
		{"a specialist without a track before the name", "kid-odd", `{"role":"specialist","track":" "}`, "400 track_required", user},
		{"a name config.toml cannot hold", "kid-odd", `{}`, "400 bot name: " + config.BotNameRule, user},
		{"a name a member has", "kid-twin", `{}`, "409 conflict a member with this name already exists in the project worker", asBot("boss")},
	} {
		_, err := e.adopt(c.who, c.id, c.body)
		if got := saying(err); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if after := e.world(); after != before {
		t.Fatalf("a refused member must not change anything:\n%s\nwas\n%s", after, before)
	}
}

func (e *hireEnv) richKid() {
	e.kid("kid", "astra", "p1", "boss")
	e.kid("namesake", "astra", "p2", "p2-boss")
	e.exec(`UPDATE bots SET model='claude-opus-5-5', effort='low', fast=1, persona='be brief', args_json='["--x","y"]', auto_approve=0, identity='cc1', env_json='{"A":"1"}', autostart=1 WHERE id='kid'`)
	e.exec(endedRun, "z-older", "kid", "sid-old", "2026-10-01T00:00:00Z")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, started_at) VALUES ('a-newer','kid','running','idle','sid-live','2026-09-01T00:00:00Z')")
}

func TestAChildBecomesAMemberInPlaceWithItsOwnSettings(t *testing.T) {
	e := newHireEnv(t)
	e.richKid()
	out, err := e.adopt(asBot("boss"), "kid", `{"role":"advisor","effort":"high","session_id":" sess-keep ","track":"ignored"}`)
	if err != nil || !reflect.DeepEqual(out, map[string]any{"bot_id": "kid", "member": true, "needs_restart": true}) {
		t.Fatalf("%v %v", out, err)
	}
	if got := e.dump("SELECT id, name, managed_by, parent_bot_id IS NULL, role, track IS NULL, effort, deleted_at IS NULL FROM bots WHERE id='kid'"); got != "kid astra user 1 advisor 1 high 1\n" {
		t.Fatalf("row %q", got)
	}
	if got := e.dump("SELECT id, state, native_session_id FROM runs WHERE bot_id='kid' ORDER BY rowid"); got != "z-older stopped sid-old\na-newer running sess-keep\n" {
		t.Fatalf("only the latest run takes the session, and its pane keeps running: %q", got)
	}
	id, role, model, effort, persona, identity := "kid", "advisor", "claude-opus-5-5", "high", "be brief", "cc1"
	want := config.BotCfg{ID: &id, Name: "astra", Kind: "claude", Role: &role, ManagerUse: true, Model: &model, Effort: &effort, Fast: true, Persona: &persona,
		Args: []string{"--x", "y"}, InjectHooks: true, Identity: &identity, Env: map[string]string{"A": "1"}}
	if got := e.entry("kid"); got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("config.toml entry\n got %+v\nwant %+v", got, want)
	}
	if got := e.emits.kinds(); !reflect.DeepEqual(got, []string{"bot_changed"}) {
		t.Fatalf("emitted %v", got)
	}
	if _, err := e.adopt(user, "kid", `{}`); saying(err) != "409 conflict not_expert_child" {
		t.Fatalf("already a member: %v", err)
	}
	if err := e.cfg.svc.UpdateAndProject(e.ctx, func(c *config.Config) error { c.Projects[0].Label = "renamed"; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := e.dump("SELECT managed_by, deleted_at IS NULL FROM bots WHERE id='kid'"); got != "user 1\n" {
		t.Fatalf("the next config write must not retire the new member: %q", got)
	}
}

func TestASpecialistMemberIsStoredWithItsTrack(t *testing.T) {
	e := newHireEnv(t)
	e.kid("kid", "kid", "p1", "boss")
	if _, err := e.adopt(user, "kid", `{"role":"specialist","track":" infra "}`); err != nil {
		t.Fatal(err)
	}
	if got := e.dump("SELECT managed_by, role, track FROM bots WHERE id='kid'"); got != "user specialist infra\n" {
		t.Fatalf("%q", got)
	}
	if entry := e.entry("kid"); strOr(entry.Role) != "specialist" || strOr(entry.Track) != "infra" {
		t.Fatalf("%+v", entry)
	}
}

func TestWithoutASessionTheRunsOfANewMemberStayAsTheyWere(t *testing.T) {
	for _, body := range []string{`{}`, `{"session_id":null}`, `{"session_id":"  "}`, `{"role":"  "}`} {
		e := newHireEnv(t)
		e.richKid()
		e.ddl("CREATE TRIGGER runs_are_left_alone BEFORE UPDATE ON runs BEGIN SELECT RAISE(ABORT,'runs touched'); END")
		if _, err := e.adopt(user, "kid", body); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if got := e.dump("SELECT managed_by, role IS NULL, effort FROM bots WHERE id='kid'"); got != "user 1 low\n" {
			t.Fatalf("%s: %q", body, got)
		}
	}
}

func TestAMemberWhoseRowsCannotBeWrittenIsTakenBackOutOfTheConfig(t *testing.T) {
	for name, trigger := range map[string]string{
		"detaching fails":          "CREATE TRIGGER boom BEFORE UPDATE OF managed_by ON bots BEGIN SELECT RAISE(ABORT,'no detach'); END",
		"moving the session fails": "CREATE TRIGGER boom BEFORE UPDATE OF native_session_id ON runs BEGIN SELECT RAISE(ABORT,'no session'); END",
	} {
		for _, gone := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, caller gone %v", name, gone), func(t *testing.T) {
				e := newHireEnv(t)
				e.richKid()
				before := e.configText()
				ctx, cancel := context.WithCancel(e.ctx)
				defer cancel()
				if gone {
					e.cfg.after["add"] = cancel
				}
				e.ddl(trigger)
				_, err := e.callCtx(ctx, user, postAdoptMember, http.MethodPost, "/api/bots/kid/member", `{"role":"advisor","session_id":"sess-keep"}`)
				if !strings.HasPrefix(saying(err), "502 ") || !strings.Contains(saying(err), "no ") {
					t.Fatalf("the caller must hear about it: %v", err)
				}
				if got := e.configText(); got != before {
					t.Fatalf("the entry must be gone again:\n%s\nwas\n%s", got, before)
				}
				if got := e.dump("SELECT managed_by, parent_bot_id, deleted_at IS NULL FROM bots WHERE id='kid'"); got != "child boss 1\n" {
					t.Fatalf("the child must still be the child it was, not deleted: %q", got)
				}
				if got := e.dump("SELECT native_session_id FROM runs WHERE id='a-newer'"); got != "sid-live\n" {
					t.Fatalf("session %q", got)
				}
				if got := e.emits.kinds(); len(got) != 0 {
					t.Fatalf("nothing changed, nothing to announce: %v", got)
				}
				e.ddl("DROP TRIGGER boom")
				if _, err := e.adopt(user, "kid", `{"role":"advisor"}`); err != nil {
					t.Fatalf("a retry must work: %v", err)
				}
			})
		}
	}
}

func TestAMemberIsFinishedEvenWhenTheCallerLeavesAfterTheConfigWrite(t *testing.T) {
	e := newHireEnv(t)
	e.richKid()
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	e.cfg.after["add"] = cancel
	out, err := e.callCtx(ctx, user, postAdoptMember, http.MethodPost, "/api/bots/kid/member", `{"session_id":"sess-keep"}`)
	if err != nil || out["member"] != true {
		t.Fatalf("%v %v", out, err)
	}
	if got := e.dump("SELECT b.managed_by, b.parent_bot_id IS NULL, r.native_session_id FROM bots b JOIN runs r ON r.id='a-newer' WHERE b.id='kid'"); got != "user 1 sess-keep\n" {
		t.Fatalf("a half-made member is neither child nor member: %q", got)
	}
	if e.entry("kid") == nil || len(e.emits.kinds()) != 1 {
		t.Fatalf("%v %v", e.entry("kid"), e.emits.kinds())
	}
}

func TestAConfigThatRefusesTheNewMemberLeavesTheChildAlone(t *testing.T) {
	for want, err := range map[string]error{
		"config.toml changed on disk while it was being updated; nothing was written, retry the change": fmt.Errorf("write: %w", config.ErrConfigChangedOnDisk),
		"project not in config": nil,
	} {
		e := newHireEnv(t)
		e.richKid()
		e.cfg.fail["add"] = err
		if err == nil {
			e.exec("INSERT INTO projects (id,path,label,host,mode,created_at) VALUES ('loose','/tmp/loose','loose','local','expert','t')")
			e.exec("UPDATE bots SET project_id='loose' WHERE id='kid'")
		}
		_, got := e.adopt(user, "kid", `{}`)
		lc := wantLc(t, got, ports.LcConflict, "member_config_failed")
		if lc.Body["message"] != want {
			t.Fatalf("message %q want %q", lc.Body["message"], want)
		}
		if row := e.dump("SELECT managed_by, parent_bot_id, deleted_at IS NULL FROM bots WHERE id='kid'"); row != "child boss 1\n" {
			t.Fatalf("%q", row)
		}
	}
}

func TestMemberRoutesLetTheManagerInAndKeepTheOthersOut(t *testing.T) {
	e := newHireEnv(t)
	e.kid("kid", "kid", "p1", "boss")
	for _, id := range []string{"boss", "worker", "p2-boss"} {
		e.exec("UPDATE bots SET hook_token=? WHERE id=?", "tok-"+id, id)
	}
	unhandled := depstest.Live(t, deps.Deps{DB: e.conn, DataDir: e.live, UIToken: auth.Fixed(coreUIToken)})
	runtime.Store(e.rt)
	t.Cleanup(reset)
	hire, adopt := `{"name":"w1","kind":"claude"}`, `{"role":"executor"}`
	for _, c := range []struct {
		name, path, body string
		h                http.Header
		status           int
		part             string
	}{
		{"no credentials", membersURL, hire, nil, 401, ""},
		{"a wrong token", membersURL, hire, botHeaders("boss", "tok-worker"), 401, ""},
		{"an executor hiring", membersURL, hire, botHeaders("worker", "tok-worker"), 403, "manager_role_scope"},
		{"a foreign manager hiring", membersURL, hire, botHeaders("p2-boss", "tok-p2-boss"), 403, ""},
		{"a foreign manager adopting", "/api/bots/kid/member", adopt, botHeaders("p2-boss", "tok-p2-boss"), 403, ""},
		{"an executor adopting", "/api/bots/kid/member", adopt, botHeaders("worker", "tok-worker"), 403, ""},
		{"the manager hiring", membersURL, hire, botHeaders("boss", "tok-boss"), 200, `"role":"executor"`},
		{"the manager hiring an advisor", membersURL, `{"name":"w2","kind":"claude","role":"advisor"}`, botHeaders("boss", "tok-boss"), 200, `"role":"advisor"`},
		{"the manager adopting", "/api/bots/kid/member", adopt, botHeaders("boss", "tok-boss"), 200, `"member":true`},
	} {
		w := send(http.MethodPost, c.path, c.body, c.h)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.part) {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
	if got := e.dump("SELECT managed_by, role FROM bots WHERE project_id='p1' AND name='w2'"); got != "user advisor\n" {
		t.Fatalf("a manager-hired advisor keeps its role and stays user-managed: %q", got)
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("requests that reached no Go handler: %v", seen)
	}
}

func TestMemberSQLIsTheRustTextVerbatim(t *testing.T) {
	for name, drifted := range map[string]bool{
		"latest_native_session": latestNativeSessionSQL != "SELECT native_session_id FROM runs\n          WHERE bot_id = ? AND native_session_id IS NOT NULL\n          ORDER BY (transcript_path IS NULL), started_at DESC, rowid DESC LIMIT 1",
		"detach_child":          detachChildSQL != "UPDATE bots SET managed_by='user', parent_bot_id=NULL WHERE id=?",
		"adopt_session":         adoptSessionSQL != "UPDATE runs SET native_session_id=? WHERE id=(SELECT id FROM runs WHERE bot_id=? ORDER BY rowid DESC LIMIT 1)",
		"adopt_role_message":    adoptRoleMessage != "role must be executor, advisor, specialist or empty",
	} {
		if drifted {
			t.Errorf("%s drifted", name)
		}
	}
}

func TestAnAdoptedSessionMustBeAPlainIDAndNotAnotherBots(t *testing.T) {
	e := newHireEnv(t)
	e.richKid()
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, started_at) VALUES ('n-other','namesake','stopped','idle','sid-namesake','2026-09-01T00:00:00Z')")
	before := e.world()
	plain := "400 `session_id` must be a plain session id for this bot's kind"
	for _, c := range []struct {
		name, body, want string
	}{
		{"an option", `{"session_id":"--dangerously-skip-permissions"}`, plain},
		{"a dot path", `{"session_id":".."}`, plain},
		{"a space", `{"session_id":"sid one"}`, plain},
		{"another bot's session", `{"session_id":"sid-namesake"}`, "409 conflict session_owned_by_other_bot"},
	} {
		_, err := e.adopt(user, "kid", c.body)
		if got := saying(err); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if after := e.world(); after != before {
		t.Fatalf("a refused adopt must not change anything:\n%s\nwas\n%s", after, before)
	}
}

func TestAnAdoptedSessionOfTheChildItselfIsAccepted(t *testing.T) {
	e := newHireEnv(t)
	e.richKid()
	if _, err := e.adopt(user, "kid", `{"session_id":"sid-old"}`); err != nil {
		t.Fatal(err)
	}
	if got := e.dump("SELECT state, native_session_id FROM runs WHERE id='a-newer'"); got != "running sid-old\n" {
		t.Fatalf("%q", got)
	}
}
