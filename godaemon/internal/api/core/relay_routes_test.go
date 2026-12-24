package core

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

type portLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *portLog) add(c string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, c)
}

func (l *portLog) n() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.calls)
}

type marked struct{ mode ports.Mode }

func (m marked) PortMode() ports.Mode { return m.mode }

type relayHerdr struct {
	log   *portLog
	panes map[string]*relay.PaneInfo
}

func (h relayHerdr) PaneGet(_ context.Context, pane string) (*relay.PaneInfo, error) {
	h.log.add("pane_get " + pane)
	return h.panes[pane], nil
}

func (h relayHerdr) AgentList(context.Context) ([]relay.ChildAgent, error) {
	h.log.add("agent_list")
	return nil, nil
}

type relayAgents struct {
	marked
	log *portLog
}

func (a relayAgents) AgentList(context.Context, string, string) ([]relay.ChildAgent, bool, error) {
	a.log.add("child_agent_list")
	return nil, true, nil
}

type relayFence struct{ h relayHerdr }

func (relayFence) AuthorityKey() string { return "local#1" }
func (relayFence) IsCurrentNow() bool   { return true }
func (relayFence) RunCurrent(ctx context.Context, fn func(context.Context) error) (error, bool) {
	return fn(ctx), true
}
func (relayFence) SessionForBot(context.Context, string) *string    { s := "test"; return &s }
func (f relayFence) Herdr(context.Context, string) relay.SpawnHerdr { return f.h }

type relayHosts struct {
	marked
	log *portLog
	h   relayHerdr
}

func (r relayHosts) Fence(_ context.Context, host string) relay.SpawnFence {
	r.log.add("fence " + host)
	return relayFence{r.h}
}

type relaySupport struct {
	marked
	log *portLog
}

func (relaySupport) IdentitiesForHost(context.Context, string) []relay.Identity { return nil }
func (relaySupport) CachedModels(context.Context, string, string, *string) (any, bool) {
	return nil, false
}
func (s relaySupport) PretrustForStart(_ context.Context, _, kind string, _ *string, _, cwd string) []string {
	s.log.add("pretrust " + kind + " " + cwd)
	return nil
}
func (s relaySupport) NotePurpose(_ context.Context, host, pane, bot, purpose string) error {
	s.log.add("note " + host + " " + pane + " " + bot + " " + purpose)
	return nil
}
func (s relaySupport) ClaimForRun(_ context.Context, bot, run, pane string) error {
	s.log.add("claim " + bot + " " + run + " " + pane)
	return nil
}
func (s relaySupport) ScheduleDeferredPass(host string) { s.log.add("deferred " + host) }
func (s relaySupport) RequestImmediatePass(host string) { s.log.add("immediate " + host) }

type relayWatch struct {
	marked
	log *portLog
	s   *db.CoreStore
}

func (w relayWatch) Resolve(ctx context.Context, _, toRunID string) (*db.Run, error) {
	w.log.add("resolve " + toRunID)
	var r *db.Run
	err := w.s.Read(func(q db.CoreConn) error {
		var err error
		r, err = db.Fetch[db.Run](ctx, q, toRunID)
		return err
	})
	return r, err
}
func (w relayWatch) NoteHandoffDirect(_ context.Context, from, to string) {
	w.log.add("handoff " + from + " " + to)
}
func (w relayWatch) SenderTurnAt(_ context.Context, bot, _ string) (string, bool, error) {
	w.log.add("sender_turn " + bot)
	return "", false, nil
}
func (w relayWatch) OnResolvedAnnounce(_ context.Context, from, _, text string, run *db.Run) {
	w.log.add("watch " + from + " " + run.ID + " " + text)
}

type relaySessions struct {
	marked
	log *portLog
}

func (s relaySessions) SessionForHost(_ context.Context, host string) (string, bool) {
	s.log.add("session " + host)
	return "test", true
}

type relayRig struct {
	e    *coreEnv
	up   *depstest.Unhandled
	log  *portLog
	deps *relay.Deps
}

func (l *portLog) since(n int) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.calls[n:], "; ")
}

