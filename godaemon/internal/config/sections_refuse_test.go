package config_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestReadOnlySectionsStayRefusedOnWrite(t *testing.T) {
	seed := "[server]\nlisten = '127.0.0.1:9'\n\n[supervisor]\nnotify_interval_secs = 60 # mine\nfuture = 1\n\n[share]\nbase_url = 'https://x'\n\n[preview]\nproxy_port = 7801\n\n[panes]\nscratch_name = 's'\n\n[ledger]\nauto_ingest = true\n\n[changelog_translate]\ntimeout_ms = 8000\n\n[claude_api.groups.translate]\nmax_per_hour = 5\n\n[openai_api]\nenabled = true\n\n[codex_history]\nenabled = true\n\n[agy]\nsend_now_steer = false\n\n[host_baseline.sync]\nlocal = 'ask'\n\n[golden]\ntrace = true\n"
	edits := map[string]func(*config.Config){
		"supervisor":    func(c *config.Config) { c.Supervisor.NotifyIntervalSecs = 61 },
		"share":         func(c *config.Config) { c.Share.BaseURL = nil },
		"preview":       func(c *config.Config) { p := uint16(7802); c.Preview.ProxyPort = &p },
		"panes":         func(c *config.Config) { c.Panes.CloseLogLines = 1 },
		"ledger":        func(c *config.Config) { c.Ledger.AutoIngest = false },
		"codex_history": func(c *config.Config) { c.CodexHistory.Enabled = false },
		"meeting":       func(c *config.Config) { c.Meeting.Name = "x" },
		"agy":           func(c *config.Config) { c.Agy.ContextWindowTokens = 5 },
		"host_baseline": func(c *config.Config) { c.HostBaseline.Sync["local"] = config.HostBaselineAuto },
		"golden":        func(c *config.Config) { c.Golden.Trace = false },
	}
	for name, edit := range edits {
		path := scratch(t, seed)
		before, _ := os.ReadFile(path)
		err := openStore(t, path).Update(context.Background(), func(c *config.Config) error { edit(c); return nil })
		if !errors.Is(err, config.ErrUnportedRewrite) {
			t.Fatalf("%s: want ErrUnportedRewrite, got %v", name, err)
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
			t.Fatalf("%s: refused edit changed the file", name)
		}
	}
	path := scratch(t, seed)
	text := update(t, path, setHerdr("other"))
	for _, keep := range []string{"notify_interval_secs = 60 # mine\nfuture = 1\n", "timeout_ms = 8000\n", "[claude_api.groups.translate]\nmax_per_hour = 5\n", "[openai_api]\nenabled = true\n", "[codex_history]\nenabled = true\n", "[agy]\nsend_now_steer = false\n", "[host_baseline.sync]\nlocal = 'ask'\n", "[golden]\ntrace = true\n"} {
		if !bytes.Contains([]byte(text), []byte(keep)) {
			t.Fatalf("owned edit lost %q:\n%s", keep, text)
		}
	}
}

func TestAnEditInsideAnOwnedSectionKeepsItsCommentsAndUnknownKeys(t *testing.T) {
	const head = "[server]\nlisten = '127.0.0.1:9'\n\n"
	for _, tc := range []struct {
		name, before string
		edit         func(*config.Config)
		after        string
	}{
		{
			"changelog_translate",
			"# mine\n[changelog_translate]\nmax_per_hour = 3 # cap\nfuture = 1\n",
			func(c *config.Config) { c.ChangelogTranslate.MaxPerHour = 7 },
			"# mine\n[changelog_translate]\nmax_per_hour = 7 # cap\nfuture = 1\n",
		},
		{
			"claude_api.groups",
			"# mine\n[claude_api.groups.translate]\nmax_per_hour = 5 # cap\nfuture = 1\n",
			func(c *config.Config) {
				g := c.ClaudeAPI.Groups["translate"]
				n := uint32(6)
				g.MaxPerHour = &n
				c.ClaudeAPI.Groups["translate"] = g
			},
			"# mine\n[claude_api.groups.translate]\nmax_per_hour = 6 # cap\nfuture = 1\n",
		},
		{
			"claude_api.api_bot",
			"# mine\n[claude_api.api_bot]\nenabled = false # off\nfuture = 1\n",
			func(c *config.Config) { c.ClaudeAPI.APIBot.Enabled = true },
			"# mine\n[claude_api.api_bot]\nenabled = true # off\nfuture = 1\n",
		},
		{
			"openai_api",
			"# mine\n[openai_api]\nconsole_balance_interval_minutes = 10 # slow\nfuture = 1\n",
			func(c *config.Config) { c.OpenAIAPI.ConsoleBalanceIntervalMinutes = 15 },
			"# mine\n[openai_api]\nconsole_balance_interval_minutes = 15 # slow\nfuture = 1\n",
		},
	} {
		path := scratch(t, head+tc.before)
		got := update(t, path, func(c *config.Config) error { tc.edit(c); return nil })
		if !strings.Contains(got, "listen = '127.0.0.1:9'\n") || !strings.Contains(got, "\n"+tc.after) {
			t.Errorf("%s:\ngot:\n%s\nwant it to contain:\n%s", tc.name, got, tc.after)
		}
	}
}
