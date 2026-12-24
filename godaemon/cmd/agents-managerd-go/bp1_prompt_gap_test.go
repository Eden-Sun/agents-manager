package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expectreq"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
)

const (
	bp1UIToken = "ui-bp1-token"
	bp1Seed    = `
INSERT INTO projects(id,path,label,host,created_at) VALUES('bp1-p','/tmp/bp1','bp1','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by) VALUES
  ('bp1-a','bp1-p','bp1-a','claude','bp1-token-a','t','user'),
  ('bp1-b','bp1-p','bp1-b','claude','bp1-token-b','t','user');
INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,herdr_session,started_at) VALUES('bp1-run-b','bp1-b','running','working','bp1-pane-b','bp1-agent-b','bp1','t');
INSERT INTO conversations(id,bot_id,created_at) VALUES('bp1-conv-b','bp1-b','t');
`
)

type bp1Env struct {
	t         *testing.T
	c         *core
	handler   http.Handler
	unhandled *depstest.Unhandled
	upstream  []string
}

func bp1Core(t *testing.T) *bp1Env {
	t.Helper()
	e := &bp1Env{t: t, c: shadowCore(t, nil)}
	apibotExec(t, e.c, bp1Seed)
	e.unhandled = depstest.Live(t, deps.Deps{DB: e.c.conn, UIToken: auth.Fixed(bp1UIToken)})
	e.serve(routes.Handler(http.NotFoundHandler()))
	return e
}

func (e *bp1Env) serve(h http.Handler) {
	e.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r)
		e.upstream = e.unhandled.Seen()
	})
}

func bp1AsBot(id, token string) http.Header {
	return http.Header{"X-Am-Bot-Id": {id}, "X-Am-Bot-Token": {token}}
}

func (e *bp1Env) runtime(edit func(*apicore.Runtime)) {
	e.t.Helper()
	rt := e.c.api.runtime
	if edit != nil {
		edit(&rt)
	}
	if err := apicore.Configure(rt); err != nil {
		e.t.Fatal(err)
	}
}

func (e *bp1Env) post(path, body string, header http.Header) *httptest.ResponseRecorder {
	e.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+path, bytes.NewReader([]byte(body)))
	r.Header = header.Clone()
	if r.Header.Get("Content-Type") == "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	return w
}

func (e *bp1Env) json(w *httptest.ResponseRecorder) map[string]any {
	e.t.Helper()
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		e.t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	return v
}

func (e *bp1Env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.c.conn.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (e *bp1Env) herdrWrites() []shadow.RecordedHerdrWrite {
	e.t.Helper()
	h, ok := e.c.rt.HerdrPort.(*shadow.ReplayHerdr)
	if !ok {
		e.t.Fatalf("herdr port %T", e.c.rt.HerdrPort)
	}
	return h.Intents()
}

func (e *bp1Env) nothingDone(what string) {
	e.t.Helper()
	for _, table := range []string{"relay_requests", "turns", "messages"} {
		if n := e.count("SELECT COUNT(*) FROM " + table); n != 0 {
			e.t.Errorf("%s wrote %d %s rows", what, n, table)
		}
	}
	if sent := e.herdrWrites(); len(sent) != 0 {
		e.t.Errorf("%s reached herdr: %+v", what, sent)
	}
}

func (e *bp1Env) wantUnhandled(what string) {
	e.t.Helper()
	const route = "/api/bots/bp1-b/prompt"
	const path = route + "?trace=%E4%B8%AD"
	for _, body := range []string{
		`{"text":"請看 <a> & \u0000 這段","client_request_id":"bp1-expect","expect_result":true,"track":"T-1","unknown_key":[1, 2]}`,
		`{"text":"plain","client_request_id":"bp1-plain","queue_if_busy":true}`,
		`{"text":`,
	} {
		header := bp1AsBot("bp1-a", "bp1-token-a")
		header["X-Twice"] = []string{"one", "two"}
		header.Set("Content-Type", "application/json; charset=utf-8")
		before := len(e.upstream)
		w := e.post(path, body, header)
		if got := e.upstream[before:]; !slices.Equal(got, []string{"POST " + route}) {
			e.t.Errorf("%s: %s must reach no Go handler exactly once, got %v and %d %s", what, body, got, w.Code, w.Body)
			continue
		}
		if w.Code != http.StatusBadGateway || w.Body.String() != `{"error":"not_handled_in_go","method":"POST","path":"`+route+`"}` {
			e.t.Errorf("%s: the answer must say no Go handler took it, got %d %s", what, w.Code, w.Body)
		}
	}
	e.nothingDone(what)
}

func TestABotPromptIsAnsweredByGoWhenEveryPortOfTheRealCoreIsWired(t *testing.T) {
	e := bp1Core(t)
	w := e.post("/api/bots/bp1-b/prompt", `{"text":"please answer","client_request_id":"bp1-wired","expect_result":true}`, bp1AsBot("bp1-a", "bp1-token-a"))
	v := e.json(w)
	if w.Code != http.StatusOK || v["delivery"] != "queued" || v["turn_id"] == nil || len(e.upstream) != 0 {
		t.Fatalf("%d %s, forwarded %+v", w.Code, w.Body, e.upstream)
	}
	if e.count("SELECT COUNT(*) FROM relay_requests WHERE id=? AND to_turn_id=?", v["request_id"], v["turn_id"]) != 1 || e.count("SELECT COUNT(*) FROM turns") != 1 {
		t.Fatalf("the request and its queued turn are stored once: %s", w.Body)
	}
}

func TestEachMissingBotPromptPortLeavesThePromptUnhandled(t *testing.T) {
	fields := reflect.TypeFor[apicore.BotPromptPorts]()
	typedNil := map[string]any{
		"Starter": (*apiMemberStarter)(nil), "Claims": (*apiRelayCluster)(nil), "Intercept": (*apiIntercept)(nil), "Requests": (*expectreq.Store)(nil),
		"APICap": (*apibotCap)(nil), "APIStart": (*apibotStart)(nil), "APIPrompt": (*apibotPrompt)(nil),
	}
	if fields.NumField() != len(typedNil) {
		t.Fatalf("BotPromptPorts has %d ports, this test drops %d", fields.NumField(), len(typedNil))
	}
	for i := range fields.NumField() {
		name := fields.Field(i).Name
		absent, known := typedNil[name]
		if !known {
			t.Fatalf("BotPromptPorts.%s has no typed nil here", name)
		}
		for how, value := range map[string]reflect.Value{"nil": reflect.Zero(fields.Field(i).Type), "typed nil": reflect.ValueOf(absent)} {
			t.Run(name+" "+how, func(t *testing.T) {
				e := bp1Core(t)
				e.runtime(func(rt *apicore.Runtime) { reflect.ValueOf(&rt.BotPromptPorts).Elem().FieldByName(name).Set(value) })
				e.wantUnhandled(name + " " + how)
			})
		}
	}
}

func TestAWiredBotPromptPortWhoseOwnDependencyIsMissingLeavesThePromptUnhandled(t *testing.T) {
	for name, drop := range map[string]func(*core){
		"member starter":    func(c *core) { c.events.project = nil },
		"cluster claims":    func(c *core) { c.run.quotaStore = nil },
		"api bot run lock":  func(c *core) { c.lcRun.run = nil },
		"api bot turn feed": func(c *core) { c.rt.TurnEvents = nil },
	} {
		t.Run(name, func(t *testing.T) {
			e := bp1Core(t)
			drop(e.c)
			e.wantUnhandled(name)
		})
	}
}
