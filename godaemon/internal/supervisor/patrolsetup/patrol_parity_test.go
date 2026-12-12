package patrolsetup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/personadoc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type patrolParityOwned struct{}

func (patrolParityOwned) LoadOwned(context.Context) (projection.Owned, error) {
	return projection.NothingOwned{}, nil
}
func (patrolParityOwned) OpsAlert(context.Context, string, string, string) {}

func patrolParityDeps(t *testing.T) (Deps, *projection.Service) {
	t.Helper()
	s, _ := testdb.ShadowStore(t, "")
	root := t.TempDir()
	path := filepath.Join(root, "config.toml")
	if err := os.WriteFile(path, []byte("[server]\nlisten='127.0.0.1:7788'\n\n[[identities]]\nname='cc0'\nkind='claude'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fs := localfs.New()
	cfg, err := config.OpenShadowStore(t.Context(), path, fs)
	if err != nil {
		t.Fatal(err)
	}
	cfg.SetHooks(configcheck.Hooks{})
	proj := &projection.Service{Config: cfg, Store: s, Owned: patrolParityOwned{}}
	return Deps{Store: s, FS: fs, Env: responder.ConfigEnv{Config: proj, Read: cfg.Get}, DataDir: root, Port: 7788, PersonaDoc: personadoc.Patrol(), CLI: []byte(herdrshim.AgmShim()), Emit: func(string, map[string]any) {}}, proj
}

func TestPatrolPersonaBeginsAtTheRoleWithoutTheHumanPreamble(t *testing.T) {
	d, _ := patrolParityDeps(t)
	body, seeded, err := EffectivePersona(t.Context(), d.Store, d.PersonaDoc)
	if err != nil || !seeded || !strings.HasPrefix(body, "你是 AGM") || strings.Contains(body, "以下正文供 AGM bot") || !strings.Contains(body, "cc0/fable/low") {
		t.Fatalf("persona prefix = %.80q, seeded=%v, err=%v", body, seeded, err)
	}
}

func TestPatrolModelChoicesMatchTheSupervisorLaunchArguments(t *testing.T) {
	for arg, want := range map[string]string{"fable": "fable", "sonnet": "sonnet", "bogus": "fable", "opus": "claude-opus-5-5"} {
		if got := ModelArg(arg); got != want {
			t.Errorf("ModelArg(%q)=%q, want %q", arg, got, want)
		}
	}
	if responder.OtherCandidate("fable") != "opus" || responder.OtherCandidate("opus") != "fable" {
		t.Fatal("fable and opus must remain each other's fallback")
	}
}

func readPatrolFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func patrolRuntimeRead(t *testing.T, path string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(readPatrolFile(t, path), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPatrolRuntimeNamesBothRolesAndCarriesNoCredential(t *testing.T) {
	d, _ := patrolParityDeps(t)
	receiver := "recipient"
	if _, err := DeployFiles(t.Context(), d, "patrol", &receiver, "fixture persona"); err != nil {
		t.Fatal(err)
	}
	root := Dir(d.DataDir)
	out := patrolRuntimeRead(t, filepath.Join(root, "runtime.json"))
	want := map[string]any{"daemon_url": "http://127.0.0.1:7788", "role": "patrol", "manager_bot_id": "patrol", "bot_id": "patrol", "self_bot_id": "patrol", "responder_bot_id": "recipient", "data_dir": d.DataDir, "supervisor_id": "AGM"}
	if !reflect.DeepEqual(out, want) || strings.Contains(strings.ToLower(string(readPatrolFile(t, filepath.Join(root, "runtime.json")))), "token") {
		t.Fatalf("runtime = %v", out)
	}
	if err := WriteRuntimeJSON(t.Context(), d, "patrol", nil); err != nil {
		t.Fatal(err)
	}
	v := patrolRuntimeRead(t, filepath.Join(root, "runtime.json"))
	if val, ok := v["responder_bot_id"]; !ok || val != nil {
		t.Fatalf("patrol-only runtime = %v", v)
	}
}

func TestPatrolDeploysSharedInstructionsWithoutAnInheritedIdentity(t *testing.T) {
	d, _ := patrolParityDeps(t)
	d.Port = 7799
	if _, err := DeployFiles(t.Context(), d, "patrol-only-id", nil, "test persona"); err != nil {
		t.Fatal(err)
	}
	md := string(readPatrolFile(t, filepath.Join(Dir(d.DataDir), "CLAUDE.md")))
	for _, private := range []string{d.DataDir, "patrol-only-id", "7799"} {
		if strings.Contains(md, private) {
			t.Fatalf("shared instructions contain %q", private)
		}
	}
	for _, common := range []string{"AM_BOT_ID", "runtime.json", "子 agent 不因繼承這份文件取得 AGM 身份或權限"} {
		if !strings.Contains(md, common) {
			t.Fatalf("shared instructions omit %q", common)
		}
	}
}

func TestPatrolRuntimeMatchesTheOpsFixture(t *testing.T) {
	path := "../../../../scripts/ops/fixtures/patrol-runtime.json"
	expected := patrolRuntimeRead(t, path)
	responderID := "bot-resp"
	if got := responder.PatrolRuntimeJSON(7788, "bot-agm", &responderID, "/data"); !reflect.DeepEqual(got, expected) {
		t.Fatalf("runtime = %v, fixture = %v", got, expected)
	}
}

func TestPatrolRuntimeRecordsAResponderAddedLater(t *testing.T) {
	d, _ := patrolParityDeps(t)
	root := Dir(d.DataDir)
	file := filepath.Join(root, "runtime.json")
	id := "bot-resp"
	if err := WriteRuntimeJSON(t.Context(), d, "bot-agm", &id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("write before setup created a directory, stat = %v", err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteRuntimeJSON(t.Context(), d, "bot-agm", nil); err != nil {
		t.Fatal(err)
	}
	if out := patrolRuntimeRead(t, file); out["responder_bot_id"] != nil {
		t.Fatalf("patrol-only runtime = %v", out)
	}
	if err := WriteRuntimeJSON(t.Context(), d, "bot-agm", &id); err != nil {
		t.Fatal(err)
	}
	if out := patrolRuntimeRead(t, file); out["manager_bot_id"] != "bot-agm" || out["responder_bot_id"] != id {
		t.Fatalf("runtime after responder setup = %v", out)
	}
}

func TestRetiringRemoteControlPreservesTheOtherArguments(t *testing.T) {
	for _, tc := range []struct {
		args, want []string
		changed    bool
	}{
		{[]string{"--remote-control", "AGM"}, []string{}, true},
		{[]string{"--verbose", "--remote-control", "AGM", "--model", "x"}, []string{"--verbose", "--model", "x"}, true},
		{[]string{"--remote-control=AGM", "--verbose"}, []string{"--verbose"}, true},
		{[]string{"--remote-control", "--verbose"}, []string{"--verbose"}, true},
		{[]string{"--verbose"}, nil, false},
		{[]string{}, nil, false},
	} {
		got, changed := responder.WithoutRemoteControl(tc.args)
		if changed != tc.changed || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("args %q: got %q/%v, want %q/%v", tc.args, got, changed, tc.want, tc.changed)
		}
	}
}

func TestPatrolRetiresRemoteControlAndMarksItsExistingRunStale(t *testing.T) {
	d, proj := patrolParityDeps(t)
	ctx := t.Context()
	var events []string
	d.Emit = func(kind string, payload map[string]any) {
		events = append(events, kind+"/"+payload["bot_id"].(string))
	}
	first, err := EnsureEnv(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := StripRemoteControlArgs(ctx, d); err != nil || n != 0 {
		t.Fatalf("fresh setup changed %d bots: %v", n, err)
	}
	setArgs := func(args []string) {
		t.Helper()
		if err := proj.UpdateAndProject(ctx, func(cfg *config.Config) error { cfg.Projects[0].Bots[0].Args = args; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	bot := func() db.Bot {
		t.Helper()
		var got *db.Bot
		err := d.Store.Read(func(q db.CoreConn) error { var err error; got, err = db.Fetch[db.Bot](ctx, q, first.BotID); return err })
		if err != nil || got == nil {
			t.Fatalf("bot = %+v, %v", got, err)
		}
		return *got
	}
	setArgs([]string{"--remote-control", "AGM", "--verbose"})
	args := bot()
	rev := launchrev.Of(args)
	run := db.NewRun("test-run", first.BotID, "running", "1999-01-01T00:00:00Z")
	run.LaunchRev = &rev
	if launchrev.IsStale(args, run) {
		t.Fatal("fresh run unexpectedly stale")
	}
	if n, err := StripRemoteControlArgs(ctx, d); err != nil || n != 1 {
		t.Fatalf("migration changed %d bots: %v", n, err)
	}
	if got := bot(); got.ArgsJSON != `["--verbose"]` || !launchrev.IsStale(got, run) {
		t.Fatalf("projected args = %s, stale = %v", got.ArgsJSON, launchrev.IsStale(got, run))
	}
	if n, err := StripRemoteControlArgs(ctx, d); err != nil || n != 0 || !slices.Equal(events, []string{"bot_changed/" + first.BotID}) {
		t.Fatalf("rerun changed %d bots, events=%v, err=%v", n, events, err)
	}
	setArgs([]string{"--verbose", "--remote-control", "AGM"})
	if got, err := EnsureEnv(ctx, d); err != nil || got.BotID != first.BotID || bot().ArgsJSON != `["--verbose"]` {
		t.Fatalf("setup did not retire the obsolete arguments: %+v, %v", got, err)
	}
}

func TestPatrolSetupResumesAnIncompleteInstallEvenAfterARename(t *testing.T) {
	for _, name := range []string{"same_name", "renamed"} {
		t.Run(name, func(t *testing.T) {
			d, proj := patrolParityDeps(t)
			root := Dir(d.DataDir)
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(root, "bin")
			if err := os.WriteFile(bin, []byte("obstruction"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := EnsureEnv(t.Context(), d); err == nil {
				t.Fatal("blocked deployment succeeded")
			}
			cfg, err := d.Env.Read()
			if err != nil || len(cfg.Projects) != 1 || len(cfg.Projects[0].Bots) != 1 {
				t.Fatalf("partial config = %v, err=%v", cfg.Projects, err)
			}
			partiallyMade := cfg.Projects[0].Bots[0]
			if partiallyMade.ID == nil || partiallyMade.CreateRequestID == nil || *partiallyMade.CreateRequestID != RoleSetupMark {
				t.Fatal("no durable setup marker")
			}
			row, err := store.GetOrInit(t.Context(), d.Store)
			if err != nil || row.BotID != nil {
				t.Fatalf("role was bound before deployment: %+v, %v", row, err)
			}
			if err := os.Remove(bin); err != nil {
				t.Fatal(err)
			}
			if name == "renamed" {
				if err := proj.UpdateAndProject(t.Context(), func(cfg *config.Config) error { cfg.Projects[0].Bots[0].Name = "renamed patrol"; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			got, err := EnsureEnv(t.Context(), d)
			if err != nil || got.BotID != *partiallyMade.ID {
				t.Fatalf("resume = %+v, %v, previous bot=%s", got, err, *partiallyMade.ID)
			}
			cfg, err = d.Env.Read()
			if err != nil || len(cfg.Projects) != 1 || len(cfg.Projects[0].Bots) != 1 {
				t.Fatalf("resuming duplicated the config bot: %+v, %v", cfg.Projects, err)
			}
			row, err = store.GetOrInit(t.Context(), d.Store)
			if err != nil || row.BotID == nil || *row.BotID != got.BotID {
				t.Fatalf("resumed role = %+v, %v", row, err)
			}
		})
	}
}

func TestPatrolDeploysTheEmbeddedCLI(t *testing.T) {
	d, _ := patrolParityDeps(t)
	if _, err := DeployFiles(t.Context(), d, "bot", nil, "persona"); err != nil {
		t.Fatal(err)
	}
	cli := readPatrolFile(t, filepath.Join(Dir(d.DataDir), "bin", "agm"))
	if string(cli) != herdrshim.AgmShim() || !strings.Contains(string(cli), `add_parser("assignments"`) {
		t.Fatal("deployed CLI differs from the embedded assignments CLI")
	}
}

func TestRedeployingPatrolLeavesOnlyFinalFilesAndKeepsTheHandoffBytes(t *testing.T) {
	d, _ := patrolParityDeps(t)
	root := Dir(d.DataDir)
	handoff := filepath.Join(root, "handoff.md")
	for i := range 3 {
		if _, err := DeployFiles(t.Context(), d, "bot", nil, "persona text"); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := os.WriteFile(handoff, []byte("  user text\r\n\tend  "), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	names := func(path string) []string {
		found, err := os.ReadDir(path)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(found))
		for _, e := range found {
			out = append(out, e.Name())
		}
		return out
	}
	if got := names(root); !slices.Equal(got, []string{"CLAUDE.md", "bin", "handoff.md", "persona.md", "runtime.json"}) {
		t.Fatalf("patrol files = %v", got)
	}
	if got := names(filepath.Join(root, "bin")); !slices.Equal(got, []string{"agm"}) {
		t.Fatalf("CLI directory = %v", got)
	}
	for file, want := range map[string]os.FileMode{"persona.md": 0o644, "runtime.json": 0o644, "bin/agm": 0o755} {
		st, err := os.Stat(filepath.Join(root, file))
		if err != nil || st.Mode().Perm() != want {
			t.Fatalf("mode of %s = %v, %v", file, st, err)
		}
	}
	if string(readPatrolFile(t, handoff)) != "  user text\r\n\tend  " || string(readPatrolFile(t, filepath.Join(root, "persona.md"))) != "persona text" {
		t.Fatal("redeploy changed the handoff or persona bytes")
	}
}
