package miscreads

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type liveMem struct{ hosts []string }

func (m *liveMem) Sample(context.Context) memproc.MemSnapshot { return memproc.MemSnapshot{} }

func (m *liveMem) Processes(_ context.Context, host string) (memproc.MemProcesses, error) {
	m.hosts = append(m.hosts, host)
	return memproc.MemProcesses{Host: host, Processes: []memproc.MemProcess{}, SampledAt: "T"}, nil
}

type liveJudgeConfig struct{}

func (liveJudgeConfig) Get() (config.Config, error) { return config.Config{}, nil }

type liveKeys struct{}

func (liveKeys) ReadKey(context.Context, string) (string, error) { return "", errors.New("no key") }

func liveFixture(t *testing.T) (fx, *liveMem, *modelsContractFake) {
	t.Helper()
	_, ro := testdb.Fresh(t, seed)
	t.Setenv(deps.P2GroupsEnv, group)
	deps.Configure(deps.Deps{DB: ro, UIToken: auth.Fixed(uiToken), Standalone: true, Live: true, Upstream: http.NotFoundHandler()})
	t.Cleanup(deps.Reset)
	mem := &liveMem{}
	fake := &modelsContractFake{cache: map[string]map[string]any{}}
	current.Store(&Runtime{
		Known: func(_ context.Context, host string) bool { return host == "local" },
		Mem:   mem,
		Judge: &Judge{Config: liveJudgeConfig{}, Keys: liveKeys{}, Store: readOnlyBots{ro}},
		Models: &Models{Cache: fake, Lister: fake, Refresher: fake, Prefs: fake,
			BotHost: func(context.Context, string) (string, error) { return "local", nil },
			HasRole: func(context.Context, string) (bool, error) { return false, nil }},
	})
	t.Cleanup(Reset)
	var forwarded []string
	return fx{t: t, handler: routes.Handler(http.NotFoundHandler()), forwarded: &forwarded}, mem, fake
}

func TestLiveMiscReadsReadQueriesLikeAxumInsteadOfAnsweringNotFound(t *testing.T) {
	f, mem, fake := liveFixture(t)
	for _, tc := range []struct {
		target string
		status int
		has    string
	}{
		{"/api/mem/processes?host=far&host=local", http.StatusOK, `"host":"local"`},
		{"/api/mem/processes?host=local&x=%zz&y=%ff", http.StatusOK, `"host":"local"`},
		{"/api/judge/shadow?x=1&x=2&y=%zz", http.StatusOK, `"rows":[]`},
		{"/api/judge/shadow?limit=1&limit=2", http.StatusBadRequest, "duplicate field `limit`"},
		{"/api/models?kind=codex&refresh=1&x=%zz&y=1&y=2", http.StatusOK, `"refresh":true`},
		{"/api/models?kind=claude-api&y=1&y=2&z=%ff", http.StatusOK, `"source":"static"`},
		{"/api/models?kind=codex&kind=grok", http.StatusBadRequest, "duplicate field `kind`"},
		{"/api/models?host=local", http.StatusBadRequest, "missing field `kind`"},
	} {
		code, body := f.get(tc.target, asUser)
		if code != tc.status || !strings.Contains(body, tc.has) {
			t.Errorf("%s: got %d %s, want %d containing %s", tc.target, code, body, tc.status, tc.has)
		}
	}
	if strings.Join(mem.hosts, ",") != "local,local" {
		t.Errorf("mem sampled %v, want the last host of each query", mem.hosts)
	}
	if fake.calls != 1 {
		t.Errorf("model lister calls = %d, want 1", fake.calls)
	}
}
