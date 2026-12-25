package aiapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/balance"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/consolebalance"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	claudeSettingsPath = "/api/claude-api/settings"
	claudeCapPath      = "/api/claude-api/cap"
	claudeAnchorPath   = "/api/claude-api/balance-anchor"
	openAISettingsPath = "/api/openai-api/settings"
	geminiSettingsPath = "/api/gemini-api/settings"
	geminiBalancePath  = "/api/gemini-api/balance"
	geminiAnchorPath   = "/api/gemini-api/balance-anchor"
	openAIAnchorPath   = "/api/openai-api/balance-anchor"

	uiSecret   = "ui-0123456789abcdef"
	botSecret  = "bot-0123456789abcdef"
	oldSecret  = "sk-ant-OLD-SENTINEL"
	newSecret  = "sk-ant-NEW-SENTINEL"
	anchorTime = "2026-12-01T00:00:00.000Z"
)

var fivePuts = []string{claudeSettingsPath, claudeCapPath, claudeAnchorPath, openAISettingsPath, openAIAnchorPath, geminiSettingsPath}

type brokenFiles struct {
	*localfs.FS
	renameTo string
	err      error
}

func (f *brokenFiles) Rename(ctx context.Context, from, to string) error {
	if f.err != nil && to == f.renameTo {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: f.err}
	}
	return f.FS.Rename(ctx, from, to)
}

type countedReports struct{ asked int }

func (*countedReports) PortMode() ports.Mode { return ports.ModeLive }
func (c *countedReports) RoundTrip(r *http.Request) (*http.Response, error) {
	c.asked++
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(`{"data":[],"has_more":false}`))}, nil
}

type absentHost struct{ ports.HostExecPort }

func (absentHost) PortMode() ports.Mode { return ports.ModeReplay }

type putRig struct {
	t                *testing.T
	home, dir, key   string
	openAIKey, admin string
	files            *brokenFiles
	store            *config.Store
	reports          *countedReports
	handler          http.Handler
	unhandled        *depstest.Unhandled
	logged           bytes.Buffer
}

func newPutRig(t *testing.T, extra string) *putRig {
	t.Helper()
	g := &putRig{t: t, home: t.TempDir(), reports: &countedReports{}}
	t.Setenv("HOME", g.home)
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&g.logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	dir, ro := testdb.Fresh(t, `INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/p', 'p', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1', 'p1', 'b1', 'claude', '`+botSecret+`', '2026-01-01T00:00:00Z');`)
	g.dir = dir
	g.key, g.openAIKey, g.admin = filepath.Join(g.home, "keys", "claude"), filepath.Join(g.home, "openai-key"), filepath.Join(g.home, "admin-key")
	g.write(g.admin, "sk-admin-SENTINEL\n", 0o600)
	text := fmt.Sprintf(`
[claude_api]
key_file = "~/keys/claude"
admin_key_file = %q
balance_anchor_usd = 40.0
balance_anchor_at = %q

[claude_api.api_bot]
total_cap_usd = 5.0
total_cap_since = %q
turn_timeout_secs = 900
max_api_calls_per_turn = 20
auto_lower_effort_turn_cost_microusd = 500000

[openai_api]
enabled = true
key_file = %q
balance_anchor_usd = 30.0
balance_anchor_at = %q

[openai_api.api_bot]
total_cap_usd = 6.0
total_cap_since = %q
max_turn_cost_microusd = 1000000
`, g.admin, anchorTime, anchorTime, g.openAIKey, anchorTime, anchorTime)
	g.write(g.configPath(), extra+text, 0o600)
	g.files = &brokenFiles{FS: localfs.New()}
	store, err := config.OpenShadowStore(t.Context(), g.configPath(), g.files)
	if err != nil {
		t.Fatal(err)
	}
	g.store = store
	clock := apibotcore.NewLiveClock()
	g.configure(store, clock)
	g.unhandled = depstest.Live(t, deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(uiSecret)})
	g.handler = routes.Handler(http.NotFoundHandler())
	return g
}

func (g *putRig) configure(cfg ConfigStore, clock ports.Clock) {
	current.Store(&Runtime{
		Config: cfg, Keys: keyfile.Store{Files: g.files}, Files: g.files, Now: clock.Now, DataDir: g.dir,
		Fresh: func(ctx context.Context) (config.Config, bool) {
			c, err := g.store.Fresh(ctx)
			return c, err == nil
		},
		Official: &balance.Official{HTTP: g.reports, Clock: clock},
		Console:  &consolebalance.Service{Files: g.files, Exec: absentHost{}, HTTP: g.reports, Clock: clock},
	})
	g.t.Cleanup(Reset)
}

func (g *putRig) configPath() string { return filepath.Join(g.dir, "config.toml") }

func (g *putRig) write(path, text string, mode fs.FileMode) {
	g.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		g.t.Fatal(err)
	}
}

func (g *putRig) read(path string) string {
	g.t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		g.t.Fatal(err)
	}
	return string(raw)
}

func (g *putRig) saved() config.Config {
	g.t.Helper()
	cfg, err := config.Parse([]byte(g.read(g.configPath())))
	if err != nil {
		g.t.Fatal(err)
	}
	return cfg
}

type putReply struct {
	code int
	raw  string
	body map[string]any
}

