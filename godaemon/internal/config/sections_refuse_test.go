package config_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestReadOnlySectionsStayRefusedOnWrite(t *testing.T) {
	seed := "[server]\nlisten = '127.0.0.1:9'\n\n[supervisor]\nnotify_interval_secs = 60 # mine\nfuture = 1\n\n[share]\nbase_url = 'https://x'\n\n[preview]\nproxy_port = 7801\n\n[panes]\nscratch_name = 's'\n\n[ledger]\nauto_ingest = true\n\n[changelog_translate]\ntimeout_ms = 8000\n\n[claude_api.groups.translate]\nmax_per_hour = 5\n"
	edits := map[string]func(*config.Config){
		"supervisor":          func(c *config.Config) { c.Supervisor.NotifyIntervalSecs = 61 },
		"share":               func(c *config.Config) { c.Share.BaseURL = nil },
		"preview":             func(c *config.Config) { p := uint16(7802); c.Preview.ProxyPort = &p },
		"panes":               func(c *config.Config) { c.Panes.CloseLogLines = 1 },
		"ledger":              func(c *config.Config) { c.Ledger.AutoIngest = false },
		"changelog_translate": func(c *config.Config) { c.ChangelogTranslate.MaxPerHour = 7 },
		"claude_api.groups":   func(c *config.Config) { delete(c.ClaudeAPI.Groups, "translate") },
		"claude_api.api_bot":  func(c *config.Config) { c.ClaudeAPI.APIBot.Enabled = true },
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
	for _, keep := range []string{"notify_interval_secs = 60 # mine\nfuture = 1\n", "[claude_api.groups.translate]\nmax_per_hour = 5\n", "timeout_ms = 8000\n"} {
		if !bytes.Contains([]byte(text), []byte(keep)) {
			t.Fatalf("owned edit lost %q:\n%s", keep, text)
		}
	}
}
