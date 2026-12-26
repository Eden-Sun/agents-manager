package panes

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrport"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const authoritySeed = `
INSERT INTO projects (id,path,label,host,created_at) VALUES ('p','/p','P','local','t');
INSERT INTO bots (id,project_id,name,kind,hook_token,managed_by,parent_bot_id,created_at) VALUES
 ('parent','p','parent','claude','h1','user',NULL,'t'),
 ('child','p','child','claude','h2','child','parent','t'),
 ('peer','p','peer','claude','h3','user',NULL,'t');
INSERT INTO runs (id,bot_id,state,pane_id,herdr_session,started_at) VALUES
 ('rp','parent','running','own','current','t'),
 ('rc','child','running','kid','current','t'),
 ('ro','peer','running','other','current','t');
`

type authorityRoute struct {
	fence      *ports.HostFence
	err        error
	noSession  bool
	unroutable bool
}

func (r authorityRoute) Fence(context.Context, ports.HostID) (*ports.HostFence, error) {
	return r.fence, r.err
}

func (r authorityRoute) SessionForBot(db.Bot, string) (string, bool) {
	return "fallback", !r.noSession
}

func (r authorityRoute) SessionRoutable(host, session string) bool {
	return !r.unroutable && r.fence != nil && host == r.fence.HostID && session == "current"
}

func authorityStore(t *testing.T, edit string) *db.CoreStore {
	t.Helper()
	store, path := testdb.ShadowStore(t, authoritySeed)
	if edit == "" {
		return store
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(edit); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestPaneAuthorityChecksOwnershipAndFailsClosed(t *testing.T) {
	pane := func(id string) Request { return Request{Kind: "pane", Target: &id} }
	agent := func(name string) Request { return Request{Kind: "agent", Target: &name} }
	ptr := func(s string) *string { return &s }
	fence := ports.HostFence{HostID: "local", Generation: 2, Ticket: 3}
	parent := Caller{BotID: "parent"}
	childCredential := Caller{BotID: "parent", IsChildPrincipal: true}
	agentDenied := map[string]any{"error": "agent_pane_forbidden", "message": "請改用 herdr agent prompt"}
	rpcErr := errors.New("query failed")
	for _, tc := range []struct {
		name      string
		in        Request
		caller    Caller
		edit      string
		route     string
		failRPC   string
		wantKind  ports.LcErrorKind
		wantValue string
		pane      string
		calls     string
	}{
		{name: "TheParentMayUseItsOwnPane", in: pane("own"), pane: "own", calls: "pane.get agent.list"},
		{name: "TheParentMayUseItsChildsPane", in: pane("kid"), pane: "kid", calls: "pane.get agent.list"},
		{name: "TheParentMayUseAShell", in: pane("shell"), pane: "shell", calls: "pane.get agent.list"},
		{name: "AnAgentSelectorCanFindTheChildsPane", in: agent("child"), pane: "kid", calls: "agent.get pane.get agent.list"},
		{name: "TheChildCredentialMayUseItsOwnPane", in: pane("own"), caller: childCredential, pane: "own", calls: "pane.get agent.list"},
		{name: "TheChildCredentialMayUseAShell", in: pane("shell"), caller: childCredential, pane: "shell", calls: "pane.get agent.list"},
		{name: "ARegisteredPeerPaneIsDenied", in: pane("other"), pane: "other", calls: "pane.get agent.list", wantKind: ports.LcForbidden, wantValue: "agent_pane_forbidden"},
		{name: "AnUnadoptedAgentFromTheAgentListIsDenied", in: pane("unadopted"), pane: "unadopted", calls: "pane.get agent.list", wantKind: ports.LcForbidden, wantValue: "agent_pane_forbidden"},
		{name: "AnAgentReportedByPaneMetadataIsDenied", in: pane("metadata"), pane: "metadata", calls: "pane.get agent.list", wantKind: ports.LcForbidden, wantValue: "agent_pane_forbidden"},
		{name: "AnAgentSelectorCannotReachAPeersPane", in: agent("peer"), pane: "other", calls: "agent.get pane.get agent.list", wantKind: ports.LcForbidden, wantValue: "agent_pane_forbidden"},
		{name: "AChildCredentialCannotInheritParentAuthority", in: pane("kid"), caller: childCredential, pane: "kid", calls: "pane.get agent.list", wantKind: ports.LcForbidden, wantValue: "agent_pane_forbidden"},
		{name: "AChildBotCannotInheritParentAuthority", in: pane("other"), caller: Caller{BotID: "child"}, edit: "UPDATE bots SET managed_by='child',parent_bot_id='child' WHERE id='peer'", pane: "other", calls: "pane.get agent.list", wantKind: ports.LcForbidden, wantValue: "agent_pane_forbidden"},
		{name: "AChildOnAnotherHostIsDenied", in: pane("kid"), edit: "UPDATE runs SET host='elsewhere' WHERE id='rc'", pane: "kid", calls: "pane.get agent.list", wantKind: ports.LcForbidden, wantValue: "agent_pane_forbidden"},
		{name: "AChildInAnotherSessionIsDenied", in: pane("kid"), edit: "UPDATE runs SET herdr_session='elsewhere' WHERE id='rc'", pane: "kid", calls: "pane.get agent.list", wantKind: ports.LcForbidden, wantValue: "agent_pane_forbidden"},
		{name: "TheDeclaredSessionMustMatchTheRun", in: Request{Kind: "context", Session: ptr("fallback")}, wantKind: ports.LcForbidden, wantValue: "herdr_context_mismatch"},
		{name: "TheDeclaredMachineMustMatchTheProject", in: Request{Kind: "context", Machine: ptr("elsewhere")}, wantKind: ports.LcForbidden, wantValue: "herdr_context_mismatch"},
		{name: "TheRunsHostMustMatchTheProject", in: pane("own"), edit: "UPDATE runs SET host='elsewhere' WHERE id='rp'", wantKind: ports.LcForbidden, wantValue: "run_host_mismatch"},
		{name: "AnUnknownBotIsDenied", in: pane("shell"), caller: Caller{BotID: "missing"}, wantKind: ports.LcForbidden, wantValue: "bot_unavailable"},
		{name: "ADeletedBotIsDenied", in: pane("shell"), edit: "UPDATE bots SET deleted_at='t' WHERE id='parent'", wantKind: ports.LcForbidden, wantValue: "bot_unavailable"},
		{name: "AMissingProjectIsDenied", in: pane("shell"), edit: "DELETE FROM projects WHERE id='p'", wantKind: ports.LcForbidden, wantValue: "project_unavailable"},
		{name: "ADeletedProjectIsDenied", in: pane("shell"), edit: "UPDATE projects SET deleted_at='t' WHERE id='p'", wantKind: ports.LcForbidden, wantValue: "project_unavailable"},
		{name: "AHandedOffProjectIsDenied", in: pane("shell"), edit: "UPDATE projects SET handed_off_to='elsewhere' WHERE id='p'", wantKind: ports.LcForbidden, wantValue: "project_unavailable"},
		{name: "AnUnknownSelectorKindIsDenied", in: Request{Kind: "other", Target: ptr("shell")}, wantKind: ports.LcBad, wantValue: "unknown pane selector kind"},
		{name: "AnAbsentTargetIsDenied", in: Request{Kind: "pane"}, wantKind: ports.LcBad, wantValue: "target required"},
		{name: "AnEmptyTargetIsDenied", in: pane(""), wantKind: ports.LcBad, wantValue: "target required"},
		{name: "AnUnavailableFallbackSessionIsDenied", in: pane("shell"), route: "no session", wantKind: ports.LcUpstream, wantValue: "herdr session unavailable"},
		{name: "AnUnroutableRunSessionIsDenied", in: pane("shell"), route: "unroutable", wantKind: ports.LcUpstream, wantValue: "herdr session unavailable"},
		{name: "AMissingFenceIsDenied", in: pane("shell"), route: "no fence", wantKind: ports.LcUpstream, wantValue: "herdr session unavailable"},
		{name: "AFailedFenceLookupIsDeniedEvenIfItReturnsAFence", in: pane("shell"), route: "fence error", wantKind: ports.LcUpstream, wantValue: "herdr session unavailable"},
		{name: "AMissingAgentIsDenied", in: agent("missing"), calls: "agent.get", wantKind: ports.LcNotFound, wantValue: "agent"},
		{name: "AMissingPaneIsDenied", in: pane("missing"), pane: "missing", calls: "pane.get", wantKind: ports.LcNotFound, wantValue: "pane"},
		{name: "AFailedAgentLookupIsDenied", in: agent("child"), calls: "agent.get", failRPC: "agent.get", wantKind: ports.LcUpstream, wantValue: "query failed"},
		{name: "AFailedPaneLookupIsDenied", in: pane("shell"), pane: "shell", calls: "pane.get", failRPC: "pane.get", wantKind: ports.LcUpstream, wantValue: "query failed"},
		{name: "AFailedAgentListIsDenied", in: pane("shell"), pane: "shell", calls: "pane.get agent.list", failRPC: "agent.list", wantKind: ports.LcUpstream, wantValue: "query failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := authorityStore(t, tc.edit)
			h := portstest.NewFakeHerdrPort(portstest.NewCallLog())
			for _, id := range []string{"own", "kid", "other", "shell", "unadopted"} {
				h.SetPane(ports.HerdrPaneInfo{ID: id})
			}
			h.SetPane(ports.HerdrPaneInfo{ID: "metadata", Agent: ptr("external")})
			for name, id := range map[string]string{"child": "kid", "unadopted": "unadopted"} {
				h.SetAgent(ports.HerdrAgentInfo{Name: name, PaneID: id})
			}
			if tc.in.Kind == "agent" {
				h.SetAgent(ports.HerdrAgentInfo{Name: "peer", PaneID: "other"})
			}
			if tc.failRPC != "" {
				h.EnqueueErr(tc.failRPC, rpcErr)
			}
			route := authorityRoute{fence: &fence, noSession: tc.route == "no session", unroutable: tc.route == "unroutable"}
			switch tc.route {
			case "no fence":
				route.fence = nil
			case "fence error":
				route.err = rpcErr
			}
			a, err := NewAuthority(AuthorityDeps{Store: store, Hosts: route, Sessions: route, Herdr: h})
			if err != nil {
				t.Fatal(err)
			}
			caller := tc.caller
			if caller.BotID == "" {
				caller = parent
			}
			out, err := a.Authorize(context.Background(), caller, tc.in)
			if tc.wantKind == "" {
				if want := map[string]any{"allowed": true, "pane_id": tc.pane}; err != nil || !reflect.DeepEqual(out, want) {
					t.Fatalf("got %v, %v, want %v", out, err, want)
				}
			} else {
				requireAuthorityError(t, out, err, tc.wantKind, tc.wantValue)
				if tc.wantValue == "agent_pane_forbidden" {
					var lc *ports.LcError
					errors.As(err, &lc)
					if !reflect.DeepEqual(lc.Body, agentDenied) {
						t.Fatalf("denial body = %v", lc.Body)
					}
				}
			}
			wantCalls := []portstest.RecordedHerdrCall{}
			for _, method := range strings.Fields(tc.calls) {
				call := portstest.RecordedHerdrCall{Method: method, Fence: fence, Session: "current"}
				switch method {
				case "agent.get":
					call.Target = *tc.in.Target
				case "pane.get":
					call.PaneID = tc.pane
				}
				wantCalls = append(wantCalls, call)
			}
			if got := h.CallsSnapshot(); !reflect.DeepEqual(got, wantCalls) {
				t.Fatalf("herdr calls = %+v, want %+v", got, wantCalls)
			}
		})
	}
}

func TestNoBotMayWriteToThePaneOfABotOnThePhone(t *testing.T) {
	fence := ports.HostFence{HostID: "local", Generation: 2, Ticket: 3}
	h := portstest.NewFakeHerdrPort(portstest.NewCallLog())
	for id, name := range map[string]string{"own": "parent", "kid": "child", "shell": ""} {
		h.SetPane(ports.HerdrPaneInfo{ID: id})
		if name != "" {
			h.SetAgent(ports.HerdrAgentInfo{Name: name, PaneID: id})
		}
	}
	phone := ""
	route := authorityRoute{fence: &fence}
	a, err := NewAuthority(AuthorityDeps{Store: authorityStore(t, ""), Hosts: route, Sessions: route, Herdr: h, OnPhone: func(bot string) bool { return bot == phone }})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(caller Caller, kind, target string) (map[string]any, error) {
		return a.Authorize(context.Background(), caller, Request{Kind: kind, Target: &target})
	}
	self := Caller{BotID: "parent"}
	if _, err := ask(self, "pane", "own"); err != nil {
		t.Fatal("outside a call", err)
	}
	phone = "parent"
	for _, c := range []Caller{self, {BotID: "parent", IsChildPrincipal: true}} {
		for kind, target := range map[string]string{"pane": "own", "agent": "parent"} {
			out, err := ask(c, kind, target)
			requireAuthorityError(t, out, err, ports.LcForbidden, "phone_mode_pane_forbidden")
		}
	}
	out, err := ask(Caller{BotID: "peer"}, "pane", "own")
	requireAuthorityError(t, out, err, ports.LcForbidden, "phone_mode_pane_forbidden")
	for _, target := range []string{"kid", "shell"} {
		if _, err := ask(self, "pane", target); err != nil {
			t.Errorf("%s: %v", target, err)
		}
	}
	phone = "child"
	for kind, target := range map[string]string{"pane": "kid", "agent": "child"} {
		out, err := ask(self, kind, target)
		requireAuthorityError(t, out, err, ports.LcForbidden, "phone_mode_pane_forbidden")
	}
	if _, err := ask(self, "pane", "own"); err != nil {
		t.Fatal("the parent's own pane while its child is on the phone", err)
	}
}

func requireAuthorityError(t *testing.T, out map[string]any, err error, kind ports.LcErrorKind, value string) {
	t.Helper()
	var lc *ports.LcError
	if out != nil || !errors.As(err, &lc) || lc.Kind != kind {
		t.Fatalf("got %v, %v, want %s %q", out, err, kind, value)
	}
	got := lc.Message
	if kind == ports.LcForbidden {
		got, _ = lc.Body["error"].(string)
	}
	if !strings.Contains(got, value) {
		t.Fatalf("got %s %q, want %q", kind, got, value)
	}
}

type paneAuthorityRoutes struct{ sessionCalls int }

func (*paneAuthorityRoutes) HostClient(string) (*herdr.Client, bool) { return nil, true }
func (r *paneAuthorityRoutes) SessionClient(string, string) (*herdr.Client, bool) {
	r.sessionCalls++
	return nil, false
}

func TestPaneAuthorityRejectsAFenceCapturedBeforeReconnect(t *testing.T) {
	ctx := context.Background()
	store := authorityStore(t, "UPDATE projects SET host='remote' WHERE id='p'")
	manager := hostauth.New(t.TempDir(), hostauth.Hooks{})
	manager.Apply([]hosts.HostCfg{{Name: "remote", SSH: "unused", HerdrSession: "current"}})
	old, err := manager.Fence(ctx, "remote")
	if err != nil || old == nil {
		t.Fatalf("capture fence: %v, %v", old, err)
	}
	if _, ok := manager.Reconnect("remote"); !ok {
		t.Fatal("reconnect failed")
	}
	routes := &paneAuthorityRoutes{}
	route := authorityRoute{fence: old}
	a, err := NewAuthority(AuthorityDeps{Store: store, Hosts: route, Sessions: route, Herdr: &herdrport.Port{Authority: manager, Routes: routes}})
	if err != nil {
		t.Fatal(err)
	}
	target := "shell"
	out, err := a.Authorize(ctx, Caller{BotID: "parent"}, Request{Kind: "pane", Target: &target})
	requireAuthorityError(t, out, err, ports.LcUpstream, "fence is stale")
	if routes.sessionCalls != 0 {
		t.Fatalf("session client lookups = %d, want zero", routes.sessionCalls)
	}
}

func TestPaneAuthorityDeniesAFailedDatabaseQuery(t *testing.T) {
	store := authorityStore(t, "")
	h := portstest.NewFakeHerdrPort(portstest.NewCallLog())
	route := authorityRoute{fence: &ports.HostFence{HostID: "local", Generation: 1}}
	a, err := NewAuthority(AuthorityDeps{Store: store, Hosts: route, Sessions: route, Herdr: h})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	target := "shell"
	out, err := a.Authorize(ctx, Caller{BotID: "parent"}, Request{Kind: "pane", Target: &target})
	requireAuthorityError(t, out, err, ports.LcUpstream, "context canceled")
	if got := h.CallsSnapshot(); len(got) != 0 {
		t.Fatalf("herdr calls = %+v, want zero", got)
	}
}

func TestPaneAuthorityRejectsAUserBeforeTalkingToHerdr(t *testing.T) {
	h := portstest.NewFakeHerdrPort(portstest.NewCallLog())
	route := authorityRoute{fence: &ports.HostFence{HostID: "local", Generation: 1}}
	a, err := NewAuthority(AuthorityDeps{Store: authorityStore(t, ""), Hosts: route, Sessions: route, Herdr: h})
	if err != nil {
		t.Fatal(err)
	}
	if err := Configure(Runtime{Panes: &reconcile.Panes{}, Authority: a}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Reset)
	req := httptest.NewRequest(http.MethodPost, "/api/pane-authorize", strings.NewReader(`{"kind":"pane","target":"shell"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AM-Token", "test-ui-token")
	rec := httptest.NewRecorder()
	auth.Middleware(auth.Resolver{UIToken: auth.Fixed("test-ui-token")})(http.HandlerFunc(authorize)).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || rec.Body.String() != `{"error":"forbidden"}` {
		t.Fatalf("got HTTP %d %s", rec.Code, rec.Body.String())
	}
	if calls := h.CallsSnapshot(); len(calls) != 0 {
		t.Fatalf("herdr calls = %+v, want zero", calls)
	}
}

