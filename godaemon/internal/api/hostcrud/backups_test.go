package hostcrud

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const listOut = "AM_BK begin\nAM_BK backup 20261024T120000Z-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c4\nAM_BK file codex/config.toml overwrite\nAM_BK skipped 1\nAM_BK end\n"

func (h *harness) rebind(mut func(*Env)) {
	env := current.Load().env
	mut(&env)
	Bind(env)
}

func TestBaselineBackupsRunsTheListScriptAndShapesTheBody(t *testing.T) {
	h := newHarness(t, baseHost("box1", "me@box1"))
	var gotHost, gotScript string
	h.rebind(func(e *Env) {
		e.BackupList = BackupListVia(func(_ context.Context, host, script string) (string, error) {
			gotHost, gotScript = host, script
			return listOut, nil
		})
	})
	r := h.do((*Handlers).baselineBackups, auth.User, http.MethodGet, "/api/hosts/box1/baseline/backups", "", "name", "box1")
	if r.status != http.StatusOK || r.raw != `{"backups":[{"backup_id":"20261024T120000Z-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c4","created_at":"2026-10-24T12:00:00Z","files":[{"file":"codex/config.toml","restore":"overwrite"}]}],"skipped":1}` {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if gotHost != "box1" || !strings.Contains(gotScript, "AM_BK begin") {
		t.Fatal(gotHost)
	}
}

func TestBaselineBackupsMapsFailures(t *testing.T) {
	h := newHarness(t, baseHost("box1", "me@box1"))
	cases := []struct {
		out    string
		err    error
		status int
		check  func(map[string]any) bool
	}{
		{"", ErrHostNotFound, http.StatusNotFound, func(b map[string]any) bool { return b["what"] == "host" }},
		{"", ErrHostSuperseded, http.StatusConflict, func(b map[string]any) bool { return b["reason"] == "host_superseded" && b["error"] == "conflict" }},
		{"", errors.New("ssh: broken pipe"), http.StatusServiceUnavailable, func(b map[string]any) bool { return b["reason"] == "backup_list_failed" && b["error"] == "unavailable" }},
		{"AM_BK begin\n", nil, http.StatusServiceUnavailable, func(b map[string]any) bool { return b["reason"] == "backup_list_failed" }},
	}
	for _, c := range cases {
		h.rebind(func(e *Env) {
			e.BackupList = BackupListVia(func(context.Context, string, string) (string, error) { return c.out, c.err })
		})
		r := h.do((*Handlers).baselineBackups, auth.User, http.MethodGet, "/x", "", "name", "box1")
		if r.status != c.status || !c.check(r.body) {
			t.Fatalf("%v => %d %s", c.err, r.status, r.raw)
		}
	}
}

func TestRefreshToolsPassesTheBodyAndMapsErrors(t *testing.T) {
	h := newHarness(t, baseHost("box1", "me@box1"))
	h.rebind(func(e *Env) {
		e.RefreshTools = func(_ context.Context, host string) (map[string]any, error) {
			switch host {
			case "box1":
				return map[string]any{"name": host, "tools": []any{}}, nil
			case "gone":
				return nil, ErrHostNotFound
			default:
				return nil, ports.NewLcConflict("detect_busy", map[string]any{"host": host})
			}
		}
	})
	if r := h.do((*Handlers).refreshTools, auth.User, http.MethodPost, "/x", "", "name", "box1"); r.status != http.StatusOK || r.raw != `{"name":"box1","tools":[]}` {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := h.do((*Handlers).refreshTools, auth.User, http.MethodPost, "/x", "", "name", "gone"); r.status != http.StatusNotFound || r.body["what"] != "host" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := h.do((*Handlers).refreshTools, auth.User, http.MethodPost, "/x", "", "name", "busy"); r.status != http.StatusConflict || r.body["reason"] != "detect_busy" || r.body["host"] != "busy" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}
