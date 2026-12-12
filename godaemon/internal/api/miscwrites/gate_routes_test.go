package miscwrites

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const gateUIToken = "ui-gate-token"

type fakeChild struct{}

func (fakeChild) ChildAuthWired() bool { return true }

func (fakeChild) AuthenticateChild(context.Context, string, string) (string, string, int) {
	return "kid", "mgr", 0
}

type gateExec struct {
	*portstest.FakeHostExecPort
	kills int
}

func (e *gateExec) Exec(_ context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	if strings.Contains(cmd, "-p 404") {
		e.kills++
	}
	return ports.ExecResult{Stdout: "AM_KILLED 404\n"}, nil
}

type gateRig struct {
	t        *testing.T
	handler  http.Handler
	forwards *[]string
	exec     *gateExec
	judge    *judgeRig
}

func newGateRig(t *testing.T) gateRig {
	t.Helper()
	_, ro := testdb.Fresh(t, "")
	t.Setenv(deps.P2GroupsEnv, group)
	forwards := &[]string{}
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		*forwards = append(*forwards, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	})
	deps.Configure(deps.Deps{DB: ro, UIToken: auth.Fixed(gateUIToken), Upstream: upstream})
	deps.SetChildAuthenticator(fakeChild{})
	t.Cleanup(deps.Reset)

	log := portstest.NewCallLog()
	runtime := portstest.NewFakeHostRuntime(log)
	runtime.SetFence(localHost, ports.HostFence{HostID: localHost, Generation: 1})
	probe := portstest.NewFakePaneProbe()
	probe.SetDump(localHost, killDump)
	exec := &gateExec{FakeHostExecPort: portstest.NewFakeHostExecPort(log)}
	svc := &memproc.Service{Hosts: oneLocalHost{}, Bots: noBots{}, Runtime: runtime, Exec: exec, Probe: probe, Emit: func(context.Context, memproc.MemSnapshot) {}}
	judge := newJudgeRig(t)
	Configure(Runtime{
		Judge: judge.js,
		Mem:   &Mem{Service: svc, Known: func(context.Context, string) bool { return true }},
	})
	t.Cleanup(Reset)
	return gateRig{t: t, handler: routes.Handler(http.NotFoundHandler()), forwards: forwards, exec: exec, judge: judge}
}

type gateIdentity struct {
	name    string
	headers map[string]string
}

var (
	userID  = gateIdentity{"user", map[string]string{"X-AM-Token": gateUIToken}}
	botID   = gateIdentity{"bot", map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": "not-a-real-token"}}
	childID = gateIdentity{"child", map[string]string{"X-AM-Child-Spawn-Id": "sp1", "X-AM-Child-Token": "not-a-real-token"}}
)

func (g gateRig) send(method, path, body string, who gateIdentity) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range who.headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	g.handler.ServeHTTP(w, r)
	return w
}

func TestKillRouteByIdentity(t *testing.T) {
	const path = "/api/mem/processes/kill"
	const body = `{"host":"local","pid":404}`
	g := newGateRig(t)
	if w := g.send(http.MethodPost, path, body, botID); w.Code != http.StatusTeapot || len(*g.forwards) != 1 || (*g.forwards)[0] != "POST "+path || g.exec.kills != 0 {
		t.Fatalf("a bot's kill is forwarded to Rust once and never runs here: status=%d forwards=%v exec=%d", w.Code, *g.forwards, g.exec.kills)
	}
	g = newGateRig(t)
	if w := g.send(http.MethodPost, path, body, childID); w.Code != http.StatusForbidden || len(*g.forwards) != 0 || g.exec.kills != 0 {
		t.Fatalf("a child's kill is refused by Go and sends no signal: status=%d forwards=%v exec=%d", w.Code, *g.forwards, g.exec.kills)
	}
	g = newGateRig(t)
	if w := g.send(http.MethodPost, path, body, userID); w.Code != http.StatusOK || len(*g.forwards) != 0 || g.exec.kills != 1 {
		t.Fatalf("a user's kill runs once in Go: status=%d forwards=%v exec=%d", w.Code, *g.forwards, g.exec.kills)
	}
}

func TestJudgeSettingsRouteByIdentity(t *testing.T) {
	const path = "/api/judge/settings"
	const body = `{"token":"sk-route-key","projects":["b"]}`
	g := newGateRig(t)
	if w := g.send(http.MethodPut, path, body, botID); w.Code != http.StatusTeapot || len(*g.forwards) != 1 || (*g.forwards)[0] != "PUT "+path {
		t.Fatalf("a bot's settings write is forwarded to Rust once: status=%d forwards=%v", w.Code, *g.forwards)
	}
	if g.judge.cfg.cfg.Judge.Projects[0] != "a" {
		t.Fatal("a forwarded bot write must not change the settings here")
	}
	if _, err := g.judge.files.ReadFile(context.Background(), judgeKeyPath, 4096); err == nil {
		t.Fatal("a forwarded bot write must not write the key here")
	}
	g = newGateRig(t)
	if w := g.send(http.MethodPut, path, body, childID); w.Code != http.StatusForbidden || len(*g.forwards) != 0 {
		t.Fatalf("a child's settings write is refused by Go: status=%d forwards=%v", w.Code, *g.forwards)
	}
	if g.judge.cfg.cfg.Judge.Projects[0] != "a" {
		t.Fatal("a refused child write must not change the settings")
	}
	if _, err := g.judge.files.ReadFile(context.Background(), judgeKeyPath, 4096); err == nil {
		t.Fatal("a refused child write must not write the key")
	}
	g = newGateRig(t)
	w := g.send(http.MethodPut, path, body, userID)
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || len(*g.forwards) != 0 {
		t.Fatalf("a user's settings write is served by Go: status=%d body=%s forwards=%v", w.Code, w.Body, *g.forwards)
	}
	if g.judge.cfg.cfg.Judge.Projects[0] != "b" {
		t.Fatalf("the user's write must change the settings: %+v", g.judge.cfg.cfg.Judge)
	}
	if key, err := g.judge.files.ReadFile(context.Background(), judgeKeyPath, 4096); err != nil || string(key) != "sk-route-key\n" {
		t.Fatalf("the user's write must publish the key: %q %v", key, err)
	}
}
