package config

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestMiscasedKeysStayUnknownAndKeepDefaultsLikeRust(t *testing.T) {
	cases := []struct {
		text    string
		unknown string
		check   func(Config) bool
	}{
		{"[golden]\nTRACE = true\n", "golden.TRACE", func(c Config) bool { return !c.Golden.Trace }},
		{"[GOLDEN]\ntrace = true\n", "GOLDEN", func(c Config) bool { return !c.Golden.Trace }},
		{"[claude_api.api_bot]\nMax_Output_Tokens = 5\n", "claude_api.api_bot.Max_Output_Tokens", func(c Config) bool {
			return c.ClaudeAPI.APIBot.MaxOutputTokens == DefaultAPIBotCfg().MaxOutputTokens
		}},
		{"[preview]\nPROXY_PORT = -1\n", "preview.PROXY_PORT", func(c Config) bool { return c.Preview.ProxyPort == nil }},
		{"[[hosts]]\nname = \"h\"\nssh = \"u@h\"\nSSH_PORT = 2222\n", "hosts.SSH_PORT", func(c Config) bool {
			return len(c.Hosts) == 1 && c.Hosts[0].SSHPort == 22
		}},
		{"[claude_api.groups.translate]\nMAX_PER_HOUR = 5\n", "claude_api.groups.translate.MAX_PER_HOUR", func(c Config) bool {
			g, ok := c.ClaudeAPI.Groups["translate"]
			return ok && g.MaxPerHour == nil
		}},
		{"hosts = [{name = \"h\", ssh = \"u@x\", SSH_PORT = 23}]\n", "hosts.SSH_PORT", func(c Config) bool {
			return len(c.Hosts) == 1 && c.Hosts[0].SSHPort == 22
		}},
		{"[server]\nListen = \"1.2.3.4:9\"\n", "server.Listen", func(c Config) bool { return c.Server.Listen == DefaultConfig().Server.Listen }},
	}
	for _, c := range cases {
		cfg, err := Parse([]byte(c.text))
		if err != nil {
			t.Errorf("%q: %v", c.text, err)
			continue
		}
		if !c.check(cfg) {
			t.Errorf("%q: a miscased key changed the config: %+v", c.text, cfg)
		}
		u, err := unknownKeys([]byte(c.text))
		if err != nil || !u[c.unknown] {
			t.Errorf("%q: unknown = %v, %v; want %s", c.text, u, err, c.unknown)
		}
	}
	if cfg := mustParse(t, "[golden]\ntrace = true\n"); !cfg.Golden.Trace {
		t.Fatal("the exact-case key still turns trace on")
	}
}

func TestMiscasedOwnedKeySurvivesAWriteAsAnUnknownKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[server]\nListen = \"1.2.3.4:9\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(context.Background(), func(c *Config) error { c.Server.HerdrSession = "next"; return nil }); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "Listen = \"1.2.3.4:9\"") || !strings.Contains(string(raw), "herdr_session = \"next\"") {
		t.Fatalf("written file:\n%s", raw)
	}
}

func TestUnknownAPIBotKeysWithNegativeValuesLoadLikeRust(t *testing.T) {
	for _, section := range []string{"claude_api", "openai_api"} {
		text := "[" + section + ".api_bot]\nfuture_option = -1\n"
		if _, err := Parse([]byte(text)); err != nil {
			t.Errorf("%s: an unknown api_bot key must not reject the file: %v", section, err)
		}
		if u, err := unknownKeys([]byte(text)); err != nil || !u[section+".api_bot.future_option"] {
			t.Errorf("%s: unknown = %v, %v", section, u, err)
		}
	}
	for text, want := range map[string]string{
		"[claude_api.api_bot]\nmax_api_calls_per_turn = -1\n": "invalid value: integer `-1`, expected u32",
		"[openai_api.api_bot]\nturn_timeout_secs = -1\n":      "invalid value: integer `-1`, expected u64",
		"[openai_api.api_bot]\nmax_turn_cost_microusd = -1\n": "invalid value: integer `-1`, expected u64",
	} {
		if _, err := Parse([]byte(text)); err == nil || err.Error() != "parse config.toml: "+want {
			t.Errorf("%q: got %v", text, err)
		}
	}
}

