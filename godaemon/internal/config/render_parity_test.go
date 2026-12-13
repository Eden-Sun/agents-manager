package config_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

var parityLayoutKept = map[string]string{
	"hand/bots_swap":             "rust rewrites the whole file when rows are reordered; go moves the blocks with their comments",
	"crlf/bots_swap":             "rust rewrites the whole file when rows are reordered; go moves the blocks with their comments",
	"empty_override/bots_swap":   "rust rewrites the whole file when rows are reordered; go moves the blocks with their comments",
	"two_projects/projects_swap": "rust rewrites the whole file when rows are reordered; go moves the blocks with their comments",
	"sections/codex_reset":       "go keeps the unknown key of an omitted [codex]; rust drops the table",
	"crlf/bots_clear":            "go keeps CRLF and edits the text in place, so `bots = []` follows the added keys",
}

var (
	parityDefaults = regexp.MustCompile(`(?m)\n?^\[(supervisor|panes)\]\n(?:[a-z_]+ = .*\n)+`)
	parityHeader   = regexp.MustCompile(`(?m)^[ \t]*(\[\[?)([^\]\n]*)(\]\]?)`)
	parityEmpty    = regexp.MustCompile(`(?m)^[ \t]*"?(projects|bots)"?[ \t]*=[ \t]*\[\]`)
	parityBare     = regexp.MustCompile(`^"([A-Za-z0-9_-]+)"$`)
)

func parityLayout(rust, goText string) (string, string) {
	rust = parityDefaults.ReplaceAllStringFunc(rust, func(block string) string {
		name := parityDefaults.FindStringSubmatch(block)[1]
		if strings.Contains(goText, "["+name+"]") {
			return block
		}
		return ""
	})
	canon := func(s string) string {
		s = parityHeader.ReplaceAllStringFunc(s, func(h string) string {
			m := parityHeader.FindStringSubmatch(h)
			keys := strings.Split(m[2], ".")
			for i, k := range keys {
				keys[i] = parityBare.ReplaceAllString(strings.TrimSpace(k), "$1")
			}
			return m[1] + strings.Join(keys, ".") + m[3]
		})
		return parityEmpty.ReplaceAllString(s, "$1 = []")
	}
	return canon(rust), canon(goText)
}

func TestConfigWritesLayOutTheFileLikeRust(t *testing.T) {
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
	kept := map[string]bool{}
	for i, text := range cases.Texts {
		for j, op := range cases.Ops {
			var want any
			if err := json.Unmarshal([]byte(lines[i*len(cases.Ops)+j]), &want); err != nil {
				t.Fatal(err)
			}
			if w, ok := want.([]any); ok {
				want = w[0]
			}
			rust, name := want.(string), text[0]+"/"+op
			if strings.HasSuffix(rust, "_err") {
				continue
			}
			got := goldenWrite(t, text[1], op)
			if strings.Contains(text[1], "\r\n") && rust != text[1] {
				if !strings.Contains(got, "\r\n") {
					t.Errorf("%s: the CRLF line endings were not kept", name)
				}
				got = strings.ReplaceAll(got, "\r\n", "\n")
			}
			r, g := parityLayout(rust, got)
			if _, ok := parityLayoutKept[name]; ok {
				kept[name] = r != g
				continue
			}
			if r != g {
				t.Errorf("%s: laid out differently from Rust:\nrust %q\n  go %q", name, r, g)
			}
		}
	}
	for name, why := range parityLayoutKept {
		if !kept[name] {
			t.Errorf("%s is listed as a kept difference (%s) but now matches Rust; drop it from the list", name, why)
		}
	}
}

