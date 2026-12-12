package config_test

import (
	"context"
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
	want := "projects = []\n# 手寫\n[agents]\ninstructions_file = '~/g.md' # 全域\nfuture_knob = 3\nmodel_mode = \"claude\"\nuser_time_zone = \"Europe/Berlin\"\n\n[agents.projects]\n\"/srv/p\" = 'AGENTS.md'\n\n[future]\nx = 1\n\n[server]\nlisten = \"127.0.0.1:7788\"\nherdr_session = \"agents-manager\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n"
	if text != want {
		t.Fatalf("got:\n%s\nwant:\n%s", text, want)
	}
}

func TestTimeZoneOnAFileWithoutAgentsAppendsTheSection(t *testing.T) {
	path := scratch(t, seedText)
	tz := "Asia/Tokyo"
	text := update(t, path, func(c *config.Config) error { c.Agents.UserTimeZone = &tz; return nil })
	want := "projects = []\n# mine\n[server]\nlisten = '127.0.0.1:9' # keep\nherdr_session = \"agents-manager\"\n\n[claude_api]\nenabled = true  # not ours\nkey_file = \"~/.config/agents-manager/anthropic-api-key\"\nendpoint = \"https://api.anthropic.com/v1/messages\"\ntimeout_ms = 60000\nconsole_balance_enabled = true\nconsole_balance_interval_minutes = 30\nconsole_state_file = \"~/.config/agents-manager/claude-console-state.json\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n\n[agents]\nmodel_mode = \"claude\"\nuser_time_zone = \"Asia/Tokyo\"\n"
	if text != want {
		t.Fatal(text)
	}
}

