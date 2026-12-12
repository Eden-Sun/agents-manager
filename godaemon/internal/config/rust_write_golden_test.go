package config_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func goldenProject(id string) config.ProjectCfg {
	p := config.NewProject("/"+id, id)
	p.ID = &id
	return p
}

func goldenBot() config.BotCfg {
	id := "bn"
	b := config.NewBot("new", "codex")
	b.ID = &id
	return b
}

const goldenRich = `{"z":"字\"\\\n","n":7,"f":1.5,"whole":2.0,"b":true,"l":[1,2],"mixed":[1,"a",{"k":1}],"rows":[{"k":1},{"k":2,"s":{"t":1}}],"o":{"k":"v","d.o t":{"e":{}}},"e":{},"el":[]}`

func applyGoldenOp(c *config.Config, op string) error {
	rich := func() map[string]any {
		v, err := serdejson.DecodeAny(goldenRich)
		if err != nil {
			panic(err)
		}
		return v.(map[string]any)
	}
	str := func(s string) *string { return &s }
	needProject := func(f func(p *config.ProjectCfg)) error {
		if len(c.Projects) == 0 {
			return errors.New("no project")
		}
		f(&c.Projects[0])
		return nil
	}
	needBot := func(f func(b *config.BotCfg)) error {
		if len(c.Projects) == 0 || len(c.Projects[0].Bots) == 0 {
			return errors.New("no bot")
		}
		f(&c.Projects[0].Bots[0])
		return nil
	}
	policy := func(k string, v any) func(*config.ProjectCfg) {
		return func(p *config.ProjectCfg) {
			if p.RolePolicy == nil {
				p.RolePolicy = map[string]any{}
			}
			p.RolePolicy[k] = v
		}
	}
	off, on := false, true
	d := config.DefaultConfig()
	switch op {
	case "noop":
	case "herdr":
		c.Server.HerdrSession = `a "b"\c`
	case "listen":
		c.Server.Listen = "0.0.0.0:1"
	case "external":
		c.Server.ExternalAccess = &off
	case "external_clear":
		c.Server.ExternalAccess = nil
	case "label":
		return needProject(func(p *config.ProjectCfg) { p.Label = "多行\n標籤" })
	case "handed":
		return needProject(func(p *config.ProjectCfg) { p.HandedOffTo = str("x") })
	case "dispatch_off":
		return needProject(func(p *config.ProjectCfg) { p.SpecialistDispatch = off })
	case "dispatch_on":
		return needProject(func(p *config.ProjectCfg) { p.SpecialistDispatch = on })
	case "policy_set":
		return needProject(policy("worker", rich()))
	case "policy_scalar":
		return needProject(policy("a key", int64(3)))
	case "policy_del":
		return needProject(func(p *config.ProjectCfg) { delete(p.RolePolicy, "worker") })
	case "policy_clear":
		return needProject(func(p *config.ProjectCfg) { p.RolePolicy = nil })
	case "override_set":
		return needBot(func(b *config.BotCfg) { v := rich(); b.RuntimeOverride = &v })
	case "override_empty":
		return needBot(func(b *config.BotCfg) { b.RuntimeOverride = &map[string]any{} })
	case "override_clear":
		return needBot(func(b *config.BotCfg) { b.RuntimeOverride = nil })
	case "model":
		return needBot(func(b *config.BotCfg) { b.Model = str("m") })
	case "model_clear":
		return needBot(func(b *config.BotCfg) { b.Model = nil })
	case "args":
		return needBot(func(b *config.BotCfg) { b.Args = []string{"--x", `a'b"c`} })
	case "env_set":
		return needBot(func(b *config.BotCfg) {
			if b.Env == nil {
				b.Env = map[string]string{}
			}
			b.Env["K.x"] = "v"
		})
	case "env_clear":
		return needBot(func(b *config.BotCfg) { b.Env = nil })
	case "bot_add":
		return needProject(func(p *config.ProjectCfg) { p.Bots = append(p.Bots, goldenBot()) })
	case "bot_front":
		return needProject(func(p *config.ProjectCfg) { p.Bots = slices.Insert(p.Bots, 0, goldenBot()) })
	case "bot_del":
		if err := needBot(func(*config.BotCfg) {}); err != nil {
			return err
		}
		c.Projects[0].Bots = slices.Delete(c.Projects[0].Bots, 0, 1)
	case "bots_clear":
		return needProject(func(p *config.ProjectCfg) { p.Bots = nil })
	case "bots_swap":
		return needProject(func(p *config.ProjectCfg) { slices.Reverse(p.Bots) })
	case "project_add":
		c.Projects = append(c.Projects, goldenProject("pn"))
	case "project_add_bot":
		p := goldenProject("pn")
		p.Bots = []config.BotCfg{goldenBot()}
		c.Projects = append(c.Projects, p)
	case "project_front":
		c.Projects = slices.Insert(c.Projects, 0, goldenProject("pn"))
	case "project_del":
		if len(c.Projects) == 0 {
			return errors.New("no project")
		}
		c.Projects = slices.Delete(c.Projects, 0, 1)
	case "projects_clear":
		c.Projects = nil
	case "projects_swap":
		slices.Reverse(c.Projects)
	case "identity_add":
		c.Identities = append(c.Identities, config.IdentityCfg{Name: "in", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/x"}})
	case "identities_clear":
		c.Identities = nil
	case "host_add":
		c.Hosts = append(c.Hosts, config.HostCfg{Name: "hn", SSH: "u@h", SSHPort: 22, SSHOpts: []string{"-4"}, HerdrSession: "agents-manager"})
	case "hosts_clear":
		c.Hosts = nil
	case "codex":
		c.Codex.InstantInterrupt = true
	case "codex_reset":
		c.Codex = d.Codex
	case "updates":
		c.Updates.Auto = []string{"codex"}
	case "updates_reset":
		c.Updates = d.Updates
	case "tz":
		c.Agents.UserTimeZone = str("Asia/Tokyo")
	case "agents_reset":
		c.Agents = d.Agents
	case "build":
		c.Build.MaxConcurrent = 9
	case "everything":
		for _, op := range []string{"herdr", "external", "project_add_bot", "identity_add", "host_add", "codex", "updates", "tz", "build"} {
			if err := applyGoldenOp(c, op); err != nil {
				return err
			}
		}
	default:
		panic("unknown op " + op)
	}
	return nil
}

var goldenHeaderComment = []string{"lost # 政策"}

var goldenSwapKeepsMore = []string{"extra # b 的註解", "extra # 主專案", "extra # 只開本機", "extra # 我的設定：手寫的，別洗掉",
	"extra # 未來版本才有的區段", "extra # 未知鍵", "extra /future", "extra /projects/bots/secret_note"}

var goldenKnown = map[string][]string{
	"dotted_in_row/env_set":      {"lost # 點"},
	"override_table/env_set":     {"lost # env", "lost # 模型", "lost # 行尾"},
	"hand/bots_swap":             goldenSwapKeepsMore,
	"crlf/bots_swap":             goldenSwapKeepsMore,
	"empty_override/bots_swap":   {"extra # 空的"},
	"two_projects/projects_swap": {"extra # 標頭", "extra # 檔中註解", "extra # 檔尾", "extra # 第一個", "extra # 行尾", "extra # 鍵註解", "extra /projects/future"},
	"sections/codex_reset":       {"extra /codex"},
}

var (
	goldenDefaults = regexp.MustCompile(`(?m)^\[(?:supervisor|panes)\]\n(?:[a-z_]+ = .*\n)+`)
	goldenHeader   = regexp.MustCompile(`(?m)^(\[+[^\]\n]*?) (\]+)`)
	goldenBlank    = regexp.MustCompile(`\n+`)
)

func goldenShape(s string) string {
	s = goldenHeader.ReplaceAllString(goldenDefaults.ReplaceAllString(s, ""), "$1$2")
	return strings.TrimSpace(goldenBlank.ReplaceAllString(s, "\n"))
}

func goldenDiff(t *testing.T, defaults map[string]any, input, op, rust, goText string) []string {
	t.Helper()
	r, errR := config.Parse([]byte(rust))
	g, errG := config.Parse([]byte(goText))
	if errR != nil || errG != nil {
		t.Fatalf("unreadable: rust %v, go %v", errR, errG)
	}
	var out []string
	if !config.Equal(r, g) {
		out = append(out, "settings differ")
	}
	for _, side := range [][3]string{{"lost ", rust, goText}, {"extra ", goText, rust}} {
		for _, line := range strings.Split(side[1], "\n") {
			if i := strings.Index(line, "#"); i >= 0 && !strings.Contains(side[2], strings.TrimSpace(line[i:])) {
				out = append(out, side[0]+strings.TrimSpace(line[i:]))
			}
		}
	}
	rt, gt := goldenTree(t, rust), goldenTree(t, goText)
	for name := range defaults {
		section, _ := rt[name].(map[string]any)
		kept, _ := gt[name].(map[string]any)
		for k, v := range section {
			if _, ok := kept[k]; !ok && reflect.DeepEqual(v, defaults[name].(map[string]any)[k]) {
				delete(section, k)
			}
		}
		if len(section) == 0 && kept == nil {
			delete(rt, name)
		}
	}
	original := goldenTree(t, input)
	if op == "codex_reset" {
		codex, _ := original["codex"].(map[string]any)
		delete(codex, "instant_interrupt")
		delete(codex, "stop_hook")
	}
	out = append(out, goldenKeys("", rt, gt, original)...)
	slices.Sort(out)
	return slices.Compact(out)
}

func goldenTree(t *testing.T, text string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := toml.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func goldenKeys(path string, rust, goValue, original any) []string {
	switch r := rust.(type) {
	case map[string]any:
		g, ok := goValue.(map[string]any)
		if !ok {
			return []string{"changed " + path}
		}
		before, _ := original.(map[string]any)
		var out []string
		for k, v := range r {
			if w, ok := g[k]; ok {
				out = append(out, goldenKeys(path+"/"+k, v, w, before[k])...)
			} else {
				out = append(out, "lost "+path+"/"+k)
			}
		}
		for k := range g {
			if _, ok := r[k]; !ok {
				out = append(out, "extra "+path+"/"+k)
				if !reflect.DeepEqual(before[k], g[k]) {
					out = append(out, "changed extra "+path+"/"+k)
				}
			}
		}
		return out
	case []map[string]any:
		g, ok := goValue.([]map[string]any)
		if !ok || len(g) != len(r) {
			return []string{"changed " + path}
		}
		var out []string
		rows, _ := original.([]map[string]any)
		for i := range r {
			var before map[string]any
			if path == "/projects" || path == "/projects/bots" {
				id, _ := g[i]["id"].(string)
				for _, row := range rows {
					if id != "" && row["id"] == id {
						before = row
						break
					}
				}
			} else if i < len(rows) {
				before = rows[i]
			}
			out = append(out, goldenKeys(path, r[i], g[i], before)...)
		}
		return out
	}
	if !reflect.DeepEqual(rust, goValue) {
		return []string{"changed " + path}
	}
	return nil
}

func TestConfigWritesKeepEverythingRustKeeps(t *testing.T) {
	var cases struct {
		Ops   []string    `json:"ops"`
		Texts [][2]string `json:"texts"`
	}
	raw, err := os.ReadFile("testdata/rust_write_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	golden, err := os.ReadFile("testdata/rust_write_golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(golden), "\n"), "\n")
	if len(cases.Texts) < 30 || len(lines) != len(cases.Ops)*len(cases.Texts) {
		t.Fatalf("%d texts × %d ops, %d golden lines", len(cases.Texts), len(cases.Ops), len(lines))
	}
	total, same := 0, 0
	var full []string
	if err := json.Unmarshal([]byte(lines[len(cases.Ops)+slices.Index(cases.Ops, "herdr")]), &full); err != nil {
		t.Fatal(err)
	}
	defaults := map[string]any{"supervisor": nil, "panes": nil}
	for name, v := range goldenTree(t, full[0]) {
		if _, ok := defaults[name]; ok {
			defaults[name] = v
		}
	}
	for i, text := range cases.Texts {
		for j, op := range cases.Ops {
			var want any
			if err := json.Unmarshal([]byte(lines[i*len(cases.Ops)+j]), &want); err != nil {
				t.Fatal(err)
			}
			if w, ok := want.([]any); ok {
				want = w[0]
			}
			got, rust := goldenWrite(t, text[1], op), want.(string)
			name := text[0] + "/" + op
			total++
			if goldenShape(got) == goldenShape(rust) {
				same++
			}
			var diff []string
			if failed := strings.HasSuffix(rust, "_err"); failed || strings.HasSuffix(got, "_err") {
				if got != rust {
					t.Errorf("%s: rust %.40q, go %.40q", name, rust, got)
				}
				continue
			}
			if got != rust {
				diff = goldenDiff(t, defaults, text[1], op, rust, got)
			}
			known := goldenKnown[name]
			if text[0] == "policy_tables" && !slices.Contains([]string{"noop", "policy_clear", "policy_scalar", "project_del", "projects_clear"}, op) && got != text[1] {
				known = goldenHeaderComment
			}
			if !slices.Equal(diff, known) {
				t.Errorf("%s: want exactly the known differences %q, got %q", name, known, diff)
			}
		}
	}
	t.Logf("%d of %d writes are the same text", same, total)
	if total-same > 142 {
		t.Errorf("%d of %d writes are laid out differently from Rust", total-same, total)
	}
}

func goldenWrite(t *testing.T, text, op string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	failed := func(what string) string {
		if now, err := os.ReadFile(path); err != nil || string(now) != text {
			t.Errorf("a failed write changed the file (%v):\n%s", err, now)
		}
		return what
	}
	s, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		return failed("load_err")
	}
	if err := s.Update(context.Background(), func(c *config.Config) error { return applyGoldenOp(c, op) }); err != nil {
		return failed("update_err")
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
