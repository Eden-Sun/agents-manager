package config_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func update(t *testing.T, path string, edit func(*config.Config) error) string {
	t.Helper()
	s := openStore(t, path)
	if err := s.Update(context.Background(), edit); err != nil {
		t.Fatalf("update: %v", err)
	}
	text := string(mustRead(t, path))
	got, err := config.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	fresh, _ := s.Get()
	if !reflect.DeepEqual(got, fresh) {
		t.Fatalf("reread differs from store:\n%s", text)
	}
	return text
}

func TestModelModeDefaultsAndPersists(t *testing.T) {
	path := scratch(t, "[agents]\ninstructions_file = \"~/rules.md\"\n")
	if c, _ := openStore(t, path).Get(); c.Agents.ModelMode != "claude" {
		t.Fatal(c.Agents.ModelMode)
	}
	text := update(t, path, func(c *config.Config) error { c.Agents.ModelMode = "claude_codex"; return nil })
	if !strings.Contains(text, "model_mode = \"claude_codex\"") {
		t.Fatal(text)
	}
	if _, err := config.Parse([]byte("[agents]\nmodel_mode = \"unknown\"")); err == nil {
		t.Fatal("unknown model_mode must not parse")
	}
}

func TestTimeZoneWriteKeepsCommentsUnknownKeysAndAgentProjects(t *testing.T) {
	seed := "# 手寫\n[agents]\ninstructions_file = '~/g.md' # 全域\nfuture_knob = 3\n\n[agents.projects]\n\"/srv/p\" = 'AGENTS.md'\n\n[future]\nx = 1\n"
	path := scratch(t, seed)
	tz := "Europe/Berlin"
	text := update(t, path, func(c *config.Config) error { c.Agents.UserTimeZone = &tz; return nil })
	want := "# 手寫\n[agents]\ninstructions_file = '~/g.md' # 全域\nfuture_knob = 3\nmodel_mode = \"claude\"\nuser_time_zone = \"Europe/Berlin\"\n\n[agents.projects]\n\"/srv/p\" = 'AGENTS.md'\n\n[future]\nx = 1\n\n[server]\nlisten = \"127.0.0.1:7788\"\nherdr_session = \"agents-manager\"\n"
	if text != want {
		t.Fatalf("got:\n%s\nwant:\n%s", text, want)
	}
}

func TestTimeZoneOnAFileWithoutAgentsAppendsTheSection(t *testing.T) {
	path := scratch(t, seedText)
	tz := "Asia/Tokyo"
	text := update(t, path, func(c *config.Config) error { c.Agents.UserTimeZone = &tz; return nil })
	want := "# mine\n[server]\nlisten = '127.0.0.1:9' # keep\nherdr_session = \"agents-manager\"\n\n[judge]\nmodel = 'x'  # not ours\n\n[agents]\nmodel_mode = \"claude\"\nuser_time_zone = \"Asia/Tokyo\"\n"
	if text != want {
		t.Fatal(text)
	}
}

func TestUpdatesSectionRoundTripsAndRemovedWhenEmpty(t *testing.T) {
	path := scratch(t, "[server]\nherdr_session = 's'\n\n[updates]\nauto = [\"codex\", \"claude\"] # 自動\n\n[judge]\nmodel = 'x'\n")
	text := update(t, path, func(c *config.Config) error { c.Updates.Auto = append(c.Updates.Auto, "grok"); return nil })
	if !strings.Contains(text, "auto = [\n    \"codex\",\n    \"claude\",\n    \"grok\",\n] # 自動\n") {
		t.Fatal(text)
	}
	text = update(t, path, func(c *config.Config) error { c.Updates.Auto = nil; return nil })
	if text != "[server]\nherdr_session = 's'\nlisten = \"127.0.0.1:7788\"\n\n[judge]\nmodel = 'x'\n" {
		t.Fatalf("%q", text)
	}
}

func TestASectionResetToItsDefaultIsRemovedNotKeptAsAnUnknownKey(t *testing.T) {
	path := scratch(t, "[codex]\ninstant_interrupt = true\n\n[[projects]]\npath = \"/tmp\"\nlabel = \"p\"\nid = \"01P\"\n")
	text := update(t, path, func(c *config.Config) error { c.Codex = config.CodexCfg{}; return nil })
	if strings.Contains(text, "instant_interrupt") || !strings.Contains(text, "[[projects]]") {
		t.Fatal(text)
	}
	text = update(t, path, func(c *config.Config) error { c.Claude.ExcludeDynamicSystemPrompt = false; return nil })
	if !strings.Contains(text, "[claude]\nexclude_dynamic_system_prompt = false\n") {
		t.Fatal(text)
	}
}

func TestFleetOperatorsAndAgentsResetRemoveTheTable(t *testing.T) {
	seed := "# mine\n[server]\nlisten = '127.0.0.1:9' # keep\nherdr_session = 'h'\n\n[judge]\nmodel = 'x'  # not ours\n"
	path := scratch(t, seed)
	update(t, path, func(c *config.Config) error { c.Agents.FleetOperators = []string{"01AGM"}; return nil })
	text := update(t, path, func(c *config.Config) error { c.Agents.FleetOperators = nil; return nil })
	if text != seed {
		t.Fatalf("%q", text)
	}
}

func TestAgentProjectsStayUnownedAndRefused(t *testing.T) {
	path := scratch(t, "[agents]\nmodel_mode = 'claude'\n")
	before := mustRead(t, path)
	err := openStore(t, path).Update(context.Background(), func(c *config.Config) error {
		c.Agents.Projects = map[string]config.AgentMdFiles{"/p": {"A.md"}}
		return nil
	})
	if !errors.Is(err, config.ErrUnportedRewrite) || string(mustRead(t, path)) != string(before) {
		t.Fatalf("err=%v", err)
	}
}

func TestOwnedSectionWriteIsAuditedAndUndoable(t *testing.T) {
	path := scratch(t, seedText)
	before := string(mustRead(t, path))
	s := openStore(t, path)
	h := &recordHooks{}
	s.SetHooks(h)
	tz := "UTC"
	c, err := s.Change(context.Background(), func(c *config.Config) error {
		c.Agents.UserTimeZone = &tz
		c.Updates.Auto = []string{"codex"}
		return nil
	})
	if err != nil || len(h.writes) != 1 {
		t.Fatalf("err=%v writes=%v", err, h.writes)
	}
	if err := s.Undo(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if got := string(mustRead(t, path)); got != before || len(h.writes) != 2 {
		t.Fatalf("writes=%v\n%s", h.writes, got)
	}
}

func TestUndoOfTimeZoneKeepsAConcurrentAutoUpdateEdit(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	tz := "UTC"
	c, err := s.Change(context.Background(), func(c *config.Config) error { c.Agents.UserTimeZone = &tz; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(context.Background(), func(c *config.Config) error { c.Updates.Auto = []string{"agy"}; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get()
	if got.Agents.UserTimeZone != nil || len(got.Updates.Auto) != 1 || got.Updates.Auto[0] != "agy" {
		t.Fatalf("%+v %+v", got.Agents, got.Updates)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}
