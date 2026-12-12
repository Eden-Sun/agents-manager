package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const l39Pane = "w1:p1"

type l39PaneAPI struct {
	*core
	herdr   *portstest.FakeHerdrPort
	handler http.Handler
	session string
	fence   ports.HostFence
}

func l39Core(t *testing.T) *l39PaneAPI {
	t.Helper()
	w := &l39PaneAPI{herdr: portstest.NewFakeHerdrPort(portstest.NewCallLog())}
	saved := domains
	defer func() { domains = saved }()
	at := slices.IndexFunc(saved, func(d domain) bool { return d.name == "runners" })
	domains = slices.Insert(slices.Clone(saved), at, domain{"test pane ports", func(c *core) error {
		fence, err := c.hosts.auth.CurrentFence(context.Background(), "local")
		if err != nil {
			return err
		}
		if fence == nil {
			return errors.New("no local fence")
		}
		w.fence, w.session = *fence, c.hosts.sessions.LocalSession
		hosts := portstest.NewFakeHostRuntime(portstest.NewCallLog())
		hosts.SetConnected(*fence, w.session, true)
		c.rt.HostRuntime, c.rt.HerdrPort = hosts, w.herdr
		c.rt.PaneProbe = portstest.NewFakePaneProbe()
		return nil
	}})
	w.core = shadowCore(t, nil)
	l12Exec(t, w.core, l12Seed+`
INSERT INTO panes (pane_id,host,kind,owned_by,last_output_at,first_seen,last_seen,cwd,foreground,listen_ports)
VALUES ('w1:p1','local','shell','user','t','t','t','/work/app','bun run dev','3200');
INSERT INTO bots (id,project_id,name,kind,inject_hooks,hook_token,created_at) VALUES ('peer','p','peer','claude',1,'peer-token','t');
`)
	w.herdr.SetPane(ports.HerdrPaneInfo{ID: l39Pane})
	t.Setenv(deps.P2GroupsEnv, "panes")
	deps.Configure(deps.Deps{DB: w.conn, UIToken: auth.Fixed("pane-ui-token"), Standalone: true,
		Upstream: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected upstream request %s %s", r.Method, r.URL.Path)
			rw.WriteHeader(http.StatusTeapot)
		})})
	t.Cleanup(deps.Reset)
	w.handler = routes.Handler(http.NotFoundHandler())
	return w
}

func (w *l39PaneAPI) request(t *testing.T, method, path, jsonBody string, bot bool, status int) map[string]any {
	t.Helper()
	r := httptest.NewRequest(method, "/api/panes/"+path, strings.NewReader(jsonBody))
	if jsonBody != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if bot {
		r.Header.Set("X-AM-Bot-Id", "peer")
		r.Header.Set("X-AM-Bot-Token", "peer-token")
	} else {
		r.Header.Set("X-AM-Token", "pane-ui-token")
	}
	rec := httptest.NewRecorder()
	w.handler.ServeHTTP(rec, r)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != status {
		t.Fatalf("%s %s returned %d %s, want %d", method, path, rec.Code, rec.Body, status)
	}
	return body
}

func (w *l39PaneAPI) assertCalls(t *testing.T, after int, want ...string) {
	t.Helper()
	var methods []string
	for _, got := range w.herdr.CallsSnapshot()[after:] {
		if got.PaneID != l39Pane || got.Session != w.session || !got.Fence.SameAuthority(w.fence) {
			t.Fatalf("unexpected herdr call: %+v", got)
		}
		methods = append(methods, got.Method)
	}
	if !slices.Equal(methods, want) {
		t.Fatalf("herdr methods = %v, want %v", methods, want)
	}
}

func TestTrackedPaneCloseChecksLiveStateBeforeTakingAction(t *testing.T) {
	for _, tc := range []struct {
		name, query, response string
		status                int
		calls                 []string
		setup                 func(*l39PaneAPI)
	}{
		{name: "AnActiveRunBlocksCloseEvenWithConfirmation", query: "?confirm=true", response: "agent_pane", status: http.StatusForbidden,
			setup: func(w *l39PaneAPI) {
				l12Exec(t, w.core, "UPDATE runs SET pane_id=?,herdr_session=? WHERE id='r'", l39Pane, w.session)
			}},
		{name: "AHerdrAgentBlocksCloseEvenWithConfirmation", query: "?confirm=true", response: "agent_pane", status: http.StatusForbidden,
			calls: []string{"pane.get"}, setup: func(w *l39PaneAPI) {
				agent := "external"
				w.herdr.SetPane(ports.HerdrPaneInfo{ID: l39Pane, Agent: &agent})
			}},
		{name: "AFailedLiveLookupBlocksClose", query: "?confirm=true", response: "upstream", status: http.StatusBadGateway,
			calls: []string{"pane.get"}, setup: func(w *l39PaneAPI) {
				w.herdr.SetPane(ports.HerdrPaneInfo{ID: l39Pane})
				w.herdr.EnqueueErr("pane.get", errors.New("lookup failed"))
			}},
		{name: "AnUnverifiedShellNeedsConfirmation", response: "conflict", status: http.StatusConflict,
			calls: []string{"pane.get", "pane.shell"}},
		{name: "ARefusedCloseKeepsTheTrackedPane", query: "?confirm=true", response: "upstream", status: http.StatusBadGateway,
			calls: []string{"pane.get", "pane.shell", "pane.get"}},
		{name: "AnUnverifiedCloseKeepsTheTrackedPane", query: "?confirm=true", response: "upstream", status: http.StatusBadGateway,
			calls: []string{"pane.get", "pane.shell", "pane.get"}, setup: func(w *l39PaneAPI) {
				w.herdr.EnqueueErr("pane.get", nil, errors.New("cannot verify close"))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := l39Core(t)
			if tc.setup != nil {
				tc.setup(w)
			}
			before := len(w.herdr.CallsSnapshot())
			denied := w.deny.CallsFor("pane.close")
			body := w.request(t, http.MethodPost, l39Pane+"/close"+tc.query, "", false, tc.status)
			if body["error"] != tc.response || body["closed"] != nil {
				t.Fatalf("error response = %v", body)
			}
			if tc.response == "conflict" && (body["unverified"] != true || body["reason"] != "service_pane") {
				t.Fatalf("confirmation response = %v", body)
			}
			var wantDenied int64
			if len(tc.calls) == 3 {
				wantDenied = 1
			}
			if got := w.deny.CallsFor("pane.close") - denied; got != wantDenied {
				t.Fatalf("close attempts at the shadow guard = %d, want %d", got, wantDenied)
			}
			w.assertCalls(t, before, tc.calls...)
			l12Want(t, "tracked pane", l12Rows(t, w.core, "SELECT kind||'/'||owned_by||'/'||gc_optin FROM panes"), "shell/user/0")
		})
	}
}

