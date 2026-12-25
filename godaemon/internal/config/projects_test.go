package config_test

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tomltext"
)

const handWritten = `# 我的設定：手寫的，別洗掉
[server]
listen = "127.0.0.1:7788"   # 只開本機

# 未來版本才有的區段
[future]
knob = 3

[[projects]]
# 主專案
path = "/tmp"
label = "main"
id = "01PROJ"

[[projects.bots]]
id = "01BOTA"
name = "a"
kind = "claude"
secret_note = "keep me"   # 未知鍵

[[projects.bots]]
id = "01BOTB"
name = "b"
kind = "codex"
# b 的註解
model = "gpt-6"
`

func sp(s string) *string { return &s }

func reread(t *testing.T, path string) config.Config {
	t.Helper()
	cfg, err := config.Parse(mustRead(t, path))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestAWriteKeepsHandWrittenCommentsAndUnknownKeys(t *testing.T) {
	path := scratch(t, handWritten)
	s := openStore(t, path)
	if err := s.Update(context.Background(), func(c *config.Config) error {
		c.Projects[0].Bots[1].Model = sp("gpt-6.1-sol")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	text := string(mustRead(t, path))
	for _, keep := range []string{"# 我的設定：手寫的，別洗掉", "# 只開本機", "# 未來版本才有的區段", "[future]", "knob = 3", "# 主專案", "secret_note = \"keep me\"   # 未知鍵", "# b 的註解"} {
		if !strings.Contains(text, keep) {
			t.Fatalf("lost %q:\n%s", keep, text)
		}
	}
	if !strings.Contains(text, "gpt-6.1-sol") || strings.Contains(text, "\"gpt-6\"") {
		t.Fatal(text)
	}
	got, err := s.Get()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reread(t, path), got) {
		t.Fatalf("file and memory differ:\n%s", text)
	}
}

func TestRemovingAndAddingBotsOnlyTouchesThoseBots(t *testing.T) {
	path := scratch(t, handWritten)
	s := openStore(t, path)
	if err := s.Update(context.Background(), func(c *config.Config) error {
		p := &c.Projects[0]
		p.Bots = p.Bots[1:]
		nb := p.Bots[0]
		nb.ID, nb.Name, nb.Model = sp("01BOTC"), "c", nil
		p.Bots = append(p.Bots, nb)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	text := string(mustRead(t, path))
	if strings.Contains(text, "secret_note") {
		t.Fatalf("被刪的 bot 的未知鍵跟著它走：\n%s", text)
	}
	if !strings.Contains(text, "# b 的註解") || !strings.Contains(text, "# 未來版本才有的區段") {
		t.Fatal(text)
	}
	cfg := reread(t, path)
	var names []string
	for _, b := range cfg.Projects[0].Bots {
		names = append(names, b.Name)
	}
	if strings.Join(names, ",") != "b,c" {
		t.Fatalf("names=%v", names)
	}
	if got, _ := s.Get(); !reflect.DeepEqual(cfg, got) {
		t.Fatal("file and memory differ")
	}
}

const retiredKeys = `
[[projects]]
id = "P1"
path = "/tmp/p1"
label = "p1"
mode = "expert"
executor_pool = { claude = 1 }

[[projects.executor_grants]]
specialist = "S1"
executor = "E1"
track = "db"
granted_by = "user"
granted_at = "2026-11-06T00:00:00Z"

[[projects.bots]]
id = "S1"
name = "spec"
kind = "claude"
role = "specialist"
track = "db"
pool_entry = "claude-legacy"
`

func TestSpecialistSwitchDefaultsOnAndRetiredKeysAreIgnored(t *testing.T) {
	cfg, err := config.Parse([]byte(retiredKeys))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Projects[0].SpecialistDispatch {
		t.Fatal("default must be on")
	}
	on, err := tomltext.Encode(cfg.Projects[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(on, "executor_pool") || strings.Contains(on, "pool_entry") || strings.Contains(on, "specialist_dispatch") {
		t.Fatal(on)
	}
	path := scratch(t, "[server]\nlisten = '127.0.0.1:9'\n"+retiredKeys)
	s := openStore(t, path)
	if err := s.Update(context.Background(), func(c *config.Config) error {
		c.Projects[0].SpecialistDispatch = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	text := string(mustRead(t, path))
	if !strings.Contains(text, "specialist_dispatch = false") || !strings.Contains(text, "executor_pool = { claude = 1 }") || !strings.Contains(text, "[[projects.executor_grants]]") || !strings.Contains(text, "pool_entry = \"claude-legacy\"") {
		t.Fatal(text)
	}
	if reread(t, path).Projects[0].SpecialistDispatch {
		t.Fatal("off must survive a reread")
	}
	if !config.NewProject("/p", "p").SpecialistDispatch {
		t.Fatal("a new project starts with the switch on")
	}
}

func TestUnsetSpecialistFieldsAreNotWritten(t *testing.T) {
	bot := config.NewBot("w", "claude")
	bot.ID = sp("b2")
	text, err := tomltext.Encode(bot)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"track", "runtime_override"} {
		if strings.Contains(text, key) {
			t.Fatalf("%s 沒設就不寫出來：\n%s", key, text)
		}
	}
	project := config.NewProject("/tmp", "x")
	project.ID = sp("p2")
	text, err = tomltext.Encode(project)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "role_policy") {
		t.Fatal(text)
	}
}

func TestUpdatePreservesExternalBots(t *testing.T) {
	one := "[server]\nlisten = '127.0.0.1:7788'\n\n[[projects]]\nid = 'p1'\npath = '/tmp/one'\nlabel = 'one'\nhost = 'local'\n\n[[projects.bots]]\nid = 'b1'\nname = 'one'\nkind = 'claude'\n"
	path := scratch(t, one)
	s := openStore(t, path)
	if err := os.WriteFile(path, []byte(one+"\n[[projects.bots]]\nid = 'b2'\nname = 'build'\nkind = 'codex'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(context.Background(), setHerdr("updated")); err != nil {
		t.Fatal(err)
	}
	cfg, _ := s.Get()
	if cfg.Server.HerdrSession != "updated" {
		t.Fatal(cfg.Server.HerdrSession)
	}
	var ids []string
	for _, b := range cfg.Projects[0].Bots {
		ids = append(ids, *b.ID)
	}
	if strings.Join(ids, ",") != "b1,b2" {
		t.Fatalf("ids=%v", ids)
	}
}

func rustProject(v int) []config.ProjectCfg {
	plain := func(id, name string) config.BotCfg {
		b := config.NewBot(name, "claude")
		b.ID = sp(id)
		return b
	}
	p1 := config.NewProject("/x", "x")
	p1.ID = sp("p1")
	switch v {
	case 0:
		return []config.ProjectCfg{p1}
	case 1:
		p1.Bots = []config.BotCfg{plain("b1", "w-1")}
		return []config.ProjectCfg{p1}
	}
	override := map[string]any{"keep_warm_after_min": int64(30), "hot_compact_min_pct": int64(50)}
	full := config.BotCfg{
		ID: sp("b2"), Name: "w-2", Kind: "codex", Role: sp("executor"), Track: sp("ui"), RuntimeOverride: &override,
		Model: sp("gpt-5"), Effort: sp("high"), Fast: true, Persona: sp("p \"q\""),
		Args: []string{"--a", "b"}, Autostart: true, Identity: sp("co1"), Env: map[string]string{"B": "x y", "A": "1"},
		HerdrSession: sp("default"), CreateRequestID: sp("r1"), CreateFingerprint: sp("f1"), ForkFrom: sp("b1"),
		WebSearch: true, WebFetch: true,
	}
	p1.Mode, p1.Host, p1.HandedOffTo = sp("expert"), sp("mac"), sp("box")
	p1.RolePolicy = map[string]any{
		"manager": map[string]any{"keep_warm": true, "context_tokens": int64(200000)},
		"advisor": map[string]any{"keep_warm": false},
	}
	p1.Deputy = &config.DeputyCfg{BotID: "b2", AfterSec: 180}
	p1.SpecialistDispatch = false
	p1.Bots = []config.BotCfg{plain("b1", "w-1"), full}
	p2 := config.NewProject("/y", "y")
	p2.Bots = []config.BotCfg{plain("b3", "w-3")}
	return []config.ProjectCfg{p1, p2}
}

func TestProjectsEncodeMatchesRustTomlPretty(t *testing.T) {
	data, err := os.ReadFile("../tomltext/testdata/toml_edit_fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Projects []struct {
			Variant int    `json:"variant"`
			Text    string `json:"text"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil || len(fixture.Projects) != 3 {
		t.Fatalf("fixture: %v", err)
	}
	for _, c := range fixture.Projects {
		got, err := tomltext.Encode(struct {
			Title    string              `toml:"title"`
			Projects []config.ProjectCfg `toml:"projects"`
		}{"t", rustProject(c.Variant)})
		if err != nil {
			t.Fatal(err)
		}
		if got != c.Text {
			t.Errorf("variant %d:\n got %q\nwant %q", c.Variant, got, c.Text)
		}
		cfg, err := config.Parse([]byte(c.Text))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(cfg.Projects, rustProject(c.Variant)) {
			t.Errorf("variant %d does not decode back:\n%+v", c.Variant, cfg.Projects)
		}
	}
}

func TestProjectAndBotDefaultsFollowRust(t *testing.T) {
	cfg, err := config.Parse([]byte("[[projects]]\npath = '/p'\nlabel = 'p'\n\n[projects.deputy]\nbot_id = 'b'\n\n[[projects.bots]]\nname = 'w'\nkind = 'claude'\n\n[[projects.bots]]\nname = 'x'\nkind = 'codex'\nmanager_use = false\ninject_hooks = false\nauto_approve = false\nargs = []\n"))
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Projects[0]
	if p.ModeOrDefault() != "parent_child" || *p.Mode != "parent_child" || *p.Host != "local" || !p.SpecialistDispatch || p.Deputy.AfterSec != config.DeputyDefaultAfterSec {
		t.Fatalf("%+v", p)
	}
	if w := p.Bots[0]; !w.ManagerUse || !w.InjectHooks || !w.AutoApprove || w.Autostart || w.Args != nil {
		t.Fatalf("%+v", w)
	}
	if x := p.Bots[1]; x.ManagerUse || x.InjectHooks || x.AutoApprove || x.Args != nil {
		t.Fatalf("%+v", x)
	}
	for text, want := range map[string]string{
		"[[projects]]\nlabel = 'p'\n":                                              "missing field `path`",
		"[[projects]]\npath = '/p'\n":                                              "missing field `label`",
		"[[projects]]\npath = '/p'\nlabel = 'p'\n[[projects.bots]]\nkind='c'\n":    "missing field `name`",
		"[[projects]]\npath = '/p'\nlabel = 'p'\n[[projects.bots]]\nname='c'\n":    "missing field `kind`",
		"[[projects]]\npath = '/p'\nlabel = 'p'\n[projects.deputy]\nafter_sec=9\n": "missing field `bot_id`",
	} {
		if _, err := config.Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestClearInvalidDeputy(t *testing.T) {
	bot := func(id, role string) config.BotCfg {
		b := config.NewBot(id, "claude")
		b.ID, b.Role = sp(id), sp(role)
		return b
	}
	p := config.NewProject("/p", "p")
	p.Mode = sp("expert")
	p.Bots = []config.BotCfg{bot("m", "manager"), bot("a", "advisor"), bot("s", "specialist")}
	for id, cleared := range map[string]bool{"a": false, "s": false, "m": true, "gone": true} {
		q := p
		q.Deputy = &config.DeputyCfg{BotID: id, AfterSec: 180}
		if got := q.ClearInvalidDeputy(); got != cleared || (q.Deputy == nil) != cleared {
			t.Errorf("%s: cleared=%v deputy=%v", id, got, q.Deputy)
		}
	}
	q := p
	q.Mode = sp("parent_child")
	q.Deputy = &config.DeputyCfg{BotID: "a", AfterSec: 180}
	if !q.ClearInvalidDeputy() || q.Deputy != nil {
		t.Fatal("a deputy outside expert mode is cleared")
	}
	if q.ClearInvalidDeputy() {
		t.Fatal("nothing to clear")
	}
}

func TestJSONShapedValuesAreWrittenLikeRust(t *testing.T) {
	path := scratch(t, "[server]\nlisten = '127.0.0.1:9'\n\n[[projects]]\nid = 'p1'\npath = '/p'\nlabel = 'p'\nmode = 'expert'\n\n[[projects.bots]]\nid = 'b1'\nname = 'w'\nkind = 'claude'\n")
	s := openStore(t, path)
	if err := s.Update(context.Background(), func(c *config.Config) error {
		c.Projects[0].RolePolicy = map[string]any{"manager": map[string]any{"context_tokens": json.Number("200000"), "keep_warm": true, "hot_compact_min_pct": nil}}
		override := map[string]any{"keep_warm_after_min": 30}
		c.Projects[0].Bots[0].RuntimeOverride = &override
		c.Projects[0].Bots[0].Args = []string{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	text := string(mustRead(t, path))
	for _, want := range []string{"[projects.role_policy.manager]\ncontext_tokens = 200000\nkeep_warm = true\n", "[projects.bots.runtime_override]\nkeep_warm_after_min = 30\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "hot_compact_min_pct") {
		t.Fatal(text)
	}
	if err := s.Update(context.Background(), func(c *config.Config) error {
		c.Projects[0].RolePolicy = nil
		c.Projects[0].Bots[0].RuntimeOverride = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if text := string(mustRead(t, path)); strings.Contains(text, "role_policy") || strings.Contains(text, "runtime_override") {
		t.Fatal(text)
	}
}

func TestReorderingProjectsAndBotsKeepsTheirText(t *testing.T) {
	seed := "[server]\nlisten = '127.0.0.1:9'\n\n# first\n[[projects]]\nid = 'p1'\npath = '/1'\nlabel = 'one'\nnote = 1\n\n[[projects.bots]]\nid = 'b1'\nname = 'a'\nkind = 'claude' # a\n\n[[projects.bots]]\nid = 'b2'\nname = 'b'\nkind = 'codex'\n\n# second\n[[projects]]\nid = 'p2'\npath = '/2'\nlabel = 'two'\n"
	path := scratch(t, seed)
	s := openStore(t, path)
	if err := s.Update(context.Background(), func(c *config.Config) error {
		c.Projects[0], c.Projects[1] = c.Projects[1], c.Projects[0]
		b := c.Projects[1].Bots
		b[0], b[1] = b[1], b[0]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	text := string(mustRead(t, path))
	for _, keep := range []string{"# first", "# second", "note = 1", "kind = 'claude' # a"} {
		if !strings.Contains(text, keep) {
			t.Fatalf("lost %q:\n%s", keep, text)
		}
	}
	cfg := reread(t, path)
	if *cfg.Projects[0].ID != "p2" || *cfg.Projects[1].ID != "p1" || *cfg.Projects[1].Bots[0].ID != "b2" || *cfg.Projects[1].Bots[1].ID != "b1" {
		t.Fatalf("order:\n%s", text)
	}
}

func TestARetiredAutoLowPriorityKeyStillLoadsAndSurvivesAWrite(t *testing.T) {
	path := scratch(t, "[[projects]]\nid = 'p1'\npath = '/p'\nlabel = 'p'\n\n[[projects.bots]]\nid = 'b1'\nname = 'w'\nkind = 'claude'\nauto_low_priority = true\n")
	s := openStore(t, path)
	if err := s.Update(context.Background(), func(c *config.Config) error {
		c.Projects[0].Bots[0].Model = sp("opus")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	text := string(mustRead(t, path))
	if !strings.Contains(text, "auto_low_priority = true") || !strings.Contains(text, "opus") {
		t.Fatal(text)
	}
	if got := reread(t, path); got.Projects[0].Bots[0].Name != "w" {
		t.Fatalf("%+v", got.Projects[0].Bots)
	}
}