func (g *putRig) call(method, path, body string, header map[string]string) putReply {
	g.t.Helper()
	r := httptest.NewRequestWithContext(g.t.Context(), method, path, strings.NewReader(body))
	r.Host = "127.0.0.1"
	r.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	g.handler.ServeHTTP(w, r)
	out := putReply{code: w.Code, raw: w.Body.String()}
	_ = json.Unmarshal(w.Body.Bytes(), &out.body)
	return out
}

func (g *putRig) put(path, body string) putReply {
	g.t.Helper()
	return g.call(http.MethodPut, path, body, map[string]string{"X-AM-Token": uiSecret})
}

func (g *putRig) mustPut(path, body string) putReply {
	g.t.Helper()
	got := g.put(path, body)
	if got.code != http.StatusOK {
		g.t.Fatalf("PUT %s %s = %d %s", path, body, got.code, got.raw)
	}
	return got
}

func (g *putRig) noSecrets(where ...string) {
	g.t.Helper()
	for _, text := range append(where, g.logged.String(), g.read(g.configPath())) {
		if strings.Contains(text, "SENTINEL") {
			g.t.Errorf("a key is readable in %s", text)
		}
	}
}

func (g *putRig) onlyFile(path, want string) {
	g.t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		g.t.Fatal(err)
	}
	if len(entries) != 1 || g.read(path) != want {
		g.t.Errorf("%v, key file = %q, want it alone with %q", entries, g.read(path), want)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		g.t.Errorf("key file mode = %v (%v)", st.Mode(), err)
	}
}

func justNow(t *testing.T, at *string) bool {
	t.Helper()
	if at == nil {
		return false
	}
	when, err := time.Parse(time.RFC3339, *at)
	return err == nil && time.Since(when).Abs() < time.Minute
}

