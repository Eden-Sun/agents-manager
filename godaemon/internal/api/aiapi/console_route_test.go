package aiapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/consolebalance"
)

type consoleConfig struct{ cfg config.Config }

func (c consoleConfig) Get() (config.Config, error) { return c.cfg, nil }
func (c consoleConfig) Update(context.Context, func(*config.Config) error) error {
	return errors.New("unused")
}

type consoleFiles struct {
	*localfs.FS
	t    *testing.T
	mode ports.Mode
}

func (f consoleFiles) PortMode() ports.Mode { return f.mode }
func (f consoleFiles) ReadFile(_ context.Context, path string, _ int64) ([]byte, error) {
	f.t.Errorf("read %s", path)
	return nil, errors.New("refused")
}

type consoleExec struct {
	ports.HostExecPort
	mode ports.Mode
}

func (e consoleExec) PortMode() ports.Mode { return e.mode }

type consoleHTTP struct{ mode ports.Mode }

func (h consoleHTTP) PortMode() ports.Mode { return h.mode }
func (consoleHTTP) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("refused")
}

func TestABalanceThisProcessCannotReadIsAnsweredPending(t *testing.T) {
	live, replay := ports.ModeLive, ports.ModeReplay
	pending := map[string]any{"status": "error", "error": "pending"}
	for name, row := range map[string]struct {
		files, outside ports.Mode
		login          bool
		want           map[string]any
	}{
		"nothing is live":                {replay, replay, true, pending},
		"only files are live":            {live, replay, true, pending},
		"files are not live":             {replay, live, true, pending},
		"this process reads the balance": {live, live, true, pending},
		"there is no login to read":      {replay, replay, false, map[string]any{"status": "not_configured"}},
	} {
		t.Run(name, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "state.json")
			if row.login {
				if err := os.WriteFile(state, []byte(`{"access_token":"eyJ.SECRET.x"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg := config.DefaultConfig()
			cfg.ClaudeAPI.ConsoleStateFile, cfg.OpenAIAPI.ConsoleStateFile, cfg.OpenAIAPI.Enabled = state, state, true
			files := consoleFiles{FS: localfs.New(), t: t, mode: row.files}
			now := func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }
			current.Store(&Runtime{
				Config: consoleConfig{cfg}, Files: files, Now: now,
				Console: &consolebalance.Service{Files: files, Exec: consoleExec{mode: row.outside}, HTTP: consoleHTTP{row.outside}},
			})
			t.Cleanup(Reset)
			unhandled := depstest.Live(t, deps.Deps{})
			for path, h := range map[string]handler{"/api/claude-api/balance": claudeBalance, "/api/openai-api/balance": openAIBalance} {
				w := httptest.NewRecorder()
				serve(h).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
				var body map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
					t.Fatalf("%s: %d %s: %v", path, w.Code, w.Body, err)
				}
				if w.Code != http.StatusOK || len(unhandled.Seen()) != 0 || !reflect.DeepEqual(body["console"], any(row.want)) {
					t.Fatalf("%s: got %d %s, unhandled %v; want %v", path, w.Code, w.Body, unhandled.Seen(), row.want)
				}
			}
		})
	}
}
