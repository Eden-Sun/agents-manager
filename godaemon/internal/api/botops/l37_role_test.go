package botops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/stateview"
	supstore "github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type botopsOwned struct{}

func (botopsOwned) LoadOwned(context.Context) (projection.Owned, error) {
	return projection.NothingOwned{}, nil
}

func (botopsOwned) OpsAlert(context.Context, string, string, string) {}

func openBotopsConfig(t *testing.T, text string) (*config.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := config.OpenShadowStore(t.Context(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	return store, path
}

func botopsConfigBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func botopsRequest(t *testing.T, ctx context.Context, method, id, suffix, body string, principal auth.Principal) request {
	t.Helper()
	r := httptest.NewRequestWithContext(ctx, method, "/api/bots/"+id+"/"+suffix, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("id", id)
	return request{Request: r, id: id, principal: principal}
}

func botopsResponse(t *testing.T, q request, rt *Runtime, h handler) (int, map[string]any) {
	t.Helper()
	out, err := h(q.Context(), rt, q)
	r := httptest.NewRecorder()
	apicore.WriteResult(r, out, err)
	var payload map[string]any
	if err := json.Unmarshal(r.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid response %d %q: %v", r.Code, r.Body.Bytes(), err)
	}
	return r.Code, payload
}

type roleProjection struct {
	apicore.ConfigWriter
	service *projection.Service
	calls   int
}

func (p *roleProjection) PatchBot(ctx context.Context, id string, patch apicore.BotPatch) error {
	p.calls++
	return p.service.UpdateAndProject(ctx, func(cfg *config.Config) error {
		project := projectEntry(cfg, "p1")
		if project == nil || botIndex(project, id) < 0 {
			return apicore.ErrNoBot
		}
		bot := &project.Bots[botIndex(project, id)]
		if patch.Role != nil {
			bot.Role = *patch.Role
		}
		if patch.Track != nil {
			bot.Track = *patch.Track
		}
		return nil
	})
}

type roleUnusedPorts struct {
	apicore.Prompter
	apicore.StartingPrompter
	apicore.DraftSubmitter
	apicore.QueuedSender
	apicore.Withdrawer
	apicore.Abandoner
	apicore.AgentsReader
	apicore.Typist
	apicore.DraftReader
	apicore.Rechecker
	apicore.Stopper
	apicore.HookInbox
	apicore.HookSink
	apicore.BotCreation
	apicore.BotPatching
}

func (roleUnusedPorts) LaunchRev(db.Bot) string { return "baseline" }

func (roleUnusedPorts) StampLaunchRevIfMissing(context.Context, db.Run, db.Bot) error {
	return nil
}

func (roleUnusedPorts) LaunchRevStale(db.Bot, db.Run) bool { return true }

type roleStateSources struct{ stateview.Sources }

func (roleStateSources) Config(context.Context) (stateview.Config, error) {
	return stateview.Config{}, nil
}
func (roleStateSources) StaleHosts() map[string]bool                              { return nil }
func (roleStateSources) LocalShimStale(string, bool) bool                         { return false }
func (roleStateSources) PolicyRevNow(db.Bot, map[string]any, bool) (string, bool) { return "", false }
func (roleStateSources) LaunchStale(db.Bot, db.Run) bool                          { return false }
func (roleStateSources) Deferred(string) bool                                     { return false }
func (roleStateSources) Turbo(context.Context, db.Bot, *db.Run) (any, any)        { return nil, nil }
func (roleStateSources) ClusterNames(projectID string, bots []db.Bot, runs map[string]db.Run) map[string]string {
	return expertcluster.NamesByBot(expertcluster.ClustersOf(bots, runs, projectID))
}

type roleWorld struct {
	*rotateWorld
	config *config.Store
	path   string
	writer *roleProjection
	core   apicore.Runtime
}

func newRoleWorld(t *testing.T) *roleWorld {
	t.Helper()
	w := newRotateWorld(t, false)
	project := t.TempDir()
	w.exec("UPDATE projects SET mode='expert', path=? WHERE id='p1'", project)
	w.exec(`INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,role) VALUES
		('mgr','p1','manager','claude','fixture-manager','t','manager'),
		('agm','p1','patrol','claude','fixture-patrol','t',NULL)`)
	if _, err := supstore.GetOrInit(t.Context(), w.store); err != nil {
		t.Fatal(err)
	}
	if err := supstore.SetRoleEnv(t.Context(), w.store, supstore.RolePatrol, "agm", "p1", project); err != nil {
		t.Fatal(err)
	}
	cfg, path := openBotopsConfig(t, fmt.Sprintf(`[[projects]]
id = 'p1'
path = %q
label = 'p1'
mode = 'expert'
[[projects.bots]]
id = 'b1'
name = 'rot'
kind = 'claude'
[[projects.bots]]
id = 'mgr'
name = 'manager'
kind = 'claude'
role = 'manager'
[[projects.bots]]
id = 'agm'
name = 'patrol'
kind = 'claude'
`, project))
	writer := &roleProjection{service: &projection.Service{Config: cfg, Store: w.store, Owned: botopsOwned{}}}
	unused := roleUnusedPorts{}
	return &roleWorld{rotateWorld: w, config: cfg, path: path, writer: writer, core: apicore.Runtime{
		Store: w.store, Emit: w.rt.Emit, Config: writer, Tasks: &portstest.FakeBgTasks{},
		Views: stateview.Views{Builder: stateview.Builder{Store: w.store, Sources: roleStateSources{}}},
		BotsRuntime: apicore.BotsRuntime{Prompt: unused, Starting: unused, Drafts: unused, Queued: unused,
			Withdraw: unused, Abandon: unused, Agents: unused, Typist: unused, Draft: unused, Recheck: unused},
		LifeRuntime: apicore.LifeRuntime{Stop: unused, Inbox: unused, Hooks: unused, Patching: unused, Creation: unused},
	}}
}

func (w *roleWorld) install() {
	w.t.Helper()
	if err := apicore.Configure(w.core); err != nil {
		w.t.Fatal(err)
	}
}

func (w *roleWorld) roles(id string) string {
	w.t.Helper()
	return w.scalar("SELECT COALESCE(role,'')||'/'||COALESCE(track,'') FROM bots WHERE id=?", id)
}

func TestPutRoleEnforcesEachPrincipalsScopeWithoutChangingDeniedTargets(t *testing.T) {
	bot := func(id string) auth.Principal { return auth.Principal{Kind: auth.Bot, BotID: id} }
	user := auth.Principal{Kind: auth.User}
	child := auth.Principal{Kind: auth.Child, ChildID: "child", ParentBotID: "mgr"}
	for _, tc := range []struct {
		name         string
		principal    auth.Principal
		body         string
		code         int
		key, value   string
		roleAndTrack string
	}{
		{"bot", bot("b1"), `{"role":"executor"}`, 403, "reason", "manager_role_scope", ""},
		{"child", child, `{"role":"executor"}`, 403, "reason", "user_only", ""},
		{"agm_role", bot("agm"), `{"role":"executor"}`, 403, "reason", "manager_role_scope", ""},
		{"manager_track_alone", bot("mgr"), `{"track":"infra"}`, 403, "reason", "user_only", ""},
		{"manager_without_track", bot("mgr"), `{"role":"specialist"}`, 400, "error", "track_required", ""},
		{"manager_cannot_appoint_manager", bot("mgr"), `{"role":"manager"}`, 403, "reason", "manager_role_scope", ""},
		{"manager_specialist", bot("mgr"), `{"role":"specialist","track":" infra "}`, 200, "reason", "", "specialist/infra"},
		{"user_specialist_without_track", user, `{"role":"specialist"}`, 400, "error", "track_required", ""},
		{"user_specialist", user, `{"role":"specialist","track":" infra "}`, 200, "reason", "", "specialist/infra"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRoleWorld(t)
			w.install()
			before := botopsConfigBytes(t, w.path)
			st, body := botopsResponse(t, botopsRequest(t, t.Context(), http.MethodPut, "b1", "role", tc.body, tc.principal), w.rt, putRole)
			if st != tc.code || (tc.value != "" && body[tc.key] != tc.value) || (tc.value == "" && body[tc.key] != nil) {
				t.Errorf("status=%d response=%v; want %d with %s=%q", st, body, tc.code, tc.key, tc.value)
			}
			if tc.code != http.StatusOK {
				if w.writer.calls != 0 || len(w.emits) != 0 || w.roles("b1") != "/" || !bytes.Equal(botopsConfigBytes(t, w.path), before) {
					t.Fatal("denied update changed the role, track, configuration or events")
				}
				return
			}
			cfg, err := w.config.Get()
			if err != nil {
				t.Fatal(err)
			}
			p := projectEntry(&cfg, "p1")
			entry := p.Bots[botIndex(p, "b1")]
			if w.writer.calls != 1 || w.roles("b1") != tc.roleAndTrack || entry.Role == nil || entry.Track == nil ||
				*entry.Role+"/"+*entry.Track != tc.roleAndTrack || bytes.Equal(botopsConfigBytes(t, w.path), before) {
				t.Fatalf("role update not projected: calls=%d DB=%q cfg=%+v", w.writer.calls, w.roles("b1"), entry)
			}
		})
	}
}

func TestPutRoleForwardsTheWholeRequestWhenAnyPatchDependencyIsMissing(t *testing.T) {
	for _, missing := range []string{"Config", "Patching", "Creation"} {
		t.Run(missing, func(t *testing.T) {
			w := newRoleWorld(t)
			switch missing {
			case "Config":
				w.core.Config = nil
			case "Patching":
				w.core.Patching = nil
			case "Creation":
				w.core.Creation = nil
			}
			w.install()
			const data = `{"role":"specialist","track":"infra"}`
			q := botopsRequest(t, t.Context(), http.MethodPut, "b1", "role", data, auth.Principal{Kind: auth.User})
			q.Header.Set("X-Probe", "unchanged")
			calls, local := 0, 0
			deps.Configure(deps.Deps{Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				got, err := io.ReadAll(r.Body)
				if err != nil || string(got) != data || r.Method != http.MethodPut || r.URL.Path != "/api/bots/b1/role" || r.Header.Get("X-Probe") != "unchanged" {
					t.Errorf("upstream request: %s %s body=%q err=%v", r.Method, r.URL, got, err)
				}
				w.WriteHeader(http.StatusAccepted)
			})})
			t.Cleanup(deps.Reset)
			current.Store(w.rt)
			t.Cleanup(Reset)
			r := httptest.NewRecorder()
			wired((*Runtime).roleGate, func(http.ResponseWriter, *http.Request, *Runtime) { local++ }).ServeHTTP(r, q.Request)
			if r.Code != http.StatusAccepted || calls != 1 || local != 0 || w.writer.calls != 0 {
				t.Fatalf("status=%d upstream=%d local=%d writes=%d", r.Code, calls, local, w.writer.calls)
			}
		})
	}
}