func newRelayRig(t *testing.T, mode ports.Mode) *relayRig {
	t.Helper()
	e, up := routedEnv(t)
	log := &portLog{}
	h := relayHerdr{log: log, panes: map[string]*relay.PaneInfo{"w1-5": {Cwd: ptrTo("/tmp/p1")}}}
	d := &relay.Deps{Store: e.store, Locks: relay.NewLocks(), Gate: relay.NewGate(), Mode: mode,
		Hosts: relayHosts{marked{mode}, log, h}, Support: relaySupport{marked{mode}, log}, Roles: allowRoles{},
		Watch: relayWatch{marked{mode}, log, e.store}, Sessions: relaySessions{marked{mode}, log},
		Relays: agentrelay.New(portstest.NewFakeClock(0)), Policy: allowPolicy{}}
	d.Herdr = relayAgents{marked{mode}, log}
	e.rt.Relay, e.rt.Mode = d, mode
	e.bot("b1", "alfa", "tok-b1")
	e.bot("b2", "bravo", "tok-b2")
	e.exec("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,herdr_session,started_at) VALUES('r1','b1','running','idle','w1-1','test',?)", db.Now())
	e.exec("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,herdr_session,started_at) VALUES('r2','b2','running','idle','w1-2','test',?)", db.Now())
	return &relayRig{e: e, up: up, log: log, deps: d}
}

func ptrTo(s string) *string { return &s }

type allowRoles struct{}

func (allowRoles) SpawnAuthority(context.Context, string) error { return nil }

type allowPolicy struct{}

func (allowPolicy) PromptAllowed(context.Context, string, string, relay.Admission) error { return nil }
func (allowPolicy) PromptBasis(context.Context, string, string, relay.Admission) (*string, error) {
	return nil, nil
}

