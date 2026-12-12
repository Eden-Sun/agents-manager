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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/personadoc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type memConfig struct {
	cfg config.Config
}

func (m *memConfig) UpdateAndProject(_ context.Context, edit func(*config.Config) error) error {
	return edit(&m.cfg)
}

func (m *memConfig) read() (config.Config, error) { return m.cfg, nil }

func (m *memConfig) patrolBots() []config.BotCfg {
	var out []config.BotCfg
	for _, p := range m.cfg.Projects {
		for _, b := range p.Bots {
			if b.Name == BotName {
				out = append(out, b)
			}
		}
	}
	return out
}

func newDeps(t *testing.T) (Deps, *memConfig, context.Context) {
	t.Helper()
	ctx := context.Background()
	s, _ := testdb.ShadowStore(t, "")
	m := &memConfig{cfg: config.Config{Identities: []config.IdentityCfg{{Name: "cc0", Kind: "claude"}}}}
	return Deps{
		Store: s, FS: localfs.New(), Env: responder.ConfigEnv{Config: m, Read: m.read},
		Emit: func(string, map[string]any) {}, DataDir: t.TempDir(), Port: 7799,
		PersonaDoc: personadoc.Patrol(), CLI: []byte(herdrshim.AgmShim()),
	}, m, ctx
}