func TestPutRoleRollsBackTheConfigBytesWhenTheProjectionTransactionFails(t *testing.T) {
	w := newRoleWorld(t)
	w.install()
	before := botopsConfigBytes(t, w.path)
	w.exec(`CREATE TRIGGER fail_role_projection BEFORE UPDATE OF role ON bots
		WHEN NEW.id='b1' AND NEW.role='executor'
		BEGIN SELECT RAISE(ABORT, 'injected projection failure'); END`)
	q := botopsRequest(t, t.Context(), http.MethodPut, "b1", "role", `{"role":"executor"}`, auth.Principal{Kind: auth.User})
	st, body := botopsResponse(t, q, w.rt, putRole)
	if st != http.StatusBadGateway || body["error"] != "upstream" || w.writer.calls != 1 || len(w.emits) != 0 ||
		w.roles("b1") != "/" || !bytes.Equal(botopsConfigBytes(t, w.path), before) {
		t.Fatalf("status=%d body=%v writes=%d emits=%v role/track=%s config unchanged=%v", st, body, w.writer.calls, w.emits,
			w.roles("b1"), bytes.Equal(botopsConfigBytes(t, w.path), before))
	}
}

func TestPutRoleLimitsManagersToOthersInTheirOwnExpertProject(t *testing.T) {
	for _, tc := range []struct {
		name, target, prepare string
	}{
		{"self", "mgr", ""},
		{"other_project", "b1", `INSERT INTO projects (id,path,label,mode,created_at) VALUES ('p2','/p2','p2','expert','t');
UPDATE bots SET project_id='p2' WHERE id='b1';`},
		{"parent_child_project", "b1", "UPDATE projects SET mode='parent_child' WHERE id='p1'"},
		{"another_managers_child", "b1", "UPDATE bots SET managed_by='child', parent_bot_id='agm' WHERE id='b1'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRoleWorld(t)
			if tc.prepare != "" {
				w.exec(tc.prepare)
			}
			w.install()
			before, role := botopsConfigBytes(t, w.path), w.roles(tc.target)
			q := botopsRequest(t, t.Context(), http.MethodPut, tc.target, "role", `{"role":"advisor"}`, auth.Principal{Kind: auth.Bot, BotID: "mgr"})
			st, body := botopsResponse(t, q, w.rt, putRole)
			if st != http.StatusForbidden || body["reason"] != "manager_role_scope" || w.writer.calls != 0 ||
				w.roles(tc.target) != role || len(w.emits) != 0 || !bytes.Equal(botopsConfigBytes(t, w.path), before) {
				t.Fatalf("status=%d response=%v writes=%d role=%s", st, body, w.writer.calls, w.roles(tc.target))
			}
		})
	}
}

