package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/coder/websocket"
)

type liveKidHerdr struct{ modeTestHerdr }

func (h liveKidHerdr) AgentGet(ctx context.Context, f ports.HostFence, s ports.SessionID, target string) (*ports.HerdrAgentInfo, error) {
	agents, err := h.AgentList(ctx, f, s)
	for _, a := range agents {
		if a.PaneID == target || a.Name == target {
			return &a, nil
		}
	}
	return nil, err
}

func (h liveKidHerdr) PaneReadANSI(ctx context.Context, f ports.HostFence, s ports.SessionID, pane string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	r, err := h.modeTestHerdr.PaneReadANSI(ctx, f, s, pane, source, lines)
	r.PaneID = pane
	r.Source = string(source)
	r.Format = "ansi"
	return r, err
}

type liveKid struct {
	c     *core
	h     http.Handler
	fake  *portstest.FakeHerdrPort
	proof http.Header
}

func newLiveKid(t *testing.T) *liveKid {
	t.Helper()
	opts := liveFixture(t)
	if err := os.MkdirAll(filepath.Dir(defaultDataDir()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(opts.dataDir, defaultDataDir()); err != nil {
		t.Fatal(err)
	}
	c, err := newLiveCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.shutdown(nil) })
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
	c.rt.HerdrPort = liveKidHerdr{modeTestHerdr{herdr}}
	c.rt.PaneProbe = modeTestPaneProbe{portstest.NewFakePaneProbe()}
	closeMaintenanceOnCleanup(t, c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	c.publishWS()
	c.state.Startup.SetReady(true)
	session, ok := c.hosts.sessions.SessionForHost("local")
	if !ok {
		t.Fatal("no session")
	}
	apibotExec(t, c, `INSERT INTO projects(id,path,label,host,created_at) VALUES('p','/fake','A','local','t');
 INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by,parent_bot_id) VALUES('parent','p','parent','claude','fake-parent','t','user',NULL),('kid','p','parent-kid','claude','fake-kid','t','child','parent');
 INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,native_session_id,started_at) VALUES('rp','parent','running','working','w1:p1','parent','p1','2026-01-01T00:00:00Z'),('rk','kid','running','idle','w1:p2','parent-kid','p2','2026-01-01T00:00:00Z');
 INSERT INTO conversations(id,bot_id,created_at) VALUES('cp','parent','t'),('ck','kid','t');
 INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('tp','cp','rp','web','in_flight','ok','2026-01-01T00:00:01Z')`)
	apibotExec(t, c, "UPDATE runs SET herdr_session=?", session)
	apibotExec(t, c, `INSERT INTO child_credentials(spawn_id,token_hash,parent_bot_id,child_name,host,herdr_session,pane_id,child_bot_id,run_id,state,created_at,expires_at) VALUES('spawn',?,'parent','parent-kid','local',?,'w1:p2','kid','rk','active','2026-01-01T00:00:00Z','2099-01-01T00:00:00Z')`, relay.HashChildToken("fake-child"), session)
	e := &liveKid{c, c.liveHandler(fstest.MapFS{}), herdr, http.Header{}}
	e.agent("parent", "p1")
	e.agent("parent-kid", "p2")
	herdr.SetANSIScreen("w1:p2", "────────────────────\n❯ draft\n────────────────────\n  ? for shortcuts\n")
	e.proof.Set("X-AM-Child-Spawn-Id", "spawn")
	e.proof.Set("X-AM-Child-Token", "fake-child")
	return e
}

func (e *liveKid) agent(name, id string) {
	kind := "id"
	pane := "w1:" + id
	e.fake.SetPane(ports.HerdrPaneInfo{ID: pane, WorkspaceID: "w1", Agent: &name})
	e.fake.SetAgent(ports.HerdrAgentInfo{Name: name, PaneID: pane, AgentSession: &ports.HerdrAgentSession{Kind: &kind, Value: id}})
}

func (e *liveKid) call(t *testing.T, path, body string, headers http.Header, want int) string {
	t.Helper()
	method := "POST"
	if body == "" {
		method = "GET"
	}
	r := httptest.NewRequest(method, "http://127.0.0.1:45678"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header = headers.Clone()
	if strings.HasPrefix(body, "{") {
		r.Header.Set("Content-Type", "application/json")
	} else if body != "" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s got %d %s want %d", path, w.Code, w.Body, want)
	}
	return w.Body.String()
}

func (e *liveKid) prompt(t *testing.T, id string) {
	t.Helper()
	e.call(t, "/api/bots/parent/prompt", `{"text":"private note","client_request_id":"live-note","queue_if_busy":true}`, e.proof, 200)
	l12Want(t, "sender", l12Rows(t, e.c, "SELECT relay_from FROM messages WHERE conversation_id='cp' AND role='user'"), id)
}

func TestLiveChildRoutes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("live fixture symlinks the data dir at the default path; Windows symlink creation in the profile differs")
	}
	e := newLiveKid(t)
	for _, route := range []string{"messages", "composer-draft", "pending-question"} {
		t.Run(route, func(t *testing.T) {
			e.call(t, "/api/bots/parent/"+route, "", e.proof, 403)
			raw := e.call(t, "/api/bots/kid/"+route, "", e.proof, 200)
			if route == "composer-draft" && !strings.Contains(raw, `"draft":"draft"`) {
				t.Fatalf("wrong draft: %s", raw)
			}
		})
	}
	t.Run("pane", func(t *testing.T) {
		e.call(t, "/api/pane-authorize", `{"kind":"context","machine":"other"}`, e.proof, 403)
		e.call(t, "/api/pane-authorize", `{"kind":"pane","target":"w1:p1"}`, e.proof, 403)
		e.call(t, "/api/pane-authorize", `{"kind":"pane","target":"w1:p2"}`, e.proof, 200)
	})
	t.Run("prompt", func(t *testing.T) {
		e.call(t, "/api/bots/kid/prompt", `{"text":"wrong"}`, e.proof, 403)
		e.call(t, "/api/bots/parent/prompt", `{"text":"wrong","relay_from":"parent"}`, e.proof, 403)
		e.call(t, "/api/bots/parent/prompt", `{"text":"wrong","send_now":true}`, e.proof, 403)
		e.prompt(t, "kid")
	})
	for path, body := range map[string]string{
		"/relay/kids":        "bot_id=parent",
		"/relay/spawn/claim": "bot_id=parent&parent_run_id=rp&pane_id=w1:p9",
		"/relay/announce":    "bot_id=parent&to_agent=bot:kid&text=hello",
		"/hook/claude":       `{"bot_id":"parent","run_id":"rp","provider":"claude","received_at":"2026-01-01T00:00:00Z","payload":{"hook_event_name":"Notification","message":"hello"}}`,
	} {
		t.Run(path, func(t *testing.T) {
			e.call(t, path, body, e.proof, 401)
			h := e.proof.Clone()
			h.Set("X-AM-Bot-Token", "fake-parent")
			e.call(t, path, body, h, 200)
		})
	}
	for _, action := range []string{"acquire", "renew", "release"} {
		t.Run(action, func(t *testing.T) {
			const base = "/build-slots/"
			holder := "holder=fixture-" + action
			h := http.Header{}
			if action == "acquire" {
				e.call(t, base+action, holder, e.proof, 403)
				h = e.proof.Clone()
			}
			h.Set("X-AM-Bot-Token", "fake-parent")
			raw := e.call(t, base+"acquire", holder+"&bot_id=parent", h, 200)
			var lease struct{ Token string }
			if json.Unmarshal([]byte(raw), &lease) != nil || lease.Token == "" {
				t.Fatal("missing lease")
			}
			valid := holder + "&token=" + url.QueryEscape(lease.Token)
			switch action {
			case "renew":
				e.call(t, base+action, holder+"&token=wrong", e.proof, 403)
				e.call(t, base+action, valid, e.proof, 200)
			case "release":
				e.call(t, base+action, holder+"&token=", e.proof, 403)
				e.call(t, base+action, holder+"&token=wrong", e.proof, 200)
				e.call(t, base+"renew", valid, http.Header{}, 200)
				e.call(t, base+action, valid, e.proof, 200)
				e.call(t, base+"renew", valid, http.Header{}, 404)
				return
			}
			e.call(t, base+"release", valid, http.Header{}, 200)
		})
	}
	t.Run("shell", func(t *testing.T) {
		s := httptest.NewServer(e.h)
		defer s.Close()
		ui, err := deps.Current().UIToken.Current()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		for _, h := range []http.Header{e.proof, nil} {
			ws, res, err := websocket.Dial(ctx, s.URL+"/api/hosts/local/shells/w1:p1/stream?token="+url.QueryEscape(ui), &websocket.DialOptions{HTTPHeader: h})
			if ws != nil {
				ws.CloseNow()
			}
			if h != nil {
				if err == nil || res == nil || res.StatusCode != 401 {
					t.Fatalf("mixed proof: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestLiveChildRoutesSpawn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("live fixture symlinks the data dir at the default path; Windows symlink creation in the profile differs")
	}
	e := newLiveKid(t)
	e.fake.SetPane(ports.HerdrPaneInfo{ID: "w1:p3", WorkspaceID: "w1"})
	parent := http.Header{}
	parent.Set("X-AM-Bot-Token", "fake-parent")
	const base = "bot_id=parent&purpose=agent&pane_id=w1:p3"
	raw := e.call(t, "/relay/spawn/begin", base+"&kind=claude&child_name=parent-new", parent, 200)
	var issued map[string]any
	if err := json.Unmarshal([]byte(raw), &issued); err != nil {
		t.Fatal(err)
	}
	e.proof.Set("X-AM-Child-Spawn-Id", issued["spawn_id"].(string))
	e.proof.Set("X-AM-Child-Token", issued["child_token"].(string))
	if raw := e.call(t, "/api/bots/parent/prompt", `{"text":"too soon"}`, e.proof, 409); !strings.Contains(raw, "child_not_registered") {
		t.Fatal(raw)
	}
	e.agent("parent-new", "p3")
	e.fake.SetSnapshot(json.RawMessage(`{"panes":[{"pane_id":"w1:p1","agent":"parent"},{"pane_id":"w1:p2","agent":"parent-kid"},{"pane_id":"w1:p3","agent":"parent-new"}],"workspaces":[{"workspace_id":"w1"}]}`))
	e.call(t, "/relay/spawn/finish", base+"&permit_id="+issued["permit_id"].(string), parent, 200)
	e.call(t, "/relay/spawn/claim", "bot_id=parent&parent_run_id=rp&pane_id=w1:p3", parent, 200)
	if err := e.c.reconcileRunner().ReconcileHost(t.Context(), "local"); err != nil {
		t.Fatal(err)
	}
	var id, state string
	if err := e.c.conn.QueryRow("SELECT COALESCE(child_bot_id,''),state FROM child_credentials WHERE spawn_id=?", issued["spawn_id"]).Scan(&id, &state); err != nil || state != "active" || id == "" || id == "parent" {
		t.Fatalf("child %q state %q err %v", id, state, err)
	}
	e.prompt(t, id)
}

func TestLiveChildRoutesExpectResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("live fixture symlinks the data dir at the default path; Windows symlink creation in the profile differs")
	}
	e := newLiveKid(t)
	e.call(t, "/api/bots/parent/prompt", `{"text":"report","client_request_id":"live-report","expect_result":true,"queue_if_busy":true}`, e.proof, 200)
	l12Want(t, "request sender", l12Rows(t, e.c, "SELECT from_bot_id FROM relay_requests WHERE client_request_id='live-report' AND to_bot_id='parent'"), "kid")
}