func failDeployOnce(t *testing.T, d Deps, ctx context.Context) {
	t.Helper()
	dir := Dir(d.DataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.WriteFile(bin, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureEnv(ctx, d); err == nil {
		t.Fatal("前提：做到一半失敗")
	}
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
}

func TestAPatrolSetupThatFailedHalfwayCanBeRunAgain(t *testing.T) {
	d, m, ctx := newDeps(t)
	failDeployOnce(t, d, ctx)
	if len(m.patrolBots()) != 1 {
		t.Fatalf("前提：config 已寫進 AGM：%+v", m.patrolBots())
	}
	out, err := EnsureEnv(ctx, d)
	if err != nil {
		t.Fatalf("再跑一次要能做完：%v", err)
	}
	bots := m.patrolBots()
	if len(bots) != 1 || *bots[0].ID != out.BotID {
		t.Fatalf("接著用上一次寫進去的那一顆，不另外長一顆：%+v", bots)
	}
	if sup, _ := store.GetOrInit(ctx, d.Store); sup.BotID == nil || *sup.BotID != out.BotID {
		t.Fatalf("supervisor 列的 bot id = %v, want %s", sup.BotID, out.BotID)
	}
}

func TestAHalfMadeAGMIsFoundByItsMarkEvenAfterARename(t *testing.T) {
	d, m, ctx := newDeps(t)
	failDeployOnce(t, d, ctx)
	half := m.patrolBots()
	if len(half) != 1 {
		t.Fatalf("config 已寫進 AGM：%+v", half)
	}
	if err := m.UpdateAndProject(ctx, func(cfg *config.Config) error {
		for i := range cfg.Projects {
			for j := range cfg.Projects[i].Bots {
				if b := &cfg.Projects[i].Bots[j]; b.ID != nil && *b.ID == *half[0].ID {
					b.Name = "使用者改的名"
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out, err := EnsureEnv(ctx, d)
	if err != nil {
		t.Fatalf("改名後重跑要能做完：%v", err)
	}
	if out.BotID != *half[0].ID {
		t.Fatalf("靠記號找回改名後的那一顆：%s != %s", out.BotID, *half[0].ID)
	}
	total := 0
	for _, p := range m.cfg.Projects {
		total += len(p.Bots)
	}
	if total != 1 {
		t.Fatalf("沒有另外長一顆：%d", total)
	}
}

func TestAnExistingInstallLosesOnlyTheRemoteControlPairAndIsMarkedForRestart(t *testing.T) {
	d, m, ctx := newDeps(t)
	out, err := EnsureEnv(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	for i := range m.cfg.Projects {
		for j := range m.cfg.Projects[i].Bots {
			if b := &m.cfg.Projects[i].Bots[j]; b.ID != nil && *b.ID == out.BotID {
				b.Args = []string{"--remote-control", "AGM", "--verbose"}
			}
		}
	}
	var emitted []string
	d.Emit = func(event string, payload map[string]any) {
		if event == "bot_changed" {
			emitted = append(emitted, payload["bot_id"].(string))
		}
	}
	if n, err := StripRemoteControlArgs(ctx, d); err != nil || n != 1 {
		t.Fatalf("StripRemoteControlArgs = %d, %v; want 1", n, err)
	}
	if got := m.patrolBots()[0].Args; !slices.Equal(got, []string{"--verbose"}) {
		t.Fatalf("args = %v, want only the remote-control pair removed", got)
	}
	if !slices.Equal(emitted, []string{out.BotID}) {
		t.Fatalf("bot_changed emitted for %v, want the patrol bot so its run is marked for restart", emitted)
	}
	if n, err := StripRemoteControlArgs(ctx, d); err != nil || n != 0 {
		t.Fatalf("second strip = %d, %v; want 0", n, err)
	}
	if len(emitted) != 1 {
		t.Fatalf("second strip emitted again: %v", emitted)
	}
}

func TestThePatrolRuntimeFileLearnsAboutAResponderSetUpLater(t *testing.T) {
	d, _, ctx := newDeps(t)
	file := filepath.Join(Dir(d.DataDir), "runtime.json")
	if err := WriteRuntimeJSON(ctx, d, "bot-agm", ptr("bot-resp")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("巡檢目錄不存在時不替它建")
	}
	if err := os.MkdirAll(Dir(d.DataDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteRuntimeJSON(ctx, d, "bot-agm", nil); err != nil {
		t.Fatal(err)
	}
	if v := readJSON(t, file); v["responder_bot_id"] != nil {
		t.Fatalf("responder_bot_id = %v, want null before the responder exists", v["responder_bot_id"])
	}
	if err := WriteRuntimeJSON(ctx, d, "bot-agm", ptr("bot-resp")); err != nil {
		t.Fatal(err)
	}
	if v := readJSON(t, file); v["manager_bot_id"] != "bot-agm" || v["responder_bot_id"] != "bot-resp" {
		t.Fatalf("runtime = %v, want both ids after the responder is set up", v)
	}
}

func TestTheRuntimeFileNamesTheManagerAndCarriesNoSecret(t *testing.T) {
	d, _, ctx := newDeps(t)
	if _, err := DeployFiles(ctx, d, "botULID", ptr("respULID"), "persona text"); err != nil {
		t.Fatal(err)
	}
	dir := Dir(d.DataDir)
	v := readJSON(t, filepath.Join(dir, "runtime.json"))
	if v["daemon_url"] != "http://127.0.0.1:7799" || v["manager_bot_id"] != "botULID" || v["responder_bot_id"] != "respULID" {
		t.Fatalf("runtime = %v", v)
	}
	if v["bot_id"] != "botULID" || v["role"] != "patrol" || v["self_bot_id"] != "botULID" {
		t.Fatalf("runtime = %v", v)
	}
	if _, ok := v["remote_name"]; ok {
		t.Fatal("Remote Control 已廢（#1477），沒有讀者的欄位不留")
	}
	for _, name := range []string{"runtime.json", "persona.md"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(string(raw)), "token") {
			t.Fatalf("%s carries a token-looking field: %s", name, raw)
		}
	}
}

func TestSharedProjectInstructionsDoNotAssignThePatrolIdentityToOtherBots(t *testing.T) {
	d, _, ctx := newDeps(t)
	if _, err := DeployFiles(ctx, d, "patrol-only-id", nil, "persona text"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(Dir(d.DataDir), "CLAUDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	md := string(raw)
	if strings.Contains(md, "patrol-only-id") || strings.Contains(md, "7799") {
		t.Fatal("the shared project instructions must not carry this bot's id or port")
	}
	for _, want := range []string{"AM_BOT_ID", "runtime.json", "子 agent 不因繼承這份文件取得 AGM 身份或權限"} {
		if !strings.Contains(md, want) {
			t.Fatalf("CLAUDE.md lost %q", want)
		}
	}
}

func TestDeployFilesLeavesNoTempFilesBehind(t *testing.T) {
	d, _, ctx := newDeps(t)
	for range 3 {
		if _, err := DeployFiles(ctx, d, "botULID", ptr("respULID"), "persona text"); err != nil {
			t.Fatal(err)
		}
	}
	dir := Dir(d.DataDir)
	if got := names(t, dir); !slices.Equal(got, []string{"CLAUDE.md", "bin", "handoff.md", "persona.md", "runtime.json"}) {
		t.Fatalf("files = %v, want exactly the deployed set", got)
	}
	if got := names(t, filepath.Join(dir, "bin")); !slices.Equal(got, []string{"agm"}) {
		t.Fatalf("bin = %v, want only agm", got)
	}
	if mode := fileMode(t, filepath.Join(dir, "runtime.json")); mode != 0o644 {
		t.Fatalf("runtime.json mode = %o, want 0644", mode)
	}
	if mode := fileMode(t, filepath.Join(dir, "bin", "agm")); mode != 0o755 {
		t.Fatalf("bin/agm mode = %o, want 0755", mode)
	}
}

func TestTheCLIIsCompiledInNotReadOffTheBuildMachine(t *testing.T) {
	d, _, ctx := newDeps(t)
	if _, err := DeployFiles(ctx, d, "botULID", nil, "persona text"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(Dir(d.DataDir), "bin", "agm"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `add_parser("assignments"`) {
		t.Fatal("the deployed CLI is the real agm.py")
	}
}

func TestThePersonaBodyDropsTheHumanPreamble(t *testing.T) {
	body := responder.PersonaBody(personadoc.Patrol())
	if !strings.HasPrefix(body, "你是 AGM") {
		t.Fatalf("persona body starts at the role line: %q", body[:min(40, len(body))])
	}
	if strings.Contains(body, "以下正文供 AGM bot") {
		t.Fatal("the note to the human reader is not part of the persona")
	}
	if !strings.Contains(body, "cc0/fable/low") {
		t.Fatal("the fixed candidate order survives the split")
	}
}

func TestCandidatesStayAliasesSoAModelReleaseCannotStrandTheSupervisor(t *testing.T) {
	for in, want := range map[string]string{"fable": "fable", "sonnet": "sonnet", "bogus": "fable", "opus": "claude-opus-5-5"} {
		if got := ModelArg(in); got != want {
			t.Fatalf("ModelArg(%q) = %q, want %q", in, got, want)
		}
	}
	if got := responder.OtherCandidate("fable"); got != "opus" {
		t.Fatalf("other candidate of fable = %q", got)
	}
	if got := responder.OtherCandidate("opus"); got != "fable" {
		t.Fatalf("other candidate of opus = %q", got)
	}
}

func TestTheOpsScriptFixtureIsWhatSetupActuallyWrites(t *testing.T) {
	raw, err := os.ReadFile("../../../../scripts/ops/fixtures/patrol-runtime.json")
	if err != nil {
		t.Fatal(err)
	}
	var have map[string]any
	if err := json.Unmarshal(raw, &have); err != nil {
		t.Fatal(err)
	}
	want := responder.PatrolRuntimeJSON(7788, "bot-agm", ptr("bot-resp"), "/data")
	if !reflect.DeepEqual(have, want) {
		t.Fatalf("scripts/ops/fixtures/patrol-runtime.json 要換成：%v", want)
	}
}

func ptr(s string) *string { return &s }

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return v
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	slices.Sort(out)
	return out
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}
