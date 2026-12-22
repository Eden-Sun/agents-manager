package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/contract"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/server"
)

type liveAuthzFixture struct {
	handler http.Handler
	ids     contract.RoleIDs
	out     *modeTestSideEffects
	conn    *sql.DB
	calls   *[]string
	herdr   *portstest.CallLog
}

func newLiveAuthzFixture(t *testing.T) liveAuthzFixture {
	t.Helper()
	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(func() { db.CloseSharedRW(c.shadowRoot) })
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(func() {
		for i := len(c.onShutdown) - 1; i >= 0; i-- {
			c.onShutdown[i]()
		}
		c.state.Stop()
		c.state.Wait()
	})
	t.Cleanup(releaseRouteRuntimes)

	c.rt = newRuntimeSet(c)
	out := &modeTestSideEffects{}
	c.outbound.http = out
	c.outbound.ssh = out
	c.outbound.push = out
	c.outbound.stdio = out
	c.outbound.deployGit = out
	c.outbound.deployActions = out
	c.outbound.listen = func(context.Context, netip.AddrPort, bool) (net.Listener, error) {
		return nil, errors.New("test listener")
	}
	log := portstest.NewCallLog()
	herdr := portstest.NewFakeHerdrPort(log)
	c.rt.HostExec = modeTestHostExec{portstest.NewFakeHostExecPort(log)}
	c.rt.HerdrPort = modeTestHerdr{herdr}
	c.rt.PaneProbe = modeTestPaneProbe{portstest.NewFakePaneProbe()}
	closeMaintenanceOnCleanup(t, c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}

	const uiToken = "live-ui-token-0123456789abcdef"
	seed, ids, childPane := authzRoleSeed(uiToken)
	for _, stmt := range seed {
		if _, err := c.conn.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	sessKind := "id"
	herdr.SetAgent(ports.HerdrAgentInfo{Name: "bot-a-child", PaneID: childPane, AgentSession: &ports.HerdrAgentSession{Kind: &sessKind, Value: "sess-1"}})

	if err := os.MkdirAll(filepath.Join(c.shadowRoot, "outbox", ids.BotB), 0o700); err != nil {
		t.Fatal(err)
	}
	upstreamCalls := []string{}
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls = append(upstreamCalls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"unavailable","reason":"live_no_upstream"}`))
	})
	seedMaintenanceServices(t, c.shadowRoot)
	deps.Configure(deps.Deps{
		DB: c.conn, DataDir: c.shadowRoot, UIToken: auth.Fixed(uiToken),
		ServiceTokens:  auth.ServiceTokenSources(c.shadowRoot, serviceTokenIDs...),
		FleetOperators: c.fleetOperators, Standalone: true, Live: true, Upstream: upstream,
	})
	t.Cleanup(deps.Reset)
	c.state.Startup.SetReady(true)

	web := fstest.MapFS{"index.html": {Data: []byte("<!doctype html><html></html>")}}
	guard := access.Guard(access.Options{
		ExternalState: func() access.State { return access.Disabled },
		ExtraHosts:    access.ParseHosts(os.Getenv("AM_ALLOWED_HOSTS")),
		Upstream:      upstream,
	})
	handler := deps.MarkServed(guard(server.Standalone(web, shadowFallback(upstream), func(*http.Request) bool { return true })))
	return liveAuthzFixture{handler: handler, ids: ids, out: out, conn: c.conn, calls: &upstreamCalls, herdr: log}
}

func authzRoleSeed(uiToken string) ([]string, contract.RoleIDs, string) {
	const (
		botA       = "zr-bot-a"
		botAToken  = "zr-token-a"
		botB       = "zr-bot-b"
		projectA   = "pa"
		projectB   = "pb"
		childID    = "zr-child"
		childSpawn = "zr-child-spawn"
		childToken = "zr-child-token"
		childRun   = "zr-child-run"
		childPane  = "pane-zr-child"
		stamp      = "2026-12-01T00:00:00.000Z"
	)
	seed := []string{
		fmt.Sprintf("INSERT INTO projects(id,path,label,host,created_at) VALUES('%s','/tmp/pa','A','local','%s'),('%s','/tmp/pb','B','local','%s')", projectA, stamp, projectB, stamp),
		fmt.Sprintf("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by) VALUES('%s','%s','bot-a','claude','%s','%s','user'),('%s','%s','bot-b','claude','zr-token-b','%s','user'),('%s','%s','bot-a-child','claude','zr-token-child','%s','child')", botA, projectA, botAToken, stamp, botB, projectB, stamp, childID, projectA, stamp),
		fmt.Sprintf("UPDATE bots SET parent_bot_id='%s' WHERE id='%s'", botA, childID),
		fmt.Sprintf("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,herdr_session,native_session_id,started_at) VALUES('%s','%s','running','idle','%s','bot-a-child','test','sess-1','%s')", childRun, childID, childPane, stamp),
		fmt.Sprintf("INSERT INTO child_credentials(spawn_id,token_hash,parent_bot_id,child_name,host,herdr_session,pane_id,child_bot_id,run_id,state,created_at,expires_at) VALUES('%s','%s','%s','bot-a-child','local','test','%s','%s','%s','active','%s','2099-01-01T00:00:00.000Z')", childSpawn, relay.HashChildToken(childToken), botA, childPane, childID, childRun, stamp),
	}
	seed = append(seed, contract.RoleSeedSQL(botB, projectB)...)
	ids := contract.RoleIDs{
		BaseURL: "http://127.0.0.1", BotA: botA, BotAToken: botAToken, BotB: botB, ProjectB: projectB,
		UIToken: uiToken, ChildSpawn: childSpawn, ChildToken: childToken,
	}
	return seed, ids, childPane
}

func TestLiveAuthzMatrixAgreesWithRust(t *testing.T) {
	fx := newLiveAuthzFixture(t)
	handler, ids, out, upstreamCalls := fx.handler, fx.ids, fx.out, fx.calls

	want, err := contract.LoadRoleRows(filepath.Join("..", "..", "contract", contract.RoleFixture))
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]contract.RoleRow, len(want))
	unexpectedOutbound := 0
	for _, w := range want {
		req, err := ids.Request(w.RoleRequest)
		if err != nil {
			t.Fatal(err)
		}
		prevOut := out.count.Load()
		req.RemoteAddr = "127.0.0.1:1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if out.count.Load() > prevOut && !(w.Principal == "user" && w.Method == http.MethodGet && w.Path == "/api/deploy/status") {
			unexpectedOutbound += int(out.count.Load() - prevOut)
			t.Errorf("unexpected outbound side effect on %s %s %s (%d -> %d)", w.Principal, w.Method, w.Target, prevOut, out.count.Load())
		}
		res := rec.Result()
		body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		_ = res.Body.Close()
		row := contract.RoleRow{RoleRequest: w.RoleRequest, Status: res.StatusCode}
		if res.StatusCode >= 400 {
			row.Reason = contract.ReasonOf(body)
		}
		got[row.Key()] = row
	}

	var missing []string
	for _, w := range want {
		if w.Path == "/api" {
			continue
		}
		g := got[w.Key()]
		if g.Status == http.StatusNotFound && g.Reason == "route_not_found" {
			missing = append(missing, w.Method+" "+w.Path)
		}
	}
	slices.Sort(missing)
	missing = slices.Compact(missing)
	if len(missing) > 0 {
		t.Errorf("%d routes returned 404 route_not_found in ModeLive:\n%s", len(missing), strings.Join(missing, "\n"))
	}

	var diffs []string
	for _, d := range contract.CompareRoleRows(want, got) {
		key, _, _ := strings.Cut(d, ":")
		g := got[key]
		if g.Path == "/" && g.Status == http.StatusOK {
			continue
		}
		if contract.IsStricterGoAuthz(g) {
			continue
		}
		diffs = append(diffs, d)
	}
	sort.Strings(diffs)
	if len(diffs) > 0 {
		t.Errorf("%d authorization verdicts differ from Rust in ModeLive:\n%s", len(diffs), strings.Join(diffs, "\n"))
	}

	parentPrompt, err := ids.Request(contract.RoleRequest{Method: http.MethodPost, Path: "/api/bots/{id}/prompt", Principal: "child", Target: "/api/bots/$BOT_A/prompt", Body: "{"})
	if err != nil {
		t.Fatal(err)
	}
	parentPrompt.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, parentPrompt)
	if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
		t.Errorf("child prompting its own parent must pass auth in ModeLive, got %d %s", rec.Code, rec.Body.String())
	}

	if unexpectedOutbound != 0 {
		t.Errorf("authz probe triggered %d unexpected outbound side-effect calls", unexpectedOutbound)
	}
	t.Logf("%d ModeLive requests checked (upstream fallbacks: %d, total outbound: %d)", len(want), len(*upstreamCalls), out.count.Load())
}

func TestLiveAuthzCatchesUnregisteredRouteInFixture(t *testing.T) {
	rows, err := contract.LoadRoleRows(filepath.Join("..", "..", "contract", contract.RoleFixture))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range rows {
		seen[r.Method+" "+r.Path] = true
	}
	if !seen["GET /api/fs/dirs"] || !seen["POST /api/pending-questions/translate"] || !seen["POST /api/bots/{id}/credential/rotate"] {
		t.Fatal("role matrix fixture missing expected authz routes")
	}
	req := contract.RoleRequest{Method: "GET", Path: "/api/unregistered-probe", Principal: "user"}
	miss := contract.RoleRow{RoleRequest: req, Status: http.StatusNotFound, Reason: "route_not_found"}
	diffs := contract.CompareRoleRows(
		[]contract.RoleRow{{RoleRequest: req, Status: http.StatusOK}},
		map[string]contract.RoleRow{miss.Key(): miss},
	)
	if len(diffs) == 0 {
		t.Fatal("expected CompareRoleRows to flag unregistered route returning 404")
	}
}
