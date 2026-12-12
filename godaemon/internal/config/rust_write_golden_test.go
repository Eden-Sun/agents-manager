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

var goldenKnown = map[string]string{
	"dotted_in_row/env_set":  "Owned splits env key names on dots, so the whole file is rewritten",
	"override_table/env_set": "Owned splits env key names on dots, so the whole file is rewritten",
}

const goldenHeaderComment = "the comment on a [projects.role_policy] header that only holds tables is dropped"

var (
	goldenDefaults = regexp.MustCompile(`(?m)^\[(?:supervisor|panes)\]\n(?:[a-z_]+ = .*\n)+`)
	goldenHeader   = regexp.MustCompile(`(?m)^(\[+[^\]\n]*?) (\]+)`)
	goldenBlank    = regexp.MustCompile(`\n+`)
)

func goldenShape(s string) string {
	s = goldenHeader.ReplaceAllString(goldenDefaults.ReplaceAllString(s, ""), "$1$2")
	return strings.TrimSpace(goldenBlank.ReplaceAllString(s, "\n"))
}

func goldenLost(rust, goText string) []string {
	var lost []string
	r, errR := config.Parse([]byte(rust))
	g, errG := config.Parse([]byte(goText))
	if errR != nil || errG != nil || !config.Equal(r, g) {
		return []string{"the two files do not mean the same"}
	}
	for _, line := range strings.Split(rust, "\n") {
		if i := strings.Index(line, "#"); i >= 0 && !strings.Contains(goText, strings.TrimSpace(line[i:])) {
			lost = append(lost, line[i:])
		}
	}
	var rt, gt map[string]any
	if toml.Unmarshal([]byte(rust), &rt) != nil || toml.Unmarshal([]byte(goText), &gt) != nil {
		return append(lost, "unreadable")
	}
	delete(rt, "supervisor")
	delete(rt, "panes")
	return append(lost, goldenMissing(rt, gt, "")...)
}

func goldenMissing(rust, goValue any, path string) []string {
	switch r := rust.(type) {
	case map[string]any:
		g, ok := goValue.(map[string]any)
		if !ok {
			return []string{path}
		}
		var out []string
		for k, v := range r {
			out = append(out, goldenMissing(v, g[k], path+"/"+k)...)
		}
		return out
	case []map[string]any:
		g, ok := goValue.([]map[string]any)
		if !ok || len(g) != len(r) {
			return []string{path}
		}
		var out []string
		for i := range r {
			out = append(out, goldenMissing(r[i], g[i], path)...)
		}
		return out
	}
	if !reflect.DeepEqual(rust, goValue) {
		return []string{path}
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
			total++
			if goldenShape(got) == goldenShape(rust) {
				same++
				continue
			}
			name := text[0] + "/" + op
			reason := goldenKnown[name]
			if text[0] == "policy_tables" && !slices.Contains([]string{"policy_scalar", "project_del", "projects_clear"}, op) {
				reason = goldenHeaderComment
			}
			lost := goldenLost(rust, got)
			switch {
			case len(lost) == 0 && reason != "":
				t.Errorf("%s is fixed (%s): take it off the known list", name, reason)
			case len(lost) > 0 && reason == "":
				t.Errorf("%s lost %q\n--- rust\n%s\n--- go\n%s", name, lost, rust, got)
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
	s, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		return "load_err"
	}
	if err := s.Update(context.Background(), func(c *config.Config) error { return applyGoldenOp(c, op) }); err != nil {
		return "update_err"
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
