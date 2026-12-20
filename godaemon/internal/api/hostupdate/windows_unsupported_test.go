package hostupdate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

type stubUpdater struct{ started int }

func (s *stubUpdater) Start(_ context.Context, _ http.Header, _ string, _, _ *string, _ cliupdate.Runner) (map[string]any, error) {
	s.started++
	return map[string]any{}, nil
}

type stubRunner struct{}

func (stubRunner) Install(context.Context, string, string, string, ports.HostFence) (string, error) {
	return "", nil
}

func (stubRunner) InstallerBusy(context.Context, string, string, ports.HostFence) (bool, error) {
	return false, nil
}

func (stubRunner) Version(context.Context, string, string, ports.HostFence) (string, error) {
	return "", nil
}

func (stubRunner) Restart(context.Context, reconcile.Scope, ports.HostFence) (map[string]any, error) {
	return nil, nil
}

func TestCLIUpdateRefusesOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()
	stub := &stubUpdater{}
	if err := Configure(Runtime{
		Updates:      stub,
		Runner:       stubRunner{},
		ClearAttempt: func(context.Context, string, string) {},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Reset)
	h := auth.Middleware(auth.Resolver{UIToken: auth.Fixed("test-token")})(http.HandlerFunc(postCLIUpdate))
	req := httptest.NewRequest(http.MethodPost, "/api/hosts/local/cli-update", strings.NewReader(`{"kind":"claude"}`))
	req.Header.Set("X-AM-Token", "test-token")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "unsupported_on_windows") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if stub.started != 0 {
		t.Fatalf("updater started %d times", stub.started)
	}
}
