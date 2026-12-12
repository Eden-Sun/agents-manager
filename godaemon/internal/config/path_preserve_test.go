package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

const namedTables = `
[server]
herdr_session = "before"

[[identities]]
name = "tester"
kind = "claude"

[identities.env]
"K.x" = "fake-identity"

[[projects]]
id = "p"
path = "/tmp/example"
label = "Example"

[[projects.bots]]
id = "b"
name = "tester"
kind = "claude"

[projects.bots.env]
"K.x" = "fake-bot"

[agents.projects]
"/tmp/example.v1 # title" = ["AGENTS.md"]

[claude_api.uses."name.v1 # title"]
model = "fake-use"

[claude_api.groups."name.v1 # title"]
model = "fake-group"
`

func canonicalPathFixture(t *testing.T, raw string) string {
	t.Helper()
	c, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	text, err := ownedText(c, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func writePathFixture(t *testing.T, before, want string, edit func(*Config) error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := OpenShadowStore(ctx, path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(ctx, edit); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != want {
		t.Fatalf("write did not preserve the file:\n got %q\nwant %q", out, want)
	}
}

func TestConfigWriteKeepsQuotedKeyPaths(t *testing.T) {
	before := canonicalPathFixture(t, namedTables)
	before = strings.NewReplacer(
		`"K.x" = "fake-identity"`, `'K.x' = 'fake-identity' # identity`,
		`"K.x" = "fake-bot"`, `'K.x' = 'fake-bot' # bot`,
		`"/tmp/example.v1 # title"`, `'/tmp/example.v1 # title'`,
		`"name.v1 # title"`, `'name.v1 # title'`,
	).Replace(before)
	before = "# keep the user layout\n'server.herdr_session' = 'unknown key'\n" + before
	want := strings.Replace(before, `herdr_session = "before"`, `herdr_session = "after"`, 1)
	writePathFixture(t, before, want, func(c *Config) error {
		c.Server.HerdrSession = "after"
		return nil
	})
}

func TestConfigWriteChangesQuotedMapKeysInPlace(t *testing.T) {
	base := "# user settings\nfuture = 'keep'\n" + canonicalPathFixture(t, namedTables)
	for _, tc := range []struct {
		name, line string
		edit       func(*Config)
	}{
		{"identity_env", `"K.x" = "fake-identity"`, func(c *Config) { c.Identities[0].Env["K.x"] = "changed" }},
		{"bot_env", `"K.x" = "fake-bot"`, func(c *Config) { c.Projects[0].Bots[0].Env["K.x"] = "changed" }},
		{"agents_projects", `"/tmp/example.v1 # title" = ["AGENTS.md"]`, func(c *Config) {
			c.Agents.Projects["/tmp/example.v1 # title"] = AgentMdFiles{"changed"}
		}},
		{"claude_uses", `model = "fake-use"`, func(c *Config) {
			use := c.ClaudeAPI.Uses["name.v1 # title"]
			use.Model = "changed"
			c.ClaudeAPI.Uses["name.v1 # title"] = use
		}},
		{"claude_groups", `model = "fake-group"`, func(c *Config) {
			group := c.ClaudeAPI.Groups["name.v1 # title"]
			group.Model = "changed"
			c.ClaudeAPI.Groups["name.v1 # title"] = group
		}},
	} {
		for _, layout := range []struct{ name, prefix string }{{"crlf_tables", ""}, {"dotted_entries", "future_tree.flag = true # keep\n"}} {
			t.Run(tc.name+"/"+layout.name, func(t *testing.T) {
				if !strings.Contains(base, tc.line) {
					t.Fatalf("fixture is missing %q", tc.line)
				}
				before := layout.prefix + strings.Replace(base, tc.line, tc.line+" # keep layout", 1)
				if layout.name == "crlf_tables" {
					before = strings.ReplaceAll(before, "\n", "\r\n")
				}
				key, _, _ := strings.Cut(tc.line, " = ")
				value := `"changed"`
				if tc.name == "agents_projects" {
					value = `["changed"]`
				}
				want := strings.Replace(before, tc.line, key+" = "+value, 1)
				writePathFixture(t, before, want, func(c *Config) error {
					tc.edit(c)
					return nil
				})
			})
		}
	}
}

func TestConfigWriteKeepsRolePolicyHeaderWithOnlySubtables(t *testing.T) {
	before := canonicalPathFixture(t, `
[server]
herdr_session = "before"

[[projects]]
id = "p"
path = "/tmp/example"
label = "Example"

[projects.role_policy.worker]
limit = 3
`)
	before = strings.Replace(before, "[projects.role_policy.worker]", "[projects.role_policy] # keep policy header\n\n[projects.role_policy.worker]", 1)
	want := strings.Replace(before, `herdr_session = "before"`, `herdr_session = "after"`, 1)
	writePathFixture(t, before, want, func(c *Config) error {
		c.Server.HerdrSession = "after"
		return nil
	})
}

func TestConfigWriteKeepsDottedAndNestedArrayTablesDistinct(t *testing.T) {
	before := canonicalPathFixture(t, `
[[projects]]
id = "p"
path = "/tmp/example"
label = "Example"

[[projects.role_policy."worker.primary"]]
id = "same"
limit = 3

[[projects.role_policy.worker.primary]]
id = "same"
limit = 7
`)
	head, nested, ok := strings.Cut(before, "[[projects.role_policy.worker.primary]]")
	nested, literal, found := strings.Cut(nested, `[[projects.role_policy."worker.primary"]]`)
	if !ok || !found {
		t.Fatal("fixture must contain both array tables")
	}
	before = head + `[[projects.role_policy."worker.primary"]]` + literal + "\n[[projects.role_policy.worker.primary]]" + nested
	before = strings.Replace(before, "limit = 3", "limit = 3 # literal", 1)
	before = strings.Replace(before, "limit = 7", "limit = 7 # nested", 1)
	before = strings.ReplaceAll(before, "\n", "\r\n")
	want := strings.Replace(before, "limit = 3", "limit = 5", 1)
	writePathFixture(t, before, want, func(c *Config) error {
		rows := c.Projects[0].RolePolicy["worker.primary"].([]any)
		rows[0].(map[string]any)["limit"] = int64(5)
		return nil
	})
}