func TestALeftOutFieldStaysNullClearsAndAValueReplaces(t *testing.T) {
	usd := func(v float64) *float64 { return &v }
	micro := func(v uint64) *uint64 { return &v }
	since := anchorTime
	later := "2026-12-05T08:00:00+08:00"
	for name, c := range map[string]struct {
		path, body string
		now        func(config.Config) *string
		want       func(*config.Config)
	}{
		"cap: nothing": {claudeCapPath, `{}`, nil, func(*config.Config) {}},
		"cap: null": {claudeCapPath, `{"cap_usd":null}`, nil, func(c *config.Config) {
			c.ClaudeAPI.APIBot.TotalCapUSD, c.ClaudeAPI.APIBot.TotalCapSince = nil, nil
		}},
		"cap: the same value counts from now": {claudeCapPath, `{"cap_usd":5.0}`, func(c config.Config) *string { return c.ClaudeAPI.APIBot.TotalCapSince }, func(*config.Config) {}},
		"cap: a value counts from now": {claudeCapPath, `{"cap_usd":7.5}`, func(c config.Config) *string { return c.ClaudeAPI.APIBot.TotalCapSince }, func(c *config.Config) {
			c.ClaudeAPI.APIBot.TotalCapUSD = usd(7.5)
		}},
		"cap: limits": {claudeCapPath, `{"turn_timeout_secs":2400,"max_api_calls_per_turn":30}`, nil, func(c *config.Config) {
			c.ClaudeAPI.APIBot.TurnTimeoutSecs, c.ClaudeAPI.APIBot.MaxAPICallsPerTurn = 2400, 30
		}},
		"cap: null limits": {claudeCapPath, `{"turn_timeout_secs":null,"max_api_calls_per_turn":null}`, nil, func(*config.Config) {}},
		"cap: lower effort": {claudeCapPath, `{"auto_lower_effort_turn_cost_microusd":700000}`, nil, func(c *config.Config) {
			c.ClaudeAPI.APIBot.AutoLowerEffortTurnCostMicrousd = micro(700000)
		}},
		"cap: lower effort null": {claudeCapPath, `{"auto_lower_effort_turn_cost_microusd":null}`, nil, func(c *config.Config) {
			c.ClaudeAPI.APIBot.AutoLowerEffortTurnCostMicrousd = nil
		}},
		"cap: lower effort zero": {claudeCapPath, `{"auto_lower_effort_turn_cost_microusd":0}`, nil, func(c *config.Config) {
			c.ClaudeAPI.APIBot.AutoLowerEffortTurnCostMicrousd = nil
		}},
		"openai: nothing":           {openAISettingsPath, `{}`, nil, func(*config.Config) {}},
		"openai: null switch, path": {openAISettingsPath, `{"enabled":null,"key_file":null}`, nil, func(*config.Config) {}},
		"openai: off":               {openAISettingsPath, `{"enabled":false}`, nil, func(c *config.Config) { c.OpenAIAPI.Enabled = false }},
		"openai: path": {openAISettingsPath, `{"key_file":"  ~/other-key "}`, nil, func(c *config.Config) {
			c.OpenAIAPI.KeyFile = "~/other-key"
		}},
		"openai: null cap clears both": {openAISettingsPath, `{"total_cap_usd":null}`, nil, func(c *config.Config) {
			c.OpenAIAPI.APIBot.TotalCapUSD, c.OpenAIAPI.APIBot.TotalCapSince = nil, nil
		}},
		"openai: null start": {openAISettingsPath, `{"total_cap_since":null}`, nil, func(c *config.Config) { c.OpenAIAPI.APIBot.TotalCapSince = nil }},
		"openai: a cap counts from now": {openAISettingsPath, `{"total_cap_usd":0}`, func(c config.Config) *string { return c.OpenAIAPI.APIBot.TotalCapSince }, func(c *config.Config) {
			c.OpenAIAPI.APIBot.TotalCapUSD = usd(0)
		}},
		"openai: a cap with its start": {openAISettingsPath, `{"total_cap_usd":8.5,"total_cap_since":"` + later + `"}`, nil, func(c *config.Config) {
			c.OpenAIAPI.APIBot.TotalCapUSD, c.OpenAIAPI.APIBot.TotalCapSince = usd(8.5), &later
		}},
		"openai: a cap with a null start": {openAISettingsPath, `{"total_cap_usd":8.5,"total_cap_since":null}`, nil, func(c *config.Config) {
			c.OpenAIAPI.APIBot.TotalCapUSD, c.OpenAIAPI.APIBot.TotalCapSince = usd(8.5), nil
		}},
		"openai: a null cap with a start": {openAISettingsPath, `{"total_cap_usd":null,"total_cap_since":"` + later + `"}`, nil, func(c *config.Config) {
			c.OpenAIAPI.APIBot.TotalCapUSD, c.OpenAIAPI.APIBot.TotalCapSince = nil, &later
		}},
		"openai: turn cost": {openAISettingsPath, `{"max_turn_cost_microusd":2000000}`, nil, func(c *config.Config) {
			c.OpenAIAPI.APIBot.MaxTurnCostMicrousd = micro(2000000)
		}},
		"gemini: nothing":           {geminiSettingsPath, `{}`, nil, func(*config.Config) {}},
		"gemini: null switch, path": {geminiSettingsPath, `{"enabled":null,"key_file":null}`, nil, func(*config.Config) {}},
		"gemini: on":                {geminiSettingsPath, `{"enabled":true}`, nil, func(c *config.Config) { c.GeminiAPI.Enabled = true }},
		"gemini: path": {geminiSettingsPath, `{"key_file":"  ~/gemini-other-key "}`, nil, func(c *config.Config) {
			c.GeminiAPI.KeyFile = "~/gemini-other-key"
		}},
		"openai: null turn cost": {openAISettingsPath, `{"max_turn_cost_microusd":null}`, nil, func(c *config.Config) {
			c.OpenAIAPI.APIBot.MaxTurnCostMicrousd = nil
		}},
		"claude anchor": {claudeAnchorPath, `{"usd":25,"at":"` + later + `"}`, nil, func(c *config.Config) {
			c.ClaudeAPI.BalanceAnchorUSD, c.ClaudeAPI.BalanceAnchorAt = usd(25), &later
		}},
		"claude anchor now": {claudeAnchorPath, `{"usd":0}`, func(c config.Config) *string { return c.ClaudeAPI.BalanceAnchorAt }, func(c *config.Config) {
			c.ClaudeAPI.BalanceAnchorUSD = usd(0)
		}},
		"openai anchor": {openAIAnchorPath, `{"usd":15.5,"at":"` + since + `"}`, nil, func(c *config.Config) {
			c.OpenAIAPI.BalanceAnchorUSD = usd(15.5)
		}},
		"openai anchor null time": {openAIAnchorPath, `{"usd":15.5,"at":null}`, func(c config.Config) *string { return c.OpenAIAPI.BalanceAnchorAt }, func(c *config.Config) {
			c.OpenAIAPI.BalanceAnchorUSD = usd(15.5)
		}},
		"claude settings: nothing": {claudeSettingsPath, `{}`, nil, func(*config.Config) {}},
		"claude settings: nulls":   {claudeSettingsPath, `{"enabled":null,"uses":null,"groups":null,"token":null}`, nil, func(*config.Config) {}},
		"claude settings: blank key": {claudeSettingsPath, `{"token":"  "}`, nil, func(*config.Config) {
		}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newPutRig(t, "")
			want := g.saved()
			c.want(&want)
			got := g.mustPut(c.path, c.body)
			saved := g.saved()
			if c.now != nil {
				at, slot := c.now(saved), c.now(want)
				if !justNow(t, at) {
					t.Fatalf("counted from %v, want now", at)
				}
				*slot = *at
			}
			if !config.Equal(saved, want) {
				t.Errorf("saved claude %+v openai %+v\nwant claude %+v openai %+v", saved.ClaudeAPI, saved.OpenAIAPI, want.ClaudeAPI, want.OpenAIAPI)
			}
			if strings.HasSuffix(c.path, "balance-anchor") {
				usd, at := saved.ClaudeAPI.BalanceAnchorUSD, saved.ClaudeAPI.BalanceAnchorAt
				if c.path == openAIAnchorPath {
					usd, at = saved.OpenAIAPI.BalanceAnchorUSD, saved.OpenAIAPI.BalanceAnchorAt
				}
				if !reflect.DeepEqual(got.body, map[string]any{"ok": true, "anchor": map[string]any{"usd": *usd, "at": *at}}) {
					t.Errorf("answer = %s", got.raw)
				}
				return
			}
			if shown := g.call(http.MethodGet, c.path, "", map[string]string{"X-AM-Token": uiSecret}); shown.code != http.StatusOK || shown.raw != got.raw {
				t.Errorf("PUT answered %s\nGET answered %d %s", got.raw, shown.code, shown.raw)
			}
		})
	}
}