func formPost(path, ctype, body string, h http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	for k, vs := range h {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

const formType = "application/x-www-form-urlencoded"

func tok(t string) http.Header {
	h := http.Header{}
	h.Set("X-AM-Bot-Token", t)
	return h
}

func (g *relayRig) post(path string, form url.Values, token string) (int, string) {
	w := formPost(path, formType, form.Encode(), tok(token))
	return w.Code, w.Body.String()
}

func liveCount(t *testing.T, live, table string) int64 {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var n int64
	if err := conn.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (g *relayRig) shadowCount(table string) int64 {
	g.e.t.Helper()
	var n int64
	if err := g.e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT COUNT(*) FROM "+table)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	}); err != nil {
		g.e.t.Fatal(err)
	}
	return n
}

func TestRelayRoutesServeTheRustBytesInShadowMode(t *testing.T) {
	g := newRelayRig(t, ports.ModeLive)
	cases := []struct {
		path  string
		form  url.Values
		token string
		code  int
		body  string
		ports string
	}{
		{"/relay/pane", url.Values{"bot_id": {"b1"}, "pane_id": {"w1-9"}}, "nope", 401, `{"error":"unknown bot or bad token"}`, ""},
		{"/relay/pane", url.Values{"bot_id": {"b1"}, "pane_id": {"w1-9"}, "purpose": {" build "}}, "tok-b1", 200, `{"pane_id":"w1-9","purpose":" build "}`, "note local w1-9 b1 build; immediate local"},
		{"/relay/announce", url.Values{"bot_id": {"b1"}, "text": {"x"}}, "", 401, `{"error":"unknown bot or bad token"}`, ""},
		{"/relay/announce", url.Values{"bot_id": {"b1"}, "to_agent": {"AGM"}, "text": {"x"}}, "tok-b1", 403, `{"error":"relay_target_unverified","message":"無法確認目標 bot，請使用 bot ID"}`, "session local"},
		{"/relay/announce", url.Values{"bot_id": {"b1"}, "to_agent": {"bot:b2"}, "delivery_id": {"d1"}, "text": {"hi"}}, "tok-b1", 200, `{"to_pane_id":"w1-2"}`, "session local; session local; resolve r2; sender_turn b1; watch b1 r2 hi"},
		{"/relay/announce", url.Values{"bot_id": {"b1"}, "to_agent": {"bot:b2"}, "delivery_id": {"d1"}, "text": {"hi"}}, "tok-b1", 200, `{"to_pane_id":"w1-2"}`, "session local; session local; resolve r2; sender_turn b1"},
		{"/relay/spawn/claim", url.Values{"bot_id": {"b1"}, "pane_id": {" "}}, "tok-b1", 400, `{"error":"herdr did not identify the started pane","reason":"pane_id_missing"}`, ""},
		{"/relay/spawn/claim", url.Values{"bot_id": {"b1"}, "parent_run_id": {"r1"}, "pane_id": {"w1-7"}}, "tok-b1", 200, `{"claimed":true,"pane_id":"w1-7"}`, "claim b1 r1 w1-7; deferred local"},
		{"/relay/spawn/abort", url.Values{"bot_id": {"b1"}, "permit_id": {"none"}}, "tok-b1", 200, `{"released":false}`, ""},
		{"/relay/spawn/abort", url.Values{"bot_id": {"b1"}, "permit_id": {"none"}}, "tok-b2", 401, `{"error":"unknown bot or bad token","reason":"bad_bot_proof"}`, ""},
		{"/relay/spawn/finish", url.Values{"bot_id": {"b1"}, "permit_id": {"none"}, "pane_id": {"w1-5"}}, "tok-b1", 409, `{"error":"spawn permit is missing; rotation safety is unknown","reason":"spawn_permit_missing"}`, ""},
	}
	for _, c := range cases {
		n := g.log.n()
		code, body := g.post(c.path, c.form, c.token)
		if code != c.code || body != c.body {
			t.Errorf("%s %v: got %d %s, want %d %s", c.path, c.form, code, body, c.code, c.body)
		}
		if got := g.log.since(n); got != c.ports {
			t.Errorf("%s %v: port calls %q, want %q", c.path, c.form, got, c.ports)
		}
	}
	for _, ct := range []string{formType + "; charset=UTF-8", formType + "x"} {
		w := formPost("/relay/pane", ct, "bot_id=b1&pane_id=w1-8", tok("tok-b1"))
		if w.Code != 200 || w.Body.String() != `{"pane_id":"w1-8","purpose":""}` {
			t.Errorf("%q starts with the form type, so axum accepts it: %d %s", ct, w.Code, w.Body.String())
		}
	}
	code, body := g.post("/relay/spawn/begin", url.Values{"bot_id": {"b1"}, "purpose": {"agent"}, "pane_id": {"w1-5"}, "child_name": {"alfa-kid"}, "kind": {"claude"}}, "tok-b1")
	if code != 200 || !strings.Contains(body, `"child_token"`) || !strings.Contains(body, `"permit_id"`) {
		t.Fatalf("begin: %d %s", code, body)
	}
	permit := between(body, `"permit_id":"`, `"`)
	code, body = g.post("/relay/spawn/finish", url.Values{"bot_id": {"b1"}, "permit_id": {permit}, "pane_id": {"w1-5"}, "purpose": {"agent"}}, "tok-b1")
	if code != 200 || body != `{"pane_id":"w1-5","registered":true}` {
		t.Fatalf("finish: %d %s", code, body)
	}
	if len(g.up.Seen()) != 0 {
		t.Fatalf("a served route was forwarded %d times", len(g.up.Seen()))
	}
	if g.shadowCount("child_credentials") != 1 {
		t.Fatal("the child credential was not written to the shadow DB")
	}
	if n := liveCount(t, g.e.live, "child_credentials"); n != 0 {
		t.Fatalf("the live DB got %d child credentials", n)
	}
}

func between(s, from, to string) string {
	_, rest, _ := strings.Cut(s, from)
	v, _, _ := strings.Cut(rest, to)
	return v
}

func TestRelayFormDecodingMatchesAxumAndIsUnhandledWithoutChildAuth(t *testing.T) {
	g := newRelayRig(t, ports.ModeLive)
	h := tok("tok-b1")
	ctBody := "Form requests must have `Content-Type: application/x-www-form-urlencoded`"
	for _, c := range []struct{ path, ctype, body string }{
		{"/relay/pane", "application/json", `{"bot_id":"b1","pane_id":"p"}`},
		{"/relay/pane", "", "bot_id=b1&pane_id=p"},
		{"/relay/pane", "application/json", "bot_id=b1&pane_id=p"},
		{"/relay/pane", "text/plain; charset=utf-8", "bot_id=b1&pane_id=p"},
		{"/relay/pane", "APPLICATION/X-WWW-FORM-URLENCODED", "bot_id=b1&pane_id=p"},
		{"/relay/pane", "Application/x-www-form-urlencoded", "bot_id=b1&pane_id=p"},
		{"/relay/pane", formType + "; x=\xc3\xa9", "bot_id=b1&pane_id=p"},
		{"/relay/pane", formType + "; x=\x01", "bot_id=b1&pane_id=p"},
		{"/relay/pane", "text/plain, " + formType, "bot_id=b1&pane_id=p"},
	} {
		before := len(g.up.Seen())
		w := formPost(c.path, c.ctype, c.body, h)
		if w.Code != http.StatusUnsupportedMediaType || w.Body.String() != ctBody || len(g.up.Seen()) != before {
			t.Errorf("%s %q %.40q: got %d %s hits %d, want 415 %s", c.path, c.ctype, c.body, w.Code, w.Body, len(g.up.Seen()), ctBody)
		}
	}
	serde422 := func(msg string) string {
		return "Failed to deserialize form body: " + msg
	}
	for _, c := range []struct{ path, body, want string }{
		{"/relay/pane", "bot_id=b1", serde422("missing field `pane_id`")},
		{"/relay/pane", "bot_id=b1&pane_id=p&pane_id=q", serde422("duplicate field `pane_id`")},
		{"/relay/announce", "bot_id=b1&to_agent=bot:b2", serde422("missing field `text`")},
		{"/relay/spawn/finish", "bot_id=b1&pane_id=p", serde422("missing field `permit_id`")},
		{"/relay/spawn/abort", "bot_id=b1", serde422("missing field `permit_id`")},
		{"/relay/spawn/claim", "bot_id=b1", serde422("missing field `pane_id`")},
		{"/relay/spawn/begin", "purpose=pane", serde422("missing field `bot_id`")},
	} {
		before := len(g.up.Seen())
		w := formPost(c.path, formType, c.body, h)
		if w.Code != http.StatusUnprocessableEntity || w.Body.String() != c.want || len(g.up.Seen()) != before {
			t.Errorf("%s %.40q: got %d %s hits %d, want 422 %s", c.path, c.body, w.Code, w.Body, len(g.up.Seen()), c.want)
		}
	}
	for _, c := range []struct{ body, pane string }{
		{"bot_id=b1&pane_id=p&x=%ff", "p"},
		{"bot_id=b1&pane_id=p&%ff=1", "p"},
		{"bot_id=b1&pane_id=p&\xff=1", "p"},
		{"bot_id=b1&pane_id=%zz", "%zz"},
		{"bot_id=b1&pane_id=p;x", "p;x"},
		{"bot_id=b1&pane_id=%ff", "\ufffd"},
	} {
		before := len(g.up.Seen())
		w := formPost("/relay/pane", formType, c.body, h)
		want := `{"pane_id":"` + c.pane + `","purpose":""}`
		if w.Code != http.StatusOK || w.Body.String() != want || len(g.up.Seen()) != before {
			t.Errorf("%q: got %d %s hits %d, want 200 %s", c.body, w.Code, w.Body, len(g.up.Seen()), want)
		}
	}
	before := len(g.up.Seen())
	w := formPost("/relay/pane", formType, "bot_id=b1&pane_id="+strings.Repeat("a", (2<<20)), h)
	if w.Code != http.StatusRequestEntityTooLarge || w.Body.String() != "Failed to buffer the request body: length limit exceeded" || len(g.up.Seen()) != before {
		t.Errorf("oversized: got %d %s hits %d, want 413 not forwarded", w.Code, w.Body, len(g.up.Seen()))
	}
	child := http.Header{}
	child.Set("X-AM-Child-Spawn-Id", "s")
	child.Set("X-AM-Child-Token", "t")
	before = len(g.up.Seen())
	logBefore := g.log.n()
	if w := formPost("/relay/spawn/begin", formType, "bot_id=b1&purpose=pane", child); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "not_handled_in_go") || len(g.up.Seen()) != before+1 {
		t.Fatalf("unverified child credentials must not be served: %d %s unhandled %v", w.Code, w.Body, g.up.Seen()[before:])
	}
	if g.log.n() != logBefore {
		t.Fatalf("refused child request touched ports: %v", g.log.calls)
	}
}

func TestRelayRoutesAreRefusedUnlessEveryPortMatchesTheMode(t *testing.T) {
	for name, setup := range map[string]func(*relayRig){
		"unwired": func(g *relayRig) { g.e.rt.Relay = nil },
		"unmarked herdr fence": func(g *relayRig) {
			g.deps.Hosts = unmarkedHosts{g.deps.Hosts}
		},
		"replay-marked support":   func(g *relayRig) { g.deps.Support = relaySupport{marked{ports.ModeReplay}, g.log} },
		"replay-marked watch":     func(g *relayRig) { g.deps.Watch = relayWatch{marked{ports.ModeReplay}, g.log, g.e.store} },
		"no gate":                 func(g *relayRig) { g.deps.Gate = nil },
		"no policy":               func(g *relayRig) { g.deps.Policy = nil },
		"no roles":                func(g *relayRig) { g.deps.Roles = nil },
		"no watch":                func(g *relayRig) { g.deps.Watch = nil },
		"no locks":                func(g *relayRig) { g.deps.Locks = nil },
		"no sessions":             func(g *relayRig) { g.deps.Sessions = nil },
		"no relays":               func(g *relayRig) { g.deps.Relays = nil },
		"unmarked sessions":       func(g *relayRig) { g.deps.Sessions = unmarkedSessions{g.deps.Sessions} },
		"replay mode, live ports": func(g *relayRig) { g.deps.Mode = ports.ModeReplay },
		"replay mode, one live port": func(g *relayRig) {
			g.deps.Mode = ports.ModeReplay
			g.deps.Hosts = relayHosts{marked{ports.ModeReplay}, g.log, g.deps.Hosts.(relayHosts).h}
			g.deps.Support = relaySupport{marked{ports.ModeReplay}, g.log}
			g.deps.Watch = relayWatch{marked{ports.ModeReplay}, g.log, g.e.store}
		},
	} {
		g := newRelayRig(t, ports.ModeLive)
		setup(g)
		for _, c := range []struct {
			path string
			form url.Values
		}{
			{"/relay/pane", url.Values{"bot_id": {"b1"}, "pane_id": {"w1-9"}, "purpose": {"x"}}},
			{"/relay/announce", url.Values{"bot_id": {"b1"}, "to_agent": {"bot:b2"}, "delivery_id": {"d"}, "text": {"hi"}}},
			{"/relay/spawn/begin", url.Values{"bot_id": {"b1"}, "purpose": {"agent"}, "pane_id": {"w1-5"}, "child_name": {"k"}, "kind": {"claude"}}},
			{"/relay/spawn/claim", url.Values{"bot_id": {"b1"}, "pane_id": {"w1-7"}}},
		} {
			before := len(g.up.Seen())
			if code, body := g.post(c.path, c.form, "tok-b1"); code != http.StatusBadGateway || !strings.Contains(body, "not_handled_in_go") || len(g.up.Seen()) != before+1 {
				t.Errorf("%s %s: got %d %s, want it left unhandled", name, c.path, code, body)
			}
		}
		if g.log.n() != 0 || g.shadowCount("child_credentials") != 0 {
			t.Errorf("%s: a refused runtime still reached a port %v", name, g.log.calls)
		}
	}
}

type unmarkedHosts struct{ relay.SpawnHosts }

type unmarkedSessions struct{ relay.HostSessions }

func TestARestrictedShareBotIsRefusedBeforeAnyPort(t *testing.T) {
	g := newRelayRig(t, ports.ModeLive)
	g.e.exec("INSERT INTO shared_bots(bot_id,profile,workspace,created_at) VALUES('b1','restricted','/tmp/cage',?)", db.Now())
	for path, form := range map[string]url.Values{
		"/relay/pane":        {"bot_id": {"b1"}, "pane_id": {"w1-9"}},
		"/relay/announce":    {"bot_id": {"b1"}, "to_agent": {"bot:b2"}, "delivery_id": {"d"}, "text": {"hi"}},
		"/relay/spawn/claim": {"bot_id": {"b1"}, "pane_id": {"w1-7"}},
	} {
		code, body := g.post(path, form, "tok-b1")
		if code != 403 || !strings.Contains(body, `"reason":"restricted_bot"`) {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	if g.log.n() != 0 {
		t.Fatalf("a restricted bot reached a port: %v", g.log.calls)
	}
}

func TestRelayAnnounceReadsTheToBotIDFieldNotTheRunID(t *testing.T) {
	g := newRelayRig(t, ports.ModeLive)
	for _, c := range []struct {
		form url.Values
		code int
		body string
	}{
		{url.Values{"bot_id": {"b1"}, "to_agent": {"w1-2"}, "to_bot_id": {"b1"}, "text": {"x"}}, 400, `{"error":"relay_recipient_mismatch"}`},
		{url.Values{"bot_id": {"b1"}, "to_agent": {"w1-2"}, "to_run_id": {"b1"}, "text": {"x"}}, 200, `{}`},
		{url.Values{"bot_id": {"b1"}, "to_agent": {"w1-2"}, "to_bot_id": {"b2"}, "to_run_id": {"r1"}, "text": {"x"}}, 200, `{}`},
	} {
		if code, body := g.post("/relay/announce", c.form, "tok-b1"); code != c.code || body != c.body {
			t.Errorf("%v: got %d %s, want %d %s", c.form, code, body, c.code, c.body)
		}
	}
}

type modelSupport struct {
	relaySupport
	snap any
}

func (s modelSupport) CachedModels(_ context.Context, host, kind string, _ *string) (any, bool) {
	s.log.add("models " + host + " " + kind)
	return s.snap, true
}

func TestRelaySpawnBeginPassesTheModelFieldThrough(t *testing.T) {
	g := newRelayRig(t, ports.ModeLive)
	g.deps.Support = modelSupport{relaySupport{marked{ports.ModeLive}, g.log}, map[string]any{"models": []any{
		map[string]any{"id": "gpt-7-sol"}, map[string]any{"id": "gpt-6-sol", "description": "Previous generation"}}}}
	form := url.Values{"bot_id": {"b1"}, "purpose": {"agent"}, "kind": {"codex"}, "model": {" sol "}}
	code, body := g.post("/relay/spawn/begin", form, "tok-b1")
	if code != 200 || !strings.Contains(body, `"resolved_model":"gpt-7-sol"`) || g.log.since(0) != "fence local; models local codex" {
		t.Fatalf("an alias resolves to the newest family member: %d %s %q", code, body, g.log.since(0))
	}
	g.deps.Gate.Release("b1", between(body, `"permit_id":"`, `"`))
	form.Set("model", "gpt-6-sol")
	code, body = g.post("/relay/spawn/begin", form, "tok-b1")
	if code != 422 || !strings.Contains(body, `"reason":"previous_model_generation"`) || strings.Contains(body, "permit_id") {
		t.Fatalf("a previous-generation model is refused: %d %s", code, body)
	}
	form.Del("model")
	code, body = g.post("/relay/spawn/begin", form, "tok-b1")
	if code != 200 || strings.Contains(body, "resolved_model") || strings.Count(g.log.since(0), "models") != 2 {
		t.Fatalf("no model, no lookup: %d %s %q", code, body, g.log.since(0))
	}
}

func TestRelayFormContentTypeIsTheFirstHeaderOnly(t *testing.T) {
	g := newRelayRig(t, ports.ModeLive)
	second := func(ct string) http.Header {
		h := tok("tok-b1")
		h.Add("Content-Type", ct)
		return h
	}
	before := len(g.up.Seen())
	if w := formPost("/relay/pane", "text/plain", "bot_id=b1&pane_id=w1-8", second(formType)); w.Code != http.StatusUnsupportedMediaType || len(g.up.Seen()) != before {
		t.Fatalf("axum reads only the first Content-Type, text/plain is a 415 in Rust: %d %s", w.Code, w.Body)
	}
	if w := formPost("/relay/pane", formType, "bot_id=b1&pane_id=w1-8", second("text/plain")); w.Code != 200 || w.Body.String() != `{"pane_id":"w1-8","purpose":""}` {
		t.Fatalf("a form first header is accepted whatever follows: %d %s", w.Code, w.Body.String())
	}
}
