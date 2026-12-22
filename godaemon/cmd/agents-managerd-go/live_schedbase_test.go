package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	apischedules "github.com/Eden-Sun/agents-manager/godaemon/internal/api/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
)

type liveScheduleBaseExec struct {
	*portstest.FakeHostExecPort
	clones atomic.Int32
}

func (*liveScheduleBaseExec) PortMode() ports.Mode { return ports.ModeLive }

func (e *liveScheduleBaseExec) Exec(_ context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	if strings.Contains(script, `agy_copy_files clone-brain`) {
		e.clones.Add(1)
		return ports.ExecResult{Stdout: "AGY_CLONE_OK\n"}, nil
	}
	return ports.ExecResult{}, nil
}

func TestLiveScheduleBaseWiringCreatesAndRebindsIsolatedSnapshots(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "schedules")
	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(func() { c.state.Stop(); c.state.Wait() })
	t.Cleanup(releaseRouteRuntimes)
	t.Cleanup(apischedules.Reset)
	c.rt = newRuntimeSet(c)
	out := &modeTestSideEffects{}
	c.outbound.http = out
	c.outbound.ssh = out
	c.outbound.push = out
	c.outbound.stdio = out
	c.outbound.deployGit = out
	c.outbound.deployActions = out
	c.outbound.listen = func(context.Context, netip.AddrPort, bool) (net.Listener, error) {
		return nil, errors.New("unexpected listener")
	}
	calls := portstest.NewCallLog()
	exec := &liveScheduleBaseExec{FakeHostExecPort: portstest.NewFakeHostExecPort(calls)}
	c.rt.HostExec = exec
	c.rt.HerdrPort = modeTestHerdr{portstest.NewFakeHerdrPort(calls)}
	c.rt.PaneProbe = modeTestPaneProbe{portstest.NewFakePaneProbe()}
	closeMaintenanceOnCleanup(t, c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
	if c.schedules.live == nil || c.schedules.live.runner == nil {
		t.Fatal("live schedules did not assemble")
	}
	if base, ok := schedulesFrom(c).Base.(*schedules.BaseService); !ok || len(base.Missing()) != 0 {
		t.Fatalf("base source %T is incomplete", schedulesFrom(c).Base)
	}
	if !hasLoop(c, "schedules-poller") || !hasLoop(c, "agy-copy-sweep") {
		t.Fatal("base and schedules loops were not assembled")
	}
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO projects (id,path,label,host,created_at) VALUES ('p','/fake/project','fixture','local','2026-01-01T00:00:00Z')`,
		`INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,role) VALUES ('b','p','fixture','codex','fake-token','2026-01-01T00:00:00Z','scheduler')`,
		`INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,role) VALUES ('b2','p','fixture-two','codex','fake-token-two','2026-01-01T00:00:00Z','scheduler')`,
		`INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,role) VALUES ('agy','p','fixture-agy','agy','fake-token-agy','2026-01-01T00:00:00Z','scheduler')`,
		`INSERT INTO runs (id,bot_id,state,native_session_id,started_at,ended_at) VALUES ('r','b','stopped','fake-session','2026-01-01T00:00:00Z','2026-01-01T00:01:00Z')`,
		`INSERT INTO runs (id,bot_id,state,native_session_id,started_at,ended_at) VALUES ('r2','b2','stopped','fake-session-two','2026-01-01T00:00:00Z','2026-01-01T00:01:00Z')`,
		`INSERT INTO runs (id,bot_id,state,native_session_id,started_at,ended_at) VALUES ('ra','agy','stopped','fake-agy-session','2026-01-01T00:00:00Z','2026-01-01T00:01:00Z')`,
	} {
		if _, err := c.conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	upstreamCalls := 0
	deps.Configure(deps.Deps{DB: c.conn, DataDir: c.opts.dataDir, UIToken: auth.Fixed("fake-ui"), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		upstreamCalls++
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	for _, tc := range []struct{ method, body string }{{http.MethodGet, `"locked":false`}, {http.MethodPut, `"session_id":"fake-session"`}, {http.MethodGet, `"locked":true`}, {http.MethodDelete, `"locked":false`}, {http.MethodPut, `"session_id":"fake-session"`}} {
		req := httptest.NewRequest(tc.method, "/api/bots/b/base-snapshot", nil)
		req.Header.Set("X-AM-Token", "fake-ui")
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, req)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tc.body) {
			t.Fatalf("%s: status=%d body=%s", tc.method, w.Code, w.Body.String())
		}
	}
	lockSecond := httptest.NewRequest(http.MethodPut, "/api/bots/b2/base-snapshot", nil)
	lockSecond.Header.Set("X-AM-Token", "fake-ui")
	locked := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(locked, lockSecond)
	if locked.Code != http.StatusOK || !strings.Contains(locked.Body.String(), `"session_id":"fake-session-two"`) {
		t.Fatalf("second lock: status=%d body=%s", locked.Code, locked.Body.String())
	}
	agyLock := httptest.NewRequest(http.MethodPut, "/api/bots/agy/base-snapshot", nil)
	agyLock.Header.Set("X-AM-Token", "fake-ui")
	agyReply := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(agyReply, agyLock)
	if agyReply.Code != http.StatusOK || exec.clones.Load() != 1 {
		t.Fatalf("agy lock: status=%d body=%s clones=%d", agyReply.Code, agyReply.Body.String(), exec.clones.Load())
	}
	var copies int
	if err := c.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM agy_conversation_copies c JOIN bot_base_snapshots b ON c.id=b.session_id WHERE c.bot_id='agy' AND c.purpose='base'").Scan(&copies); err != nil || copies != 1 {
		t.Fatalf("agy registered base copies=%d error=%v", copies, err)
	}
	create := httptest.NewRequest(http.MethodPost, "/api/projects/p/schedules", strings.NewReader(`{"client_request_id":"fake-create","name":"fixture","prompt":"hello","bot_id":"b","tz":"UTC","spec":{"mode":"daily","time":"09:00"},"from_base":true}`))
	create.Header.Set("X-AM-Token", "fake-ui")
	create.Header.Set("Content-Type", "application/json")
	created := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(created, create)
	var schedule struct {
		ID string `json:"id"`
	}
	if created.Code != http.StatusOK || json.Unmarshal(created.Body.Bytes(), &schedule) != nil || schedule.ID == "" {
		t.Fatalf("create: status=%d body=%s", created.Code, created.Body.String())
	}
	c.state.Wait()
	rebindBody, err := json.Marshal(map[string]any{"schedule_ids": []string{schedule.ID}, "bot_id": "b2"})
	if err != nil {
		t.Fatal(err)
	}
	rebind := httptest.NewRequest(http.MethodPost, "/api/projects/p/schedules/rebind", strings.NewReader(string(rebindBody)))
	rebind.Header.Set("X-AM-Token", "fake-ui")
	rebind.Header.Set("Content-Type", "application/json")
	rebound := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(rebound, rebind)
	if rebound.Code != http.StatusOK {
		t.Fatalf("rebind: status=%d body=%s", rebound.Code, rebound.Body.String())
	}
	c.state.Wait()
	var botID string
	if err := c.conn.QueryRowContext(ctx, "SELECT bot_id FROM schedules WHERE id = ?", schedule.ID).Scan(&botID); err != nil || botID != "b2" {
		t.Fatalf("rebound bot=%s error=%v", botID, err)
	}
	c.state.Wait()
	if upstreamCalls != 0 || out.count.Load() != 0 {
		t.Fatalf("upstream=%d external=%d", upstreamCalls, out.count.Load())
	}
}