func TestTheAnswerShowsWhatWasSaved(t *testing.T) {
	g := newPutRig(t, "")
	if got := g.mustPut(claudeCapPath, `{"cap_usd":null,"turn_timeout_secs":2400,"max_api_calls_per_turn":30}`).body; got["cap_usd"] != nil || got["since"] != nil || got["spent_usd"] != 0.0 ||
		got["turn_timeout_secs"] != 2400.0 || got["max_api_calls_per_turn"] != 30.0 || got["auto_lower_effort_turn_cost_microusd"] != 500000.0 {
		t.Errorf("cap = %v", got)
	}
	got := g.mustPut(openAISettingsPath, `{"total_cap_usd":8.5,"total_cap_since":"`+anchorTime+`"}`).body
	want := map[string]any{
		"enabled": true, "key_file": g.openAIKey, "key_present": false, "key_error": "key file unreadable: No such file or directory (os error 2)",
		"api_bot":   map[string]any{"total_cap_usd": 8.5, "total_cap_since": anchorTime, "max_turn_cost_microusd": 1000000.0},
		"spent_usd": 0.0, "spent_bots_usd": 0.0, "spent_uses_usd": 0.0,
		"voice_input": map[string]any{"enabled": true, "provider": "openai", "backup": true, "language": "zh-tw", "gemini_available": false, "openai_available": false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("openai settings = %v\nwant %v", got, want)
	}
}

func TestARefusedPutWritesNothing(t *testing.T) {
	g := newPutRig(t, "")
	before := g.read(g.configPath())
	reason := func(s string) map[string]any { return map[string]any{"error": "bad_request", "reason": s} }
	message := func(s string) map[string]any { return map[string]any{"error": "bad_request", "message": s} }
	for _, c := range []struct {
		path, body string
		status     int
		want       map[string]any
	}{
		{claudeCapPath, `{"cap_usd":-0.01}`, 400, reason("invalid_cap_usd")},
		{claudeCapPath, `{"turn_timeout_secs":0}`, 400, reason("invalid_turn_timeout_secs")},
		{claudeCapPath, `{"turn_timeout_secs":3601}`, 400, reason("invalid_turn_timeout_secs")},
		{claudeCapPath, `{"turn_timeout_secs":1}`, 400, reason("turn_timeout_below_command_timeout")},
		{claudeCapPath, `{"max_api_calls_per_turn":0}`, 400, reason("invalid_max_api_calls_per_turn")},
		{claudeCapPath, `{"max_api_calls_per_turn":65}`, 400, reason("invalid_max_api_calls_per_turn")},
		{claudeCapPath, `{"cap_usd":9,"max_api_calls_per_turn":65}`, 400, reason("invalid_max_api_calls_per_turn")},
		{claudeCapPath, `{"cap_usd":"9"}`, 422, nil},
		{claudeCapPath, `{"auto_lower_effort_turn_cost_microusd":-1}`, 422, nil},
		{claudeCapPath, `{`, 400, nil},
		{openAISettingsPath, `{"enabled":false,"total_cap_usd":-1.0}`, 400, reason("invalid_total_cap_usd")},
		{openAISettingsPath, `{"enabled":false,"total_cap_usd":9223372036855}`, 400, reason("invalid_total_cap_usd")},
		{openAISettingsPath, `{"total_cap_since":"yesterday"}`, 400, reason("invalid_total_cap_since")},
		{openAISettingsPath, `{"key_file":"relative/key"}`, 400, reason("invalid_key_file")},
		{openAISettingsPath, `{"key_file":"  "}`, 400, reason("invalid_key_file")},
		{openAISettingsPath, `{"key_file":"/tmp/a\nb"}`, 400, reason("invalid_key_file")},
		{openAISettingsPath, `{"key_file":"/` + strings.Repeat("k", 512) + `"}`, 400, reason("invalid_key_file")},
		{openAISettingsPath, `{"max_turn_cost_microusd":0}`, 400, reason("invalid_max_turn_cost_microusd")},
		{openAISettingsPath, `{"max_turn_cost_microusd":-5}`, 422, nil},
		{claudeAnchorPath, `{"usd":-1}`, 400, reason("invalid_usd")},
		{claudeAnchorPath, `{"usd":1,"at":"yesterday"}`, 400, reason("invalid RFC3339 timestamp 'yesterday': input contains invalid characters")},
		{claudeAnchorPath, `{"usd":null}`, 422, nil},
		{claudeAnchorPath, `{}`, 422, nil},
		{openAIAnchorPath, `{"usd":-1}`, 400, reason("invalid_usd")},
		{openAIAnchorPath, `{"usd":1,"at":""}`, 400, nil},
		{openAIAnchorPath, `{"at":"` + anchorTime + `"}`, 422, nil},
		{claudeSettingsPath, `{"groups":{"nope":{"enabled":true}}}`, 400, message("unknown group: nope")},
		{claudeSettingsPath, `{"uses":{"nope":{"enabled":true}}}`, 400, message("unknown use: nope")},
		{claudeSettingsPath, `{"groups":{"schedule_outcome":{"auto":true}}}`, 400, message("schedule_outcome has no auto switch")},
		{claudeSettingsPath, `{"uses":{"changelog_review":{"auto":false}}}`, 400, message("changelog_review has no auto switch")},
		{claudeSettingsPath, `{"groups":{"translate":{"max_per_hour":1001}}}`, 400, message("max_per_hour must be 0..=1000")},
		{claudeSettingsPath, `{"uses":{"message_translate":{"max_per_hour":1001}}}`, 400, message("max_per_hour must be 0..=1000")},
		{claudeSettingsPath, `{"uses":{"message_translate":{"provider":"openai"}}}`, 400, message("provider is set per group, not per use")},
		{claudeSettingsPath, `{"groups":{"changelog_analysis":{"provider":"openai"}}}`, 400, message("changelog_analysis: provider openai is only available for the translate group")},
		{claudeSettingsPath, `{"groups":{"translate":{"effort":"none"}}}`, 400, message("translate: bad effort `none`")},
		{claudeSettingsPath, `{"groups":{"translate":{"provider":"openai","model":"claude-haiku-5-5"}}}`, 400, message("translate: `claude-haiku-5-5` is not an approved OpenAI model")},
		{claudeSettingsPath, `{"enabled":true}`, 409, map[string]any{"error": "needs_key", "reason": "key file unreadable: No such file or directory (os error 2)"}},
		{claudeSettingsPath, `{"groups":{"changelog_analysis":{"enabled":true}}}`, 409, map[string]any{"error": "needs_key", "reason": "key file unreadable: No such file or directory (os error 2)"}},
		{claudeSettingsPath, `{"token":"two words"}`, 400, message("key must be one line without spaces")},
		{claudeSettingsPath, `{"token":"a\u0007b"}`, 400, message("key must be one line without spaces")},
		{claudeSettingsPath, `{"token":"` + newSecret + `","groups":{"translate":{"effort":"none"}}}`, 400, message("translate: bad effort `none`")},
	} {
		got := g.put(c.path, c.body)
		if got.code != c.status || c.want != nil && !reflect.DeepEqual(got.body, c.want) {
			t.Errorf("PUT %s %s = %d %s, want %d %v", c.path, c.body, got.code, got.raw, c.status, c.want)
		}
		if now := g.read(g.configPath()); now != before {
			t.Fatalf("PUT %s %s was refused but wrote\n%s", c.path, c.body, now)
		}
		g.noSecrets(got.raw)
	}
	if left, err := filepath.Glob(filepath.Join(g.home, "keys", "*")); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v (%v)", left, err)
	}
	if left, err := filepath.Glob(filepath.Join(g.home, "keys", ".*")); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v (%v)", left, err)
	}
}

