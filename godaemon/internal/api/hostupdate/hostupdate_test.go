package hostupdate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeUpdater struct{ starts int }

func (f *fakeUpdater) Start(context.Context, http.Header, string, *string, *string, cliupdate.Runner) (map[string]any, error) {
	f.starts++
	return map[string]any{"started": true}, nil
}

type fakeRunner struct{}

func (fakeRunner) Version(context.Context, string, string, ports.HostFence) (string, error) {
	return "", nil
}

func (fakeRunner) Install(context.Context, string, string, string, ports.HostFence) (string, error) {
	return "", nil
}

func (fakeRunner) InstallerBusy(context.Context, string, string, ports.HostFence) (bool, error) {
	return false, nil
}

func (fakeRunner) Restart(context.Context, reconcile.Scope, ports.HostFence) (map[string]any, error) {
	return nil, nil
}

type guardEnv struct {
	handler http.Handler
	updater *fakeUpdater
	cleared []string
}

func newGuardEnv(t *testing.T) *guardEnv {
	t.Helper()
	_, ro := testdb.Fresh(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1', '/tmp', 'P1', 'local', '2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bot1', 'p1', 'b1', 'claude', 'bot-tok', '2026-01-01T00:00:00.000Z');
`)
	e := &guardEnv{updater: &fakeUpdater{}}
	if err := Configure(Runtime{
		Updates: e.updater,
		Runner:  fakeRunner{},
		ClearAttempt: func(_ context.Context, host, kind string) {
			e.cleared = append(e.cleared, host+"/"+kind)
		},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Reset)
	e.handler = auth.Middleware(auth.Resolver{
		DB:            ro,
		UIToken:       auth.Fixed("ui-tok"),
		ServiceTokens: map[string]auth.Token{"svc": auth.Fixed("svc-tok")},
	})(http.HandlerFunc(postCLIUpdate))
	return e
}

func (e *guardEnv) post(t *testing.T, headers map[string]string, body string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/hosts/local/cli-update", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("name", "local")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	out := map[string]any{}
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("response is not JSON (%d): %s", w.Code, w.Body.String())
		}
	}
	return w.Code, out
}

func TestBotAndServiceCallersCannotClearTheAttemptRecordButTheUserCan(t *testing.T) {
	e := newGuardEnv(t)
	const valid = `{"kind":"codex","target_version":"0.157.0"}`

	code, out := e.post(t, map[string]string{"X-AM-Bot-Id": "bot1", "X-AM-Bot-Token": "bot-tok"}, valid)
	if code != http.StatusForbidden || out["reason"] != "ui_only" {
		t.Fatalf("bot caller: got %d %v, want 403 ui_only", code, out)
	}
	if len(e.cleared) != 0 {
		t.Fatalf("a refused bot caller cleared the attempt record: %v", e.cleared)
	}
	if e.updater.starts != 0 {
		t.Fatalf("a refused bot caller started %d installs", e.updater.starts)
	}

	code, out = e.post(t, map[string]string{"X-AM-Service-Id": "svc", "X-AM-Service-Token": "svc-tok"}, valid)
	if code != http.StatusForbidden {
		t.Fatalf("service caller: got %d %v, want 403", code, out)
	}
	if len(e.cleared) != 0 {
		t.Fatalf("a refused service caller cleared the attempt record: %v", e.cleared)
	}
	if e.updater.starts != 0 {
		t.Fatalf("a refused service caller started %d installs", e.updater.starts)
	}

	code, out = e.post(t, map[string]string{"X-AM-Token": "ui-tok"}, valid)
	if code != http.StatusAccepted || out["started"] != true {
		t.Fatalf("user caller: got %d %v, want 202 started", code, out)
	}
	if len(e.cleared) != 1 || e.cleared[0] != "local/codex" {
		t.Fatalf("the user caller must clear the attempt record exactly once: %v", e.cleared)
	}
	if e.updater.starts != 1 {
		t.Fatalf("the user caller started %d installs, want 1", e.updater.starts)
	}
}

func TestABadBodyIsRefusedBeforeTheAttemptRecordIsTouched(t *testing.T) {
	e := newGuardEnv(t)
	code, _ := e.post(t, map[string]string{"X-AM-Token": "ui-tok"}, `{"kind":`)
	if code != http.StatusBadRequest {
		t.Fatalf("malformed body: got %d, want 400", code)
	}
	if len(e.cleared) != 0 || e.updater.starts != 0 {
		t.Fatalf("a bad body cleared %v and started %d installs", e.cleared, e.updater.starts)
	}
}
