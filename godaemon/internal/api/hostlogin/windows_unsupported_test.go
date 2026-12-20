package hostlogin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type stubInstaller struct{ started int }

func (s *stubInstaller) Start(_ context.Context, _, _ string, _ *string) (map[string]any, error) {
	s.started++
	return map[string]any{}, nil
}

func (s *stubInstaller) ViaBot(_ context.Context, _, _, _ string) (ports.PromptOut, error) {
	s.started++
	return ports.PromptOut{}, nil
}

func TestCLIInstallerRefusesLocalHostOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()
	stub := &stubInstaller{}
	Configure(Runtime{Installer: stub})
	t.Cleanup(Reset)
	h := auth.Middleware(auth.Resolver{UIToken: auth.Fixed("test-token")})(serve(installTool))
	req := httptest.NewRequest(http.MethodPost, "/api/hosts/local/install-tool", strings.NewReader(`{"kind":"claude"}`))
	req.SetPathValue("name", "local")
	req.Header.Set("X-AM-Token", "test-token")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "unsupported_on_windows") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if stub.started != 0 {
		t.Fatalf("installer started %d times", stub.started)
	}
}