func TestOpenAIMaxToolOutputBytesIsAUsize(t *testing.T) {
	if _, err := Parse([]byte("[openai_api.api_bot]\nmax_tool_output_bytes = -5\n")); err == nil || err.Error() != "parse config.toml: invalid value: integer `-5`, expected usize" {
		t.Fatalf("got %v", err)
	}
}

func captureWarnings(t *testing.T) func(needle string) int {
	t.Helper()
	var buf strings.Builder
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return func(needle string) int { return strings.Count(buf.String(), needle) }
}

func forgetHostBaselineWarnings(t *testing.T) {
	t.Helper()
	forget := func() {
		hostBaselineSeen.Lock()
		clear(hostBaselineSeen.m)
		hostBaselineSeen.Unlock()
	}
	forget()
	t.Cleanup(forget)
}

func writeConfig(t *testing.T, dir, text string) string {
	t.Helper()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHostBaselineWarningsComeFromEveryFileReadOncePerProcess(t *testing.T) {
	forgetHostBaselineWarnings(t)
	count := captureWarnings(t)
	ctx := context.Background()
	orphan := func(host string) string { return "[host_baseline.sync]\n" + host + " = 'ask'\n" }
	needle := func(host string) string { return "`" + host + "` 不是 local" }

	dir := t.TempDir()
	writeConfig(t, dir, orphan("orphan-load"))
	for range 2 {
		if _, err := Load(dir); err != nil {
			t.Fatal(err)
		}
	}
	if got := count(needle("orphan-load")); got != 1 {
		t.Errorf("Load: %d warnings, want 1", got)
	}

	path := writeConfig(t, t.TempDir(), orphan("orphan-reader"))
	r, err := OpenReader(ctx, path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	if got := count(needle("orphan-reader")); got != 1 {
		t.Errorf("OpenReader: %d warnings, want 1", got)
	}
	writeConfig(t, filepath.Dir(path), orphan("orphan-reader")+orphan("orphan-hot")[len("[host_baseline.sync]\n"):])
	if _, err := r.AgentsFresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := count(needle("orphan-hot")); got != 1 {
		t.Errorf("Reader hot reload: %d warnings, want 1", got)
	}
	if got := count(needle("orphan-reader")); got != 1 {
		t.Errorf("Reader hot reload repeated an old warning: %d", got)
	}

	spath := writeConfig(t, t.TempDir(), orphan("orphan-store"))
	s, err := OpenShadowStore(ctx, spath, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	if got := count(needle("orphan-store")); got != 1 {
		t.Errorf("OpenShadowStore: %d warnings, want 1", got)
	}
	writeConfig(t, filepath.Dir(spath), orphan("orphan-store")+orphan("orphan-reload")[len("[host_baseline.sync]\n"):])
	if err := s.Update(ctx, func(c *Config) error { c.Server.HerdrSession = "x"; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := count(needle("orphan-reload")); got != 1 {
		t.Errorf("Store reload: %d warnings, want 1", got)
	}
}

func TestMiscasedKeysMatchUntaggedFieldNamesToo(t *testing.T) {
	type untagged struct{ Trace bool }
	tree := map[string]any{"Trace": true, "TRACE": true, "other": 1}
	var dropped []string
	dropMiscased(tree, reflect.TypeOf(untagged{}), []string{"x"}, &dropped)
	if _, ok := tree["Trace"]; !ok || len(dropped) != 1 || dropped[0] != "x.TRACE" {
		t.Fatalf("tree = %v, dropped = %v", tree, dropped)
	}
	if _, ok := tree["other"]; !ok {
		t.Fatal("an unknown key that matches no field must stay for Undecoded")
	}
}