func TestOnlyAUserMayAdoptCloseFocusOrAliasAPane(t *testing.T) {
	for _, tc := range []struct {
		method, action, pattern, body string
	}{
		{http.MethodPost, "adopt", "adopt", `{"owner_bot_id":"peer","allow_gc":true}`},
		{http.MethodPost, "close?confirm=true", "close", ""},
		{http.MethodPost, "focus", "focus", ""},
		{http.MethodPut, "alias", "alias", `{"alias":"other"}`},
	} {
		t.Run(tc.pattern, func(t *testing.T) {
			w := l39Core(t)
			if access, ok := deps.AccessOf(tc.method, "/api/panes/{id}/"+tc.pattern); !ok || access != deps.UserOnly {
				t.Errorf("route access = %v, exists = %v", access, ok)
			}
			before := w.deny.Calls()
			body := w.request(t, tc.method, l39Pane+"/"+tc.action, tc.body, true, http.StatusForbidden)
			if body["error"] != "forbidden" || body["reason"] != "user_only" {
				t.Fatalf("denial response = %v", body)
			}
			w.assertCalls(t, 0)
			if w.deny.Calls() != before {
				t.Fatal("a refused bot request reached an external action")
			}
			l12Want(t, "pane ownership", l12Rows(t, w.core, "SELECT owned_by||'/'||gc_optin||'/'||COALESCE(owner_bot_id,'') FROM panes"), "user/0/")
			l12Want(t, "aliases", l12Rows(t, w.core, "SELECT alias FROM pane_aliases"))
		})
	}
}

func TestShadowPaneFocusStopsBeforeTheHerdrCall(t *testing.T) {
	w := l39Core(t)
	denied := w.deny.CallsFor("pane.focus")
	body := w.request(t, http.MethodPost, l39Pane+"/focus", "", false, http.StatusBadGateway)
	if body["error"] != "upstream" || w.deny.CallsFor("pane.focus") != denied+1 {
		t.Fatalf("focus response = %v, guard calls = %d", body, w.deny.CallsFor("pane.focus")-denied)
	}
	w.assertCalls(t, 0)
}

func TestAPaneAliasSurvivesRecreationAndCanBeCleared(t *testing.T) {
	w := l39Core(t)
	wantAlias := func(pane, want string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/panes", nil)
		r.Header.Set("X-AM-Token", "pane-ui-token")
		rec := httptest.NewRecorder()
		w.handler.ServeHTTP(rec, r)
		var body struct {
			Panes []struct {
				ID    string  `json:"pane_id"`
				Alias *string `json:"alias"`
			} `json:"panes"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK || len(body.Panes) != 1 {
			t.Fatalf("pane listing = %d %s", rec.Code, rec.Body)
		}
		got := body.Panes[0]
		if got.ID != pane || (want == "" && got.Alias != nil) || (want != "" && (got.Alias == nil || *got.Alias != want)) {
			t.Fatalf("want pane %q alias %q, listing = %s", pane, want, rec.Body)
		}
	}
	body := w.request(t, http.MethodPut, l39Pane+"/alias", `{"alias":"  service  "}`, false, http.StatusOK)
	if body["alias"] != "service" {
		t.Fatalf("save response = %v", body)
	}
	l12Exec(t, w.core, "UPDATE panes SET pane_id='rebuilt',foreground='node next dev'")
	wantAlias("rebuilt", "service")
	if body := w.request(t, http.MethodPut, "rebuilt/alias", `{"alias":" "}`, false, http.StatusOK); body["alias"] != nil {
		t.Fatalf("clear response = %v", body)
	}
	wantAlias("rebuilt", "")
	w.assertCalls(t, 0)
}
