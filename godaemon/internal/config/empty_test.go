package config_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func write(t *testing.T, path string, edit func(*config.Config) error) string {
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
	if !config.Equal(got, fresh) {
		t.Fatalf("reread differs from store:\n%s", text)
	}
	return text
}

func TestAHandWrittenEmptyArrayIsTheDefaultAndDoesNotBlockWrites(t *testing.T) {
	for _, section := range []string{
		"[judge]\nprojects = []\n",
		"[release_triage]\nproject_ids = []\n",
		"[agents]\nfleet_operators = []\n",
		"[updates]\nauto = []\n",
	} {
		path := scratch(t, "[server]\nlisten = 'a'  # mine\n\n"+section)
		text := write(t, path, func(c *config.Config) error { c.Server.Listen = "b"; return nil })
		if !strings.Contains(text, "listen = \"b\"  # mine") {
			t.Fatalf("%s: the unrelated write must land:\n%s", section, text)
		}
		if strings.Contains(text, "= []") || strings.Contains(text, strings.SplitN(section, "\n", 2)[0]) {
			t.Fatalf("%s: an empty array is the default and its section goes away like in Rust:\n%s", section, text)
		}
	}
}

func TestRemovingTheLastEntryToAnEmptySliceWrites(t *testing.T) {
	for _, c := range []struct {
		seed, header string
		edit         func(*config.Config)
	}{
		{"[judge]\nprojects = ['p1']\n", "[judge]", func(c *config.Config) { c.Judge.Projects = c.Judge.Projects[:0] }},
		{"[updates]\nauto = ['codex']\n", "[updates]", func(c *config.Config) { c.Updates.Auto = []string{} }},
		{"[agents]\nfleet_operators = ['01B']\n", "[agents]", func(c *config.Config) { c.Agents.FleetOperators = c.Agents.FleetOperators[1:] }},
		{"[release_triage]\nproject_ids = ['01P']\n", "[release_triage]", func(c *config.Config) { c.ReleaseTriage.ProjectIDs = c.ReleaseTriage.ProjectIDs[:0] }},
	} {
		path := scratch(t, "[server]\nlisten = 'a'\n\n"+c.seed)
		text := write(t, path, func(cfg *config.Config) error { c.edit(cfg); return nil })
		if strings.Contains(text, c.header) {
			t.Fatalf("%s: removing the last entry returns the section to its default:\n%s", c.header, text)
		}
	}
}

func TestAnEmptySliceEditIsANoOp(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	c, err := s.Change(context.Background(), func(c *config.Config) error {
		c.Judge.Projects, c.Updates.Auto, c.Agents.FleetOperators = []string{}, []string{}, []string{}
		return nil
	})
	if err != nil || c.Written != nil {
		t.Fatalf("an empty slice equals the default; nothing to write: %+v %v", c, err)
	}
	if string(mustRead(t, path)) != seedText {
		t.Fatal("file changed")
	}
}

func TestDefaultCodexAndClaudeSectionsAreNotWrittenAndRoundTrip(t *testing.T) {
	path := scratch(t, "[server]\nlisten = 'a'\n")
	text := write(t, path, func(c *config.Config) error { c.Server.Listen = "b"; return nil })
	if strings.Contains(text, "[codex]") || strings.Contains(text, "[claude]") {
		t.Fatalf("defaults stay out of the file:\n%s", text)
	}
	for _, c := range []struct {
		edit func(*config.Config)
		want string
	}{
		{func(c *config.Config) { c.Codex.InstantInterrupt = true }, "[codex]\ninstant_interrupt = true\nstop_hook = false\n"},
		{func(c *config.Config) { c.Codex = config.CodexCfg{StopHook: true} }, "[codex]\ninstant_interrupt = false\nstop_hook = true\n"},
		{func(c *config.Config) { c.Claude.ExcludeDynamicSystemPrompt = false }, "[claude]\nexclude_dynamic_system_prompt = false\n"},
	} {
		path := scratch(t, "[server]\nlisten = 'a'\n")
		text := write(t, path, func(cfg *config.Config) error { c.edit(cfg); return nil })
		if !strings.Contains(text, c.want) {
			t.Fatalf("want %q in:\n%s", c.want, text)
		}
	}
	path = scratch(t, "[server]\nlisten = 'a'\n\n[codex]\nstop_hook = true\n")
	text = write(t, path, func(c *config.Config) error { c.Codex.StopHook = false; return nil })
	if strings.Contains(text, "[codex]") {
		t.Fatalf("turning the switch back off returns the section to its default:\n%s", text)
	}
}