func TestPutRoleAppliesAnExpertManagersOwnChildsRoleToItsLiveRun(t *testing.T) {
	w := newRoleWorld(t)
	w.exec(`INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,managed_by,parent_bot_id)
		VALUES ('child','p1','child','claude','fixture-child','t','child','mgr');
		INSERT INTO runs (id,bot_id,state,agent_status,pane_id,started_at)
		VALUES ('child-run','child','running','idle','fake-pane','t');`)
	w.install()
	before := botopsConfigBytes(t, w.path)
	q := botopsRequest(t, t.Context(), http.MethodPut, "child", "role", `{"role":"advisor"}`, auth.Principal{Kind: auth.Bot, BotID: "mgr"})
	st, body := botopsResponse(t, q, w.rt, putRole)
	policy := w.scalar("SELECT runtime_role_policy FROM runs WHERE id='child-run'")
	if st != http.StatusOK || body["applied_live"] != true || body["needs_restart"] != false || policy != "p1:local:expert:advisor" ||
		w.roles("child") != "advisor/" || w.writer.calls != 0 || !bytes.Equal(botopsConfigBytes(t, w.path), before) {
		t.Fatalf("status=%d response=%v role=%s policy=%q config writes=%d", st, body, w.roles("child"), policy, w.writer.calls)
	}
}

