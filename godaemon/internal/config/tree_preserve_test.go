package config_test

import (
	"context"
	"io/fs"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const treeSeed = "[[projects]]\n" +
	"id = 'p1'\npath = '/p1'\nlabel = 'one'\n\n" +
	"[[projects.bots]]\nid = 'b1'\nname = 'w1'\nkind = 'claude'\n\n" +
	"# 覆寫設定\n[projects.bots.runtime_override]\n\n" +
	"[[projects]]\nid = 'p2'\npath = '/p2'\nlabel = 'two'\n\n" +
	"[agents.projects]\n'/p1' = []\n"

func TestConfigTreeKeepsEmptyArraysAndEmptyTables(t *testing.T) {
	cfg, err := config.Parse([]byte(treeSeed))
	if err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ {
		tree, err := config.Tree(cfg)
		if err != nil {
			t.Fatal(err)
		}
		agents, ok := tree["agents"].(map[string]any)
		if !ok {
			t.Fatalf("round %d: agents = %T", round, tree["agents"])
		}
		projects, ok := agents["projects"].(map[string]any)
		if !ok {
			t.Fatalf("round %d: agents.projects = %T", round, agents["projects"])
		}
		empty, ok := projects["/p1"].([]any)
		if !ok || len(empty) != 0 {
			t.Fatalf("round %d: agents.projects[/p1] = %#v, want the empty array kept", round, projects["/p1"])
		}
		list, ok := tree["projects"].([]any)
		if !ok || len(list) != 2 {
			t.Fatalf("round %d: projects = %#v", round, tree["projects"])
		}
		first, ok := list[0].(map[string]any)
		if !ok {
			t.Fatalf("round %d: project = %T", round, list[0])
		}
		bots, ok := first["bots"].([]any)
		if !ok || len(bots) != 1 {
			t.Fatalf("round %d: bots = %#v", round, first["bots"])
		}
		bot, ok := bots[0].(map[string]any)
		if !ok {
			t.Fatalf("round %d: bot = %T", round, bots[0])
		}
		override, ok := bot["runtime_override"].(map[string]any)
		if !ok || len(override) != 0 {
			t.Fatalf("round %d: runtime_override = %#v, want the empty table kept", round, bot["runtime_override"])
		}
		cfg, err = config.FromTree(tree)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestReorderingProjectsKeepsEmptyArraysTablesAndComments(t *testing.T) {
	path := scratch(t, treeSeed)
	s := openStore(t, path)
	ctx := context.Background()
	reordered := false
	_, err := s.Change(ctx, func(cfg *config.Config) error {
		tree, err := config.Tree(*cfg)
		if err != nil {
			return err
		}
		list, ok := tree["projects"].([]any)
		if !ok || len(list) != 2 {
			t.Fatalf("projects = %#v", tree["projects"])
		}
		tree["projects"] = []any{list[1], list[0]}
		next, err := config.FromTree(tree)
		if err != nil {
			return err
		}
		*cfg = next
		reordered = true
		return nil
	})
	if err != nil {
		t.Fatalf("reorder change: %v (reordered=%v)", err, reordered)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := `[[projects]]
id = 'p2'
path = '/p2'
label = 'two'
mode = "parent_child"
host = "local"
bots = []
[[projects]]
id = 'p1'
path = '/p1'
label = 'one'
mode = "parent_child"
host = "local"

[[projects.bots]]
id = 'b1'
name = 'w1'
kind = 'claude'
manager_use = true
args = []
autostart = false
inject_hooks = true
auto_approve = true

# 覆寫設定
[projects.bots.runtime_override]

[agents]
model_mode = "claude"

[agents.projects]
'/p1' = []
[server]
listen = "127.0.0.1:7788"
herdr_session = "agents-manager"

[build]
max_concurrent = 2
cargo_jobs = 2
test_threads = 8
lease_ttl_secs = 180
`
	if string(raw) != want {
		t.Fatalf("file:\n%s\nwant:\n%s", raw, want)
	}
}

type flipOnWriteFS struct {
	ports.LocalFS
	path    string
	once    sync.Once
	flipped []byte
	armed   bool
}

func (f *flipOnWriteFS) flip() {
	if !f.armed {
		return
	}
	f.once.Do(func() { _ = os.WriteFile(f.path, f.flipped, 0o600) })
}

func (f *flipOnWriteFS) WriteFileAtomic(ctx context.Context, p string, data []byte, mode fs.FileMode) error {
	if samePathForTest(p, f.path) {
		f.flip()
	}
	return f.LocalFS.WriteFileAtomic(ctx, p, data, mode)
}

func (f *flipOnWriteFS) WriteFileAtomicChecked(ctx context.Context, p string, data []byte, mode fs.FileMode, beforeRename func() error) error {
	if samePathForTest(p, f.path) {
		f.flip()
	}
	return f.LocalFS.WriteFileAtomicChecked(ctx, p, data, mode, beforeRename)
}

func TestUndoRestoreDoesNotOverwriteAUserEditThatLandsDuringTheWrite(t *testing.T) {
	path := scratch(t, seedText)
	flipped := []byte("user = 'edit'\n")
	fs := &flipOnWriteFS{LocalFS: localfs.New(), path: path, flipped: flipped}
	s, err := config.OpenShadowStore(context.Background(), path, fs)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c, err := s.Change(ctx, setHerdr("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	fs.armed = true
	_ = s.Undo(ctx, c)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) == seedText {
		t.Fatal("undo restored the base text over a user edit that landed during the write")
	}
	if !strings.Contains(string(raw), "user = 'edit'") {
		t.Fatalf("the user edit did not survive undo:\n%s", raw)
	}
}

func TestParseNormalizesCRLFInsideMultilineStringsOnly(t *testing.T) {
	text := "[[projects]]\r\n" +
		"id = 'p1'\r\npath = '/p'\r\nlabel = \"a\\rb\"\r\n\r\n" +
		"[[projects.bots]]\r\nid = 'b1'\r\nname = 'w1'\r\nkind = 'claude'\r\n" +
		"persona = \"\"\"first\r\nsecond\"\"\"\r\n\r\n" +
		"[[projects.bots]]\r\nid = 'b2'\r\nname = 'w2'\r\nkind = 'claude'\r\n" +
		"persona = '''one\r\ntwo'''\r\n"
	cfg, err := config.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Projects) != 1 || len(cfg.Projects[0].Bots) != 2 {
		t.Fatalf("projects = %+v", cfg.Projects)
	}
	if got := cfg.Projects[0].Bots[0].Persona; got == nil || *got != "first\nsecond" {
		t.Fatalf("basic multiline persona = %q, want LF-normalized", optStr(cfg.Projects[0].Bots[0].Persona))
	}
	if got := cfg.Projects[0].Bots[1].Persona; got == nil || *got != "one\ntwo" {
		t.Fatalf("literal multiline persona = %q, want LF-normalized", optStr(cfg.Projects[0].Bots[1].Persona))
	}
	if cfg.Projects[0].Label != "a\rb" {
		t.Fatalf("single-line escaped CR changed: %q", cfg.Projects[0].Label)
	}
}

func optStr(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func TestLegacyVoiceOutputDoesNotInterfereWithSavingSettings(t *testing.T) {
	path := scratch(t, treeSeed+`
[openai_api]
enabled = true
key_file = "/example/key"
[openai_api.voice_output]
enabled = true
model = "tts-1"
voice = "coral"
speed = 1.2
[openai_api.voice_input]
provider = "gemini"
language = "en"
[openai_api.api_bot]
total_cap_usd = 8.5
`)
	store := openStore(t, path)
	_, err := store.Change(t.Context(), func(c *config.Config) error {
		c.OpenAIAPI.VoiceInput.Language = "auto"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	o := cfg.OpenAIAPI
	if !o.Enabled || o.KeyFile != "/example/key" || o.VoiceInput.Provider != "gemini" || o.VoiceInput.Language != "auto" || o.APIBot.TotalCapUSD == nil || *o.APIBot.TotalCapUSD != 8.5 || len(cfg.Projects) != 2 || !strings.Contains(string(raw), "[openai_api.voice_output]") {
		t.Fatalf("unexpected config after save: %s", raw)
	}
}