func TestConfigWriteParityItems(t *testing.T) {
	const build = "[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n"
	const server = "[server]\nlisten = \"127.0.0.1:7788\"\nherdr_session = \"agents-manager\"\n\n"
	const project = "[[projects]]\nid = \"p\"\npath = \"/p\"\nlabel = \"p\"\nmode = \"parent_child\"\nhost = \"local\"\n\n"
	const worker = "[projects.role_policy.worker]\nn = 1\n\n"
	const bot = "[[projects.bots]]\nid = \"b\"\nname = \"b\"\nkind = \"claude\"\nmanager_use = true\nargs = []\nautostart = false\ninject_hooks = true\nauto_approve = true\n\n"
	saved := server + project + worker + bot + build
	worker0 := func(c *config.Config) map[string]any { return c.Projects[0].RolePolicy["worker"].(map[string]any) }
	omitted := func(section, key string) (string, string) {
		in := "[server]\nlisten = \"x:1\"\nherdr_session = \"agents-manager\"\n\n[" + section + "]\n" + key + "\n\n[" + section + ".extra]\nq = 1 # keep\n"
		want := "[server]\nlisten = \"x:1\"\nherdr_session = \"agents-manager\"\n\n[" + section + "]\n\n[" + section + ".extra]\nq = 1 # keep\n\n" +
			"[[projects]]\npath = \"/n\"\nlabel = \"n\"\nmode = \"parent_child\"\nhost = \"local\"\nbots = []\n\n" + build
		return in, want
	}
	resetOwned := func(c *config.Config) {
		d := config.DefaultConfig()
		c.Agents.UserTimeZone, c.Codex, c.Judge = nil, d.Codex, d.Judge
		c.Projects = append(c.Projects, config.NewProject("/n", "n"))
	}
	agentsIn, agentsWant := omitted("agents", `user_time_zone = "Asia/Tokyo"`)
	codexIn, codexWant := omitted("codex", "instant_interrupt = true")
	judgeIn, judgeWant := omitted("judge", "enabled = true")
	for _, tc := range []struct {
		name, in, want string
		edit           func(*config.Config)
	}{
		{"an unrelated edit leaves a Rust-saved file as it was", saved, strings.Replace(saved, "127.0.0.1:7788", "0.0.0.0:1", 1),
			func(c *config.Config) { c.Server.Listen = "0.0.0.0:1" }},
		{"an implicit role_policy that gains a key gets its header above its first subtable", saved,
			server + project + "[projects.role_policy]\nlead = \"x\"\n\n" + worker + bot + build,
			func(c *config.Config) { c.Projects[0].RolePolicy["lead"] = "x" }},
		{"a new subtable of an existing table lands right after that table, above the bots", saved,
			server + project + worker + "[projects.role_policy.worker.o]\nk = \"v\"\n\n" + bot + build,
			func(c *config.Config) { worker0(c)["o"] = map[string]any{"k": "v"} }},
		{"new array rows of an existing table land right after that table, above the bots", saved,
			server + project + worker + "[[projects.role_policy.worker.rows]]\nk = 1\n\n" + bot + build,
			func(c *config.Config) { worker0(c)["rows"] = []any{map[string]any{"k": int64(1)}} }},
		{"an explicit header stays empty when its last key goes and a subtable remains",
			server + strings.TrimSuffix(project, "\n") + "\nbots = []\n\n[projects.role_policy]\nlead = \"x\"\n\n" + worker + build,
			server + strings.TrimSuffix(project, "\n") + "\nbots = []\n\n[projects.role_policy]\n\n" + worker + build,
			func(c *config.Config) { delete(c.Projects[0].RolePolicy, "lead") }},
		{"an omitted [agents] keeps its unknown subtable in place", agentsIn, agentsWant, resetOwned},
		{"an omitted [codex] keeps its unknown subtable in place", codexIn, codexWant, resetOwned},
		{"an omitted [judge] keeps its unknown subtable in place", judgeIn, judgeWant, resetOwned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(tc.in), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			s, err := config.OpenShadowStore(ctx, path, localfs.New())
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Update(ctx, func(c *config.Config) error { tc.edit(c); return nil }); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("got\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}