func TestANewKeyIsPublishedOnlyWithItsSettings(t *testing.T) {
	g := newPutRig(t, "")
	got := g.mustPut(claudeSettingsPath, `{"enabled":true,"token":" `+newSecret+` ","groups":{"changelog_analysis":{"enabled":true}}}`)
	if got.body["key_present"] != true || got.body["key_error"] != nil || got.body["enabled"] != true {
		t.Errorf("answer = %s", got.raw)
	}
	g.onlyFile(g.key, newSecret+"\n")
	if cfg := g.saved(); !cfg.ClaudeAPI.Enabled || !*cfg.ClaudeAPI.Groups["changelog_analysis"].Enabled {
		t.Errorf("saved %+v", cfg.ClaudeAPI)
	}
	g.noSecrets(got.raw)

	if err := os.Chmod(g.key, 0o644); err != nil {
		t.Fatal(err)
	}
	shown := g.mustPut(claudeSettingsPath, `{"enabled":false}`)
	if shown.body["key_present"] != false || shown.body["key_error"] != "key file is readable by others; chmod 600 it" {
		t.Errorf("answer = %s", shown.raw)
	}
	if back := g.put(claudeSettingsPath, `{"enabled":true}`); back.code != http.StatusConflict || back.body["reason"] != "key file is readable by others; chmod 600 it" {
		t.Errorf("turning it on with an open key = %d %s", back.code, back.raw)
	}
	g.noSecrets(shown.raw)
}

func TestAKeyThatCannotBePublishedPutsTheSettingsBack(t *testing.T) {
	g := newPutRig(t, "")
	g.write(g.key, oldSecret+"\n", 0o600)
	g.mustPut(claudeSettingsPath, `{"enabled":true,"groups":{"translate":{"effort":"medium","max_per_hour":9}}}`)
	g.mustPut(claudeCapPath, `{"cap_usd":7.5}`)
	before := g.saved()
	g.files.renameTo, g.files.err = g.key, syscall.EACCES
	got := g.put(claudeSettingsPath, `{"enabled":false,"token":"`+newSecret+`","groups":{"translate":{"enabled":false,"model":"claude-opus-5-5"},"changelog_analysis":{"enabled":true}}}`)
	if want := map[string]any{"error": "upstream", "message": "key publish failed: Permission denied (os error 13)"}; got.code != http.StatusBadGateway || !reflect.DeepEqual(got.body, want) {
		t.Errorf("got %d %s, want 502 %v", got.code, got.raw, want)
	}
	if after := g.saved(); !config.Equal(after, before) {
		t.Errorf("saved %+v %+v\nwant  %+v %+v", after.ClaudeAPI, after.ChangelogTranslate, before.ClaudeAPI, before.ChangelogTranslate)
	}
	g.onlyFile(g.key, oldSecret+"\n")
	g.noSecrets(got.raw)
}

type refusingConfig struct {
	ConfigStore
	err error
}

func (c refusingConfig) Update(context.Context, func(*config.Config) error) error { return c.err }