type cancelingAuthorityHerdr struct {
	*portstest.FakeHerdrPort
	cancel context.CancelFunc
}

func (h cancelingAuthorityHerdr) AgentList(ctx context.Context, fence ports.HostFence, session ports.SessionID) ([]ports.HerdrAgentInfo, error) {
	agents, err := h.FakeHerdrPort.AgentList(ctx, fence, session)
	h.cancel()
	return agents, err
}

func TestPaneAuthorityDeniesAFailedOwnershipQuery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := cancelingAuthorityHerdr{FakeHerdrPort: portstest.NewFakeHerdrPort(portstest.NewCallLog()), cancel: cancel}
	h.SetPane(ports.HerdrPaneInfo{ID: "shell"})
	fence := ports.HostFence{HostID: "local", Generation: 1}
	route := authorityRoute{fence: &fence}
	a, err := NewAuthority(AuthorityDeps{Store: authorityStore(t, ""), Hosts: route, Sessions: route, Herdr: h})
	if err != nil {
		t.Fatal(err)
	}
	target := "shell"
	out, err := a.Authorize(ctx, Caller{BotID: "parent"}, Request{Kind: "pane", Target: &target})
	requireAuthorityError(t, out, err, ports.LcUpstream, "context canceled")
	want := []portstest.RecordedHerdrCall{
		{Method: "pane.get", Fence: fence, Session: "current", PaneID: target},
		{Method: "agent.list", Fence: fence, Session: "current"},
	}
	if got := h.CallsSnapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("herdr calls = %+v, want %+v", got, want)
	}
}
