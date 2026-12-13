package panes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

type closeHosts struct {
	fence ports.HostFence
	err   error
}

func (h closeHosts) ClientFor(context.Context, string) (ports.HostFence, ports.SessionID, error) {
	return h.fence, "current", h.err
}

func (closeHosts) SessionForHost(context.Context, string) string { return "current" }

type closeHerdr struct {
	*portstest.FakeHerdrPort
	mu     sync.Mutex
	shells map[string]ports.HerdrPaneShell
}

func (h *closeHerdr) PaneShell(ctx context.Context, f ports.HostFence, sess ports.SessionID, paneID string) (ports.HerdrPaneShell, error) {
	if _, err := h.FakeHerdrPort.PaneShell(ctx, f, sess, paneID); err != nil {
		return ports.HerdrPaneShell{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.shells[paneID], nil
}

type closeProbe struct {
	dump  string
	ports []uint16
}

func (p *closeProbe) Dump(context.Context, ports.HostID) (string, error) { return p.dump, nil }
func (p *closeProbe) ListenPorts(context.Context, ports.HostID, []int32) ([]uint16, bool, error) {
	return p.ports, true, nil
}

type closeSide struct{}

func (closeSide) ClearShellDraft(context.Context, string, string) {}
func (closeSide) AnnounceIfChanged(context.Context, string)       {}
func (closeSide) ForgetLive(string, string)                       {}

type closeEvents struct{}

func (closeEvents) Emit(context.Context, string, any) error { return nil }

func setupClosePaneTest(t *testing.T, hosts closeHosts) (*db.CoreStore, *closeHerdr, *closeProbe, *[]string) {
	t.Helper()
	store := authorityStore(t, "")
	herdr := &closeHerdr{FakeHerdrPort: portstest.NewFakeHerdrPort(portstest.NewCallLog()), shells: map[string]ports.HerdrPaneShell{}}
	probe := &closeProbe{}
	var reconciled []string
	svc, err := reconcile.NewPanes(reconcile.PaneDeps{
		Store:     store,
		Hosts:     hosts,
		Herdr:     herdr,
		Probe:     probe,
		Side:      closeSide{},
		Events:    closeEvents{},
		Reconcile: func(host string) { reconciled = append(reconciled, host) },
	})
	if err != nil {
		t.Fatal(err)
	}
	authSvc, err := NewAuthority(AuthorityDeps{
		Store:    store,
		Hosts:    authorityRoute{fence: &hosts.fence},
		Sessions: authorityRoute{},
		Herdr:    herdr,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := Configure(Runtime{Panes: svc, Authority: authSvc}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Reset)
	return store, herdr, probe, &reconciled
}

func insertTrackedPane(t *testing.T, store *db.CoreStore, paneID, workspace, tab string) {
	t.Helper()
	now := db.Now()
	err := store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(
			context.Background(),
			"INSERT INTO panes (pane_id, host, workspace_id, tab_id, kind, last_output_at, first_seen, last_seen) VALUES (?, 'local', ?, ?, 'shell', ?, ?, ?)",
			paneID, workspace, tab, now, now, now,
		)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func callClosePane(t *testing.T, paneID, query string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/panes/"+paneID+"/close"+query, nil)
	req.SetPathValue("id", paneID)
	rec := httptest.NewRecorder()
	pane(closePane).ServeHTTP(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json (%d): %s", rec.Code, rec.Body.String())
	}
	return rec.Code, body
}

func TestClosePaneEndpointGuardsReusedPaneAndPreservesProtections(t *testing.T) {
	t.Run("RefusesWorkspaceMismatchAndTriggersReconcile", func(t *testing.T) {
		store, herdr, probe, reconciled := setupClosePaneTest(t, closeHosts{fence: ports.HostFence{HostID: "local", Generation: 1}})
		insertTrackedPane(t, store, "w1:p1", "w1", "w1:t1")
		herdr.SetPane(ports.HerdrPaneInfo{ID: "w1:p1", WorkspaceID: "w2", TabID: "w1:t1"})
		pid := int64(500)
		herdr.shells["w1:p1"] = ports.HerdrPaneShell{ShellPID: &pid}
		probe.dump = "500 1 100 bash\n"

		status, body := callClosePane(t, "w1:p1", "?confirm=true")
		if status != http.StatusConflict || body["reason"] != "pane_reused" || body["message"] == "" {
			t.Fatalf("status=%d body=%v", status, body)
		}
		for _, c := range herdr.CallsSnapshot() {
			if c.Method == "pane.close" {
				t.Fatalf("must not close reused pane: %+v", c)
			}
		}
		if !reflect.DeepEqual(*reconciled, []string{"local"}) {
			t.Fatalf("reconciled=%v, want [local]", *reconciled)
		}
	})

	t.Run("RefusesTabMismatchAndTriggersReconcile", func(t *testing.T) {
		store, herdr, _, reconciled := setupClosePaneTest(t, closeHosts{fence: ports.HostFence{HostID: "local", Generation: 1}})
		insertTrackedPane(t, store, "w1:p1", "w1", "w1:t1")
		herdr.SetPane(ports.HerdrPaneInfo{ID: "w1:p1", WorkspaceID: "w1", TabID: "w1:t2"})

		status, body := callClosePane(t, "w1:p1", "")
		if status != http.StatusConflict || body["reason"] != "pane_reused" {
			t.Fatalf("status=%d body=%v", status, body)
		}
		if !reflect.DeepEqual(*reconciled, []string{"local"}) {
			t.Fatalf("reconciled=%v, want [local]", *reconciled)
		}
	})

	t.Run("RefusesQueryFailure", func(t *testing.T) {
		store, herdr, _, _ := setupClosePaneTest(t, closeHosts{fence: ports.HostFence{HostID: "local", Generation: 1}})
		insertTrackedPane(t, store, "w1:p1", "w1", "w1:t1")
		herdr.EnqueueErr("pane.get", errors.New("pane lookup failed"))

		status, body := callClosePane(t, "w1:p1", "?confirm=true")
		if status != http.StatusBadGateway || body["error"] != "upstream" {
			t.Fatalf("status=%d body=%v", status, body)
		}
	})

	t.Run("PreservesActiveRunProtection", func(t *testing.T) {
		store, herdr, _, _ := setupClosePaneTest(t, closeHosts{fence: ports.HostFence{HostID: "local", Generation: 1}})
		insertTrackedPane(t, store, "own", "w1", "w1:t1")
		herdr.SetPane(ports.HerdrPaneInfo{ID: "own", WorkspaceID: "w1", TabID: "w1:t1"})

		status, body := callClosePane(t, "own", "?confirm=true")
		if status != http.StatusForbidden || body["error"] != "agent_pane" {
			t.Fatalf("status=%d body=%v", status, body)
		}
	})

	t.Run("PreservesAgentPaneProtection", func(t *testing.T) {
		store, herdr, _, _ := setupClosePaneTest(t, closeHosts{fence: ports.HostFence{HostID: "local", Generation: 1}})
		insertTrackedPane(t, store, "w1:agent", "w1", "w1:t1")
		agent := "claude"
		herdr.SetPane(ports.HerdrPaneInfo{ID: "w1:agent", WorkspaceID: "w1", TabID: "w1:t1", Agent: &agent})

		status, body := callClosePane(t, "w1:agent", "?confirm=true")
		if status != http.StatusForbidden || body["error"] != "agent_pane" {
			t.Fatalf("status=%d body=%v", status, body)
		}
	})

	t.Run("PreservesServiceConfirmProtectionAndHostFence", func(t *testing.T) {
		store, herdr, probe, _ := setupClosePaneTest(t, closeHosts{fence: ports.HostFence{HostID: "local", Generation: 1}})
		insertTrackedPane(t, store, "w1:svc", "w1", "w1:t1")
		herdr.SetPane(ports.HerdrPaneInfo{ID: "w1:svc", WorkspaceID: "w1", TabID: "w1:t1"})
		pid := int64(500)
		herdr.shells["w1:svc"] = ports.HerdrPaneShell{ShellPID: &pid}
		probe.dump = "500 1 100 bash\n"
		probe.ports = []uint16{8080}

		status, body := callClosePane(t, "w1:svc", "")
		if status != http.StatusConflict || body["reason"] != "service_pane" {
			t.Fatalf("status=%d body=%v", status, body)
		}

		store, _, _, _ = setupClosePaneTest(t, closeHosts{err: ports.NewLcConflict("host_superseded", map[string]any{"host": "local"})})
		insertTrackedPane(t, store, "w1:svc", "w1", "w1:t1")
		status, body = callClosePane(t, "w1:svc", "?confirm=true")
		if status != http.StatusConflict || body["reason"] != "host_superseded" {
			t.Fatalf("status=%d body=%v", status, body)
		}
	})

	t.Run("AllowsMatchingPlainShellClose", func(t *testing.T) {
		store, herdr, probe, _ := setupClosePaneTest(t, closeHosts{fence: ports.HostFence{HostID: "local", Generation: 1}})
		insertTrackedPane(t, store, "w1:p1", "w1", "w1:t1")
		herdr.SetPane(ports.HerdrPaneInfo{ID: "w1:p1", WorkspaceID: "w1", TabID: "w1:t1"})
		pid := int64(500)
		herdr.shells["w1:p1"] = ports.HerdrPaneShell{ShellPID: &pid}
		probe.dump = "500 1 100 bash\n"

		status, body := callClosePane(t, "w1:p1", "")
		if status != http.StatusOK || body["closed"] != true {
			t.Fatalf("status=%d body=%v", status, body)
		}
	})
}
