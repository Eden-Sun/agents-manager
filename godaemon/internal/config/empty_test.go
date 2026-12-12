package config_test

import (
	"context"
	"reflect"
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
		want := "projects = []\n[server]\nlisten = \"b\"  # mine\nherdr_session = \"agents-manager\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n"
		if text != want {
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

const jsonShaped = "[server]\nlisten = '127.0.0.1:9'\n\n[[projects]]\nid = 'p1'\npath = '/p'\nlabel = 'p'\nmode = 'expert'\n\n[projects.role_policy.manager]\ntools = []\n\n[[projects.bots]]\nid = 'b1'\nname = 'w'\nkind = 'claude'\n\n[projects.bots.runtime_override]\nskip = []\n"

func TestEmptyValuesInsideJSONShapedFieldsAreDataNotDefaults(t *testing.T) {
	path := scratch(t, jsonShaped)
	text := write(t, path, func(c *config.Config) error { c.Server.Listen = "b"; return nil })
	if !strings.Contains(text, "tools = []") || !strings.Contains(text, "skip = []") {
		t.Fatalf("an unrelated write keeps them:\n%s", text)
	}
}

func TestUndoKeepsEmptyValuesInsideJSONShapedFields(t *testing.T) {
	path := scratch(t, jsonShaped)
	s := openStore(t, path)
	tz := "UTC"
	c, err := s.Change(context.Background(), func(c *config.Config) error { c.Agents.UserTimeZone = &tz; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(context.Background(), func(c *config.Config) error { c.Server.Listen = "b"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	text := string(mustRead(t, path))
	if !strings.Contains(text, "tools = []") || !strings.Contains(text, "skip = []") || strings.Contains(text, "user_time_zone") || !strings.Contains(text, "listen = \"b\"") {
		t.Fatalf("undo of an unrelated change dropped data:\n%s", text)
	}
}

func TestUndoOfRemovingTheLastEntryRestoresItNextToALaterEdit(t *testing.T) {
	path := scratch(t, "[server]\nlisten = 'a'\n\n[judge]\nprojects = ['p1']\n\n[updates]\nauto = ['codex']\n")
	s := openStore(t, path)
	c, err := s.Change(context.Background(), func(c *config.Config) error {
		c.Judge.Projects, c.Updates.Auto = c.Judge.Projects[:0], []string{}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(context.Background(), func(c *config.Config) error { c.Server.Listen = "b"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get()
	if got.Server.Listen != "b" || len(got.Judge.Projects) != 1 || got.Judge.Projects[0] != "p1" || len(got.Updates.Auto) != 1 || got.Updates.Auto[0] != "codex" {
		t.Fatalf("%+v %+v %+v", got.Server, got.Judge, got.Updates)
	}
	reread, err := config.Parse(mustRead(t, path))
	if err != nil || !config.Equal(reread, got) {
		t.Fatalf("file and store disagree: %v\n%s", err, mustRead(t, path))
	}
}

func TestEqualSeesEveryConfigField(t *testing.T) {
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type, string)
	walk = func(ty reflect.Type, path string) {
		if seen[ty] {
			return
		}
		seen[ty] = true
		if k := ty.Kind(); k == reflect.Pointer || k == reflect.Slice || k == reflect.Map || k == reflect.Array {
			walk(ty.Elem(), path)
		} else if k == reflect.Struct {
			for i := 0; i < ty.NumField(); i++ {
				f := ty.Field(i)
				if !f.IsExported() {
					t.Errorf("%s.%s is unexported: config.Equal would skip it", path, f.Name)
				}
				walk(f.Type, path+"."+f.Name)
			}
		}
	}
	walk(reflect.TypeOf(config.Config{}), "Config")
}

func TestAnEmptyMapInAnUnownedSectionDoesNotCountAsAnEdit(t *testing.T) {
	path := scratch(t, "[server]\nlisten = 'a'\n")
	text := write(t, path, func(c *config.Config) error {
		c.Server.Listen, c.Agents.Projects = "b", map[string]config.AgentMdFiles{}
		return nil
	})
	if text != "projects = []\n[server]\nlisten = \"b\"\nherdr_session = \"agents-manager\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n" {
		t.Fatalf("%q", text)
	}
}