func TestPutRoleClearsTrackWhenLeavingSpecialistAndEmitsClusters(t *testing.T) {
	w := newRoleWorld(t)
	w.install()
	cfg, err := w.config.Get()
	if err != nil {
		t.Fatal(err)
	}
	exec := "executor"
	err = w.writer.service.UpdateAndProject(t.Context(), func(c *config.Config) error {
		p := projectEntry(c, "p1")
		p.Bots = append(p.Bots, config.BotCfg{ID: strPtr("b2"), Name: "rot-2", Kind: "claude", Role: &exec, ManagerUse: true, InjectHooks: true, AutoApprove: true})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg

	st, _ := botopsResponse(t, botopsRequest(t, t.Context(), http.MethodPut, "b1", "role", `{"role":"specialist","track":"infra"}`, auth.Principal{Kind: auth.Bot, BotID: "mgr"}), w.rt, putRole)
	if st != http.StatusOK || w.roles("b1") != "specialist/infra" {
		t.Fatalf("set specialist status=%d roles=%q", st, w.roles("b1"))
	}

	w.emits = nil
	st, _ = botopsResponse(t, botopsRequest(t, t.Context(), http.MethodPut, "b1", "role", `{"role":"executor"}`, auth.Principal{Kind: auth.Bot, BotID: "mgr"}), w.rt, putRole)
	if st != http.StatusOK || w.roles("b1") != "executor/" {
		t.Fatalf("to executor status=%d roles=%q", st, w.roles("b1"))
	}
	afterCfg, err := w.config.Get()
	if err != nil {
		t.Fatal(err)
	}
	b1Cfg := projectEntry(&afterCfg, "p1").Bots[botIndex(projectEntry(&afterCfg, "p1"), "b1")]
	if b1Cfg.Track != nil {
		t.Fatalf("config.toml still retains track %q", *b1Cfg.Track)
	}
	if len(w.emits) != 1 || w.emits[0].kind != "bot_changed" {
		t.Fatalf("emits = %+v", w.emits)
	}
	payload := w.emits[0].payload
	patch, _ := payload["patch"].(map[string]any)
	clusters, _ := payload["project_clusters"].(map[string]any)
	if patch["role"] != "executor" || patch["track"] != nil || patch["cluster"] != "claude" || clusters["b1"] != "claude" || clusters["b2"] != "claude" {
		t.Fatalf("payload = %+v", payload)
	}

	st, _ = botopsResponse(t, botopsRequest(t, t.Context(), http.MethodPut, "b1", "role", `{"role":"specialist","track":"ui"}`, auth.Principal{Kind: auth.User}), w.rt, putRole)
	if st != http.StatusOK || w.roles("b1") != "specialist/ui" {
		t.Fatalf("back to specialist status=%d roles=%q", st, w.roles("b1"))
	}
	st, _ = botopsResponse(t, botopsRequest(t, t.Context(), http.MethodPut, "b1", "role", `{"role":"advisor"}`, auth.Principal{Kind: auth.User}), w.rt, putRole)
	if st != http.StatusOK || w.roles("b1") != "advisor/" {
		t.Fatalf("to advisor status=%d roles=%q", st, w.roles("b1"))
	}
}

func strPtr(s string) *string { return &s }