func TestSettingsThatCannotBeSavedLeaveTheOldKey(t *testing.T) {
	g := newPutRig(t, "")
	g.write(g.key, oldSecret+"\n", 0o600)
	before := g.read(g.configPath())
	g.configure(refusingConfig{g.store, errors.New("disk full")}, apibotcore.NewLiveClock())
	for _, c := range []struct{ path, body string }{
		{claudeSettingsPath, `{"enabled":true,"token":"` + newSecret + `"}`},
		{claudeCapPath, `{"cap_usd":1}`},
		{claudeAnchorPath, `{"usd":1}`},
		{openAISettingsPath, `{"enabled":false}`},
		{openAIAnchorPath, `{"usd":1}`},
		{geminiSettingsPath, `{"enabled":true}`},
	} {
		got := g.put(c.path, c.body)
		if got.code < 500 || got.body["error"] == nil {
			t.Errorf("PUT %s = %d %s", c.path, got.code, got.raw)
		}
		g.noSecrets(got.raw)
	}
	g.onlyFile(g.key, oldSecret+"\n")
	if now := g.read(g.configPath()); now != before {
		t.Errorf("config.toml changed:\n%s", now)
	}
}

func TestKeysThisVersionDoesNotKnowSurviveEveryPut(t *testing.T) {
	g := newPutRig(t, "future_switch = \"keep-top\"\n\n[brand_new]\nthings = [1, 2]\n\n[claude_api.later]\nnote = \"keep-nested\"\n")
	g.write(g.key, oldSecret+"\n", 0o600)
	for i, c := range []struct{ path, body, wrote string }{
		{claudeSettingsPath, `{"groups":{"translate":{"max_per_hour":77}}}`, "max_per_hour = 77"},
		{claudeCapPath, `{"cap_usd":71.5}`, "total_cap_usd = 71.5"},
		{claudeAnchorPath, `{"usd":72.5}`, "balance_anchor_usd = 72.5"},
		{openAISettingsPath, `{"total_cap_usd":73.5}`, "total_cap_usd = 73.5"},
		{openAIAnchorPath, `{"usd":74.5}`, "balance_anchor_usd = 74.5"},
		{geminiSettingsPath, `{"enabled":true}`, "[gemini_api]"},
	} {
		if c.path != fivePuts[i] {
			t.Fatalf("%s is not covered", fivePuts[i])
		}
		g.mustPut(c.path, c.body)
		text := g.read(g.configPath())
		for _, want := range []string{c.wrote, `future_switch = "keep-top"`, "[brand_new]", "things = [1, 2]", `note = "keep-nested"`} {
			if !strings.Contains(text, want) {
				t.Errorf("after PUT %s: %q is gone from\n%s", c.path, want, text)
			}
		}
	}
}

func TestAHandEditIsSeenAndNotOverwritten(t *testing.T) {
	g := newPutRig(t, "")
	edit := func(old, next string) {
		t.Helper()
		text := g.read(g.configPath())
		if strings.Count(text, old) != 1 {
			t.Fatalf("%q is not there once:\n%s", old, text)
		}
		g.write(g.configPath(), strings.Replace(text, old, next, 1), 0o600)
	}
	edit("total_cap_usd = 6.0", "total_cap_usd = 7.5")
	shown := g.call(http.MethodGet, openAISettingsPath, "", map[string]string{"X-AM-Token": uiSecret})
	if bot, _ := shown.body["api_bot"].(map[string]any); bot["total_cap_usd"] != 7.5 {
		t.Errorf("after the edit: %d %s", shown.code, shown.raw)
	}
	g.mustPut(openAISettingsPath, `{"max_turn_cost_microusd":123}`)
	edit("turn_timeout_secs = 900", "turn_timeout_secs = 1200")
	g.mustPut(claudeCapPath, `{"max_api_calls_per_turn":31}`)
	cfg := g.saved()
	if *cfg.OpenAIAPI.APIBot.TotalCapUSD != 7.5 || *cfg.OpenAIAPI.APIBot.MaxTurnCostMicrousd != 123 ||
		cfg.ClaudeAPI.APIBot.TurnTimeoutSecs != 1200 || cfg.ClaudeAPI.APIBot.MaxAPICallsPerTurn != 31 {
		t.Errorf("saved %+v %+v", cfg.OpenAIAPI.APIBot, cfg.ClaudeAPI.APIBot)
	}
}

func TestABotCannotChangeAnyOfThem(t *testing.T) {
	g := newPutRig(t, "")
	before := g.read(g.configPath())
	asBot := map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": botSecret}
	for path, body := range map[string]string{
		claudeCapPath: `{"cap_usd":99}`, claudeAnchorPath: `{"usd":99}`, openAISettingsPath: `{"enabled":false,"total_cap_usd":99.0}`, openAIAnchorPath: `{"usd":99}`,
	} {
		got := g.call(http.MethodPut, path, body, asBot)
		if want := map[string]any{"error": "forbidden", "reason": "user_only"}; got.code != http.StatusForbidden || !reflect.DeepEqual(got.body, want) {
			t.Errorf("PUT %s as a bot = %d %s", path, got.code, got.raw)
		}
		if got := g.call(http.MethodPut, path, body, map[string]string{"X-AM-Token": "wrong"}); got.code != http.StatusUnauthorized && got.code != http.StatusForbidden {
			t.Errorf("PUT %s with a wrong token = %d %s", path, got.code, got.raw)
		}
	}
	if seen := g.unhandled.Seen(); len(seen) != 0 {
		t.Errorf("requests that reached no Go handler: %v", seen)
	}
	if got := g.call(http.MethodPut, claudeSettingsPath, `{"enabled":true,"token":"`+newSecret+`"}`, asBot); got.code != http.StatusForbidden {
		t.Errorf("PUT %s as a bot = %d %s, want 403", claudeSettingsPath, got.code, got.raw)
	}
	if seen := g.unhandled.Seen(); len(seen) != 0 {
		t.Errorf("requests that reached no Go handler: %v", seen)
	}
	if now := g.read(g.configPath()); now != before {
		t.Errorf("config.toml changed:\n%s", now)
	}
	if _, err := os.Stat(g.key); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a bot's key was written: %v", err)
	}
}