func TestUpdatesSectionRoundTripsAndRemovedWhenEmpty(t *testing.T) {
	path := scratch(t, "[server]\nherdr_session = 's'\n\n[updates]\nauto = [\"codex\", \"claude\"] # 自動\n\n[claude_api]\nenabled = true\n")
	text := update(t, path, func(c *config.Config) error { c.Updates.Auto = append(c.Updates.Auto, "grok"); return nil })
	if !strings.Contains(text, "auto = [\n    \"codex\",\n    \"claude\",\n    \"grok\",\n] # 自動\n") {
		t.Fatal(text)
	}
	text = update(t, path, func(c *config.Config) error { c.Updates.Auto = nil; return nil })
	if text != "projects = []\n[server]\nherdr_session = 's'\nlisten = \"127.0.0.1:7788\"\n\n[claude_api]\nenabled = true\nkey_file = \"~/.config/agents-manager/anthropic-api-key\"\nendpoint = \"https://api.anthropic.com/v1/messages\"\ntimeout_ms = 60000\nconsole_balance_enabled = true\nconsole_balance_interval_minutes = 30\nconsole_state_file = \"~/.config/agents-manager/claude-console-state.json\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n" {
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
	seed := "# mine\n[server]\nlisten = '127.0.0.1:9' # keep\nherdr_session = 'h'\n\n[claude_api]\nenabled = true  # not ours\n"
	path := scratch(t, seed)
	update(t, path, func(c *config.Config) error { c.Agents.FleetOperators = []string{"01AGM"}; return nil })
	text := update(t, path, func(c *config.Config) error { c.Agents.FleetOperators = nil; return nil })
	want := "projects = []\n# mine\n[server]\nlisten = '127.0.0.1:9' # keep\nherdr_session = 'h'\n\n[claude_api]\nenabled = true  # not ours\nkey_file = \"~/.config/agents-manager/anthropic-api-key\"\nendpoint = \"https://api.anthropic.com/v1/messages\"\ntimeout_ms = 60000\nconsole_balance_enabled = true\nconsole_balance_interval_minutes = 30\nconsole_state_file = \"~/.config/agents-manager/claude-console-state.json\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n"
	if text != want {
		t.Fatalf("%q", text)
	}
}

func TestAgentProjectsAreOwnedAndKeepTheirShape(t *testing.T) {
	seed := "# 手寫說明\n[agents]\nmodel_mode = 'claude'\n\n[agents.projects]\n\"/p\" = 'A.md'\n\"/q\" = [\"B.md\", \"C.md\"]\n"
	path := scratch(t, seed)
	text := update(t, path, func(c *config.Config) error {
		c.Agents.Projects["/p"] = config.AgentMdFiles{"/p2/A.md"}
		return nil
	})
	if !strings.Contains(text, "# 手寫說明") || !strings.Contains(text, `"/p" = "/p2/A.md"`) || strings.Contains(text, `"/p" = [`) {
		t.Fatalf("one-form must stay one-form after a path rewrite:\n%s", text)
	}
	if !strings.Contains(text, `"/q" =`) || strings.Contains(text, `"/q" = "B.md"`) {
		t.Fatalf("many-form must stay many-form:\n%s", text)
	}
	got, err := config.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Agents.Projects["/p"], config.AgentMdFiles{"/p2/A.md"}) || !reflect.DeepEqual(got.Agents.Projects["/q"], config.AgentMdFiles{"B.md", "C.md"}) {
		t.Fatalf("projects=%v", got.Agents.Projects)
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

func TestJudgeEditFillsEveryFieldLikeRustAndResetRemovesIt(t *testing.T) {
	path := scratch(t, "[server]\nlisten = 'a'\nherdr_session = 'h'\n\n[judge]\nmodel = 'x' # 手改\n")
	text := update(t, path, func(c *config.Config) error { c.Judge.Enabled = true; return nil })
	want := "projects = []\n[server]\nlisten = 'a'\nherdr_session = 'h'\n\n[judge]\nmodel = 'x' # 手改\nenabled = true\nkey_file = \"~/.config/typesafe/api-key\"\nendpoint = \"https://api.typesafe.ai/v1/systemone\"\ntimeout_ms = 3000\nmax_per_hour = 60\ntranslate_min_probability = 0.5\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n"
	if text != want {
		t.Fatalf("got:\n%s\nwant:\n%s", text, want)
	}
	text = update(t, path, func(c *config.Config) error { c.Judge = config.DefaultConfig().Judge; return nil })
	if text != "projects = []\n[server]\nlisten = 'a'\nherdr_session = 'h'\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n" {
		t.Fatalf("%q", text)
	}
}

func TestJudgeHeaderAtEOFWithoutNewlineCanBeEnabledLikeRust(t *testing.T) {
	seed := "[server]\nlisten = '127.0.0.1:7788'\nherdr_session = \"agents-manager\"\n\n[[projects]]\nid = \"p1\"\nlabel = \"x\"\npath = \"/srv/p\"\nmode = \"parent_child\"\nhost = \"local\"\nbots = []\n\n[supervisor]\nnotify_interval_secs = 600\nnotify_ack_deadline_secs = 1800\nnotify_max_attempts = 5\nhost_disconnected_secs = 120\nbot_stopped_secs = 300\nassignment_stalled_secs = 7200\nassignment_queue_wait_secs = 1800\nresponder_batch_secs = 15\nresponder_max_backoff_secs = 300\n\n[panes]\nidle_close_secs = 21600\nscratch_name = \"scratch\"\nclose_log_lines = 20\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n\n[judge]"
	path := scratch(t, seed)
	text := update(t, path, func(c *config.Config) error { c.Judge.Enabled = true; return nil })
	if want := seed + "\nenabled = true\nkey_file = \"~/.config/typesafe/api-key\"\nendpoint = \"https://api.typesafe.ai/v1/systemone\"\nmodel = \"jev-1.14.0\"\ntimeout_ms = 3000\nmax_per_hour = 60\ntranslate_min_probability = 0.5\n"; text != want {
		t.Fatalf("got  %q\nwant %q", text, want)
	}
}

func TestReleaseTriageKeepsGhBinAndProjectIDs(t *testing.T) {
	seed := "[server]\nlisten = 'a'\nherdr_session = 'h'\n\n[release_triage]\npublish = false\ngh_bin = '/opt/gh' # 自己的 gh\nproject_ids = ['01P']\n"
	path := scratch(t, seed)
	repo := "o/r"
	text := update(t, path, func(c *config.Config) error { c.ReleaseTriage.Publish, c.ReleaseTriage.Repo = true, &repo; return nil })
	want := "projects = []\n[server]\nlisten = 'a'\nherdr_session = 'h'\n\n[release_triage]\npublish = true\ngh_bin = '/opt/gh' # 自己的 gh\nproject_ids = [\"01P\"]\nrepo = \"o/r\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n"
	if text != want {
		t.Fatalf("got:\n%s\nwant:\n%s", text, want)
	}
	text = update(t, path, func(c *config.Config) error { c.ReleaseTriage = config.ReleaseTriageCfg{}; return nil })
	if text != "projects = []\n[server]\nlisten = 'a'\nherdr_session = 'h'\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n" {
		t.Fatalf("%q", text)
	}
}

func TestAgentsHeaderGoesAboveAnExistingAgentsProjectsTable(t *testing.T) {
	cases := []struct{ seed, want string }{
		{
			"[agents.projects]\n\"/srv/p\" = 'AGENTS.md'\n",
			"\n[agents]\nmodel_mode = \"claude\"\n[agents.projects]\n\"/srv/p\" = 'AGENTS.md'\n\n[server]\nlisten = \"127.0.0.1:9999\"\nherdr_session = \"agents-manager\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n",
		},
		{
			"# c\n[agents.projects]\n\"/srv/p\" = 'AGENTS.md'\n\n[server]\nlisten = \"a\"\n",
			"\n[agents]\nmodel_mode = \"claude\"\n# c\n[agents.projects]\n\"/srv/p\" = 'AGENTS.md'\n\n[server]\nlisten = \"127.0.0.1:9999\"\nherdr_session = \"agents-manager\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n",
		},
		{
			"['agents.extra']\nq = 1\n\n# c\n[agents.projects]\n\"/srv/p\" = 'AGENTS.md'\n",
			"['agents.extra']\nq = 1\n\n[agents]\nmodel_mode = \"claude\"\n\n# c\n[agents.projects]\n\"/srv/p\" = 'AGENTS.md'\n\n[server]\nlisten = \"127.0.0.1:9999\"\nherdr_session = \"agents-manager\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n",
		},
	}
	for _, c := range cases {
		path := scratch(t, c.seed)
		text := update(t, path, func(c *config.Config) error { c.Server.Listen = "127.0.0.1:9999"; return nil })
		if want := "projects = []\n" + c.want; text != want {
			t.Errorf("seed %q\ngot:\n%q\nwant:\n%q", c.seed, text, want)
		}
	}
}

func TestJudgeKeysStayInJudgeWhenAgentsHeaderIsInsertedRightAfterIt(t *testing.T) {
	path := scratch(t, "[judge]\nmodel = 'x'\n\n[agents.projects]\n\"/srv/p\" = 'AGENTS.md'\n")
	text := update(t, path, func(c *config.Config) error { c.Judge.Enabled = true; return nil })
	c, err := config.Parse([]byte(text))
	if err != nil || !c.Judge.Enabled || c.Judge.Model != "x" || !reflect.DeepEqual(c.Agents.Projects["/srv/p"], config.AgentMdFiles{"AGENTS.md"}) {
		t.Fatalf("%v %+v\n%s", err, c.Judge, text)
	}
	want := "projects = []\n[judge]\nmodel = 'x'\nenabled = true\n"
	if !strings.HasPrefix(text, want) || !strings.Contains(text, "translate_min_probability = 0.5\n\n[agents]\nmodel_mode = \"claude\"\n\n[agents.projects]\n\"/srv/p\" = 'AGENTS.md'\n\n[server]\n") {
		t.Fatalf("%q", text)
	}
}

func TestServerFollowsProjectsWithoutBlankLineLikeRust(t *testing.T) {
	old := "[[projects]]\nid = \"p1\"\nlabel = \"x\"\npath = \"/srv/p\"\n"
	path := scratch(t, old)
	text := update(t, path, func(c *config.Config) error { c.Server.Listen = "0.0.0.0:1"; return nil })
	want := old + "mode = \"parent_child\"\nhost = \"local\"\nbots = []\n[server]\nlisten = \"0.0.0.0:1\"\nherdr_session = \"agents-manager\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n"
	if text != want {
		t.Fatalf("got  %q\nwant %q", text, want)
	}
}

func TestOmittedTableKeepsItsHeaderUnknownKeysAndComments(t *testing.T) {
	for _, seed := range []string{
		"[codex]\nSTOP_HOOK = true # keep\n",
		"[judge]\nENABLED = true # keep\n",
		"[agents]\nMODEL_MODE = 'x' # keep\n",
	} {
		path := scratch(t, seed)
		text := update(t, path, setHerdr("next"))
		if !strings.HasPrefix(text, "projects = []\n"+seed) {
			t.Errorf("seed %q lost:\n%s", seed, text)
		}
		c, err := config.Parse([]byte(text))
		if err != nil || c.Server.HerdrSession != "next" {
			t.Errorf("seed %q: %v %q\n%s", seed, err, c.Server.HerdrSession, text)
		}
		if again, _ := openStore(t, path).Get(); again.Server.HerdrSession != "next" {
			t.Errorf("seed %q: reopen %q", seed, again.Server.HerdrSession)
		}
	}
}

func TestOmittedTableKeepsAnUnknownKeyWrittenAfterAnOwnedOne(t *testing.T) {
	path := scratch(t, "[codex]\nstop_hook = true\nfuture = 'a' # keep\n")
	text := update(t, path, func(c *config.Config) error { c.Codex.StopHook = false; return nil })
	if !strings.HasPrefix(text, "projects = []\n[codex]\nfuture = 'a' # keep\n") {
		t.Fatalf("%q", text)
	}
	if again, _ := openStore(t, path).Get(); again.Codex.StopHook {
		t.Fatalf("stop_hook came back:\n%s", text)
	}
}