func TestChangingAGroupKeepsTheRestOfIt(t *testing.T) {
	g := newPutRig(t, "")
	g.write(g.key, oldSecret+"\n", 0o600)
	type group struct {
		on            bool
		model, effort string
		perHour       uint32
		auto          any
		retry, vendor string
	}
	state := func(gid string) group {
		t.Helper()
		c, ok := g.saved().ClaudeAPI.Groups[gid]
		if !ok {
			t.Fatalf("group %s was not written", gid)
		}
		out := group{on: *c.Enabled, model: c.Model, effort: c.Effort, perHour: *c.MaxPerHour, retry: *c.RetryModel, vendor: c.Provider}
		if c.Auto != nil {
			out.auto = *c.Auto
		}
		return out
	}
	translate := func() string {
		c := g.saved().ChangelogTranslate
		return fmt.Sprint(c.Enabled, c.Model, c.Effort)
	}
	for _, step := range []struct {
		name, body, gid string
		want            group
		translate       string
	}{
		{"one field", `{"groups":{"translate":{"max_per_hour":0,"enabled":true}}}`, "translate",
			group{true, "claude-haiku-5-5", "low", 0, true, "claude-sonnet-5-5", ""}, "trueclaude-haiku-5-5low"},
		{"trimmed values", `{"groups":{"translate":{"model":" claude-sonnet-5-5 ","effort":" medium ","retry_model":" claude-opus-5-5 ","max_per_hour":1000,"auto":false}}}`, "translate",
			group{true, "claude-sonnet-5-5", "medium", 1000, false, "claude-opus-5-5", ""}, "trueclaude-sonnet-5-5medium"},
		{"the old way, by use", `{"uses":{"message_translate":{"model":"claude-haiku-5-5"},"changelog_translate":{"effort":"high"}}}`, "translate",
			group{true, "claude-haiku-5-5", "high", 1000, false, "claude-opus-5-5", ""}, "trueclaude-haiku-5-5high"},
		{"the group wins over the use", `{"groups":{"translate":{"effort":"low"}},"uses":{"changelog_translate":{"effort":"max"}}}`, "translate",
			group{true, "claude-haiku-5-5", "low", 1000, false, "claude-opus-5-5", ""}, "trueclaude-haiku-5-5low"},
		{"another provider starts from its own defaults", `{"groups":{"translate":{"provider":" openai "}}}`, "translate",
			group{true, "gpt-6-luna", "low", 1000, false, "", "openai"}, "trueclaude-haiku-5-5low"},
		{"still that provider", `{"groups":{"translate":{"effort":"none"}}}`, "translate",
			group{true, "gpt-6-luna", "none", 1000, false, "", "openai"}, "trueclaude-haiku-5-5low"},
		{"and back", `{"groups":{"translate":{"provider":"anthropic","enabled":false}}}`, "translate",
			group{false, "claude-haiku-5-5", "low", 1000, false, "claude-sonnet-5-5", ""}, "falseclaude-haiku-5-5low"},
		{"another group", `{"groups":{"changelog_analysis":{"max_per_hour":3}}}`, "changelog_analysis",
			group{false, "claude-opus-5-6", "low", 3, nil, "", ""}, "falseclaude-haiku-5-5low"},
	} {
		g.mustPut(claudeSettingsPath, step.body)
		if got := state(step.gid); got != step.want {
			t.Errorf("%s: %+v, want %+v", step.name, got, step.want)
		}
		if got := translate(); got != step.translate {
			t.Errorf("%s: [changelog_translate] = %s, want %s", step.name, got, step.translate)
		}
	}
	if uses := g.saved().ClaudeAPI.Uses; len(uses) != 0 {
		t.Errorf("wrote the old per-use section: %v", uses)
	}
}

func TestANewClaudeAnchorAsksForTheOfficialCostAgain(t *testing.T) {
	g := newPutRig(t, "")
	g.write(g.key, oldSecret+"\n", 0o600)
	g.mustPut(claudeSettingsPath, `{"enabled":true}`)
	g.mustPut(claudeAnchorPath, `{"usd":40,"at":"`+db.Now()+`"}`)
	show := func() int {
		t.Helper()
		if got := g.call(http.MethodGet, "/api/claude-api/balance", "", map[string]string{"X-AM-Token": uiSecret}); got.code != http.StatusOK || got.body["configured"] != true {
			t.Fatalf("balance = %d %s", got.code, got.raw)
		}
		return g.reports.asked
	}
	first := show()
	if again := show(); first == 0 || again != first {
		t.Fatalf("asked %d times, then %d: the answer is not kept", first, again)
	}
	at := *g.saved().ClaudeAPI.BalanceAnchorAt
	g.mustPut(openAIAnchorPath, `{"usd":1}`)
	if asked := show(); asked != first {
		t.Errorf("the OpenAI anchor made it ask again: %d, want %d", asked, first)
	}
	g.mustPut(claudeAnchorPath, `{"usd":41,"at":"`+at+`"}`)
	if asked := show(); asked != 2*first {
		t.Errorf("asked %d times, want %d", asked, 2*first)
	}
}

func TestTheRequestWithAKeyDoesNotPrintIt(t *testing.T) {
	key := newSecret
	body := settingsBody{Token: &key}
	var logged bytes.Buffer
	slog.New(slog.NewTextHandler(&logged, nil)).Info("x", "body", body)
	for _, text := range []string{fmt.Sprint(body), fmt.Sprintf("%+v", body), fmt.Sprintf("%#v", body), logged.String()} {
		if strings.Contains(text, "SENTINEL") || !strings.Contains(text, "redacted") {
			t.Errorf("printed as %s", text)
		}
	}
}

func TestVoiceInputSettingsRoundTrip(t *testing.T) {
	g := newPutRig(t, "")
	get := func() map[string]any {
		t.Helper()
		got := g.call(http.MethodGet, openAISettingsPath, "", map[string]string{"X-AM-Token": uiSecret})
		if got.code != http.StatusOK {
			t.Fatalf("GET openai settings = %d %s", got.code, got.raw)
		}
		voice, ok := got.body["voice_input"].(map[string]any)
		if !ok {
			t.Fatalf("voice_input missing in %s", got.raw)
		}
		return voice
	}
	voice := get()
	if voice["provider"] != "openai" || voice["backup"] != true || voice["gemini_available"] != false {
		t.Fatalf("default voice_input = %v", voice)
	}
	g.mustPut(openAISettingsPath, `{"voice_input":{"provider":"gemini","backup":false}}`)
	saved := g.saved()
	if saved.OpenAIAPI.VoiceInput.Provider != "gemini" || saved.OpenAIAPI.VoiceInput.Backup == nil || *saved.OpenAIAPI.VoiceInput.Backup {
		t.Fatalf("saved voice_input = %+v", saved.OpenAIAPI.VoiceInput)
	}
	voice = get()
	if voice["provider"] != "gemini" || voice["backup"] != false {
		t.Fatalf("saved voice_input readback = %v", voice)
	}
	bad := g.put(openAISettingsPath, `{"voice_input":{"provider":"whisper-asr"}}`)
	if bad.code != http.StatusBadRequest || !strings.Contains(bad.raw, "invalid_voice_provider") {
		t.Fatalf("invalid provider = %d %s", bad.code, bad.raw)
	}
	if g.saved().OpenAIAPI.VoiceInput.Provider != "gemini" {
		t.Fatal("a rejected PUT must not change the saved provider")
	}
	if voice["language"] != "zh-tw" {
		t.Fatalf("default language = %v", voice["language"])
	}
	g.mustPut(openAISettingsPath, `{"voice_input":{"language":"ja"}}`)
	if saved := g.saved().OpenAIAPI.VoiceInput; saved.Language != "ja" || saved.Provider != "gemini" || get()["language"] != "ja" {
		t.Fatalf("saved language = %+v", saved)
	}
	bad = g.put(openAISettingsPath, `{"voice_input":{"language":"klingon"}}`)
	if bad.code != http.StatusBadRequest || !strings.Contains(bad.raw, "invalid_voice_language") || g.saved().OpenAIAPI.VoiceInput.Language != "ja" {
		t.Fatalf("invalid language = %d %s", bad.code, bad.raw)
	}
	g.noSecrets()
}

func TestGeminiBalanceAnchorRoundTrip(t *testing.T) {
	g := newPutRig(t, "")
	g.mustPut(geminiSettingsPath, `{"enabled":true}`)
	off := g.call(http.MethodGet, geminiBalancePath, "", map[string]string{"X-AM-Token": uiSecret})
	if off.code != http.StatusOK || off.body["enabled"] != true || off.body["configured"] != false {
		t.Fatalf("before anchor = %d %s", off.code, off.raw)
	}
	anchored := g.mustPut(geminiAnchorPath, `{"usd":20}`)
	if anchored.body["ok"] != true {
		t.Fatalf("anchor put = %s", anchored.raw)
	}
	saved := g.saved()
	if saved.GeminiAPI.BalanceAnchorUSD == nil || *saved.GeminiAPI.BalanceAnchorUSD != 20 || saved.GeminiAPI.BalanceAnchorAt == nil {
		t.Fatalf("saved gemini anchor = %+v", saved.GeminiAPI)
	}
	got := g.call(http.MethodGet, geminiBalancePath, "", map[string]string{"X-AM-Token": uiSecret})
	if got.code != http.StatusOK || got.body["configured"] != true || got.body["remaining_usd"] != 20.0 || got.body["credit_exhausted"] != false {
		t.Fatalf("balance = %d %s", got.code, got.raw)
	}
	if !strings.Contains(g.read(g.configPath()), "balance_anchor_usd = 20") {
		t.Fatalf("anchor not persisted in config.toml:\n%s", g.read(g.configPath()))
	}
	g.noSecrets()
}
