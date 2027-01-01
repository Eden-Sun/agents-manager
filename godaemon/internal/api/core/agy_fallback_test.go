package core

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
)

func redirectedFrom(t *testing.T, e *env, id string) string {
	t.Helper()
	var to string
	var from, digest *string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(t.Context(), "SELECT to_bot_id, redirected_from, digest_at FROM relay_requests WHERE id=?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&to, &from, &digest)
	}); err != nil {
		t.Fatal(err)
	}
	if from == nil {
		return to + "<-"
	}
	if digest == nil {
		t.Fatal("a fallback redirect must not be picked up by the deputy digest")
	}
	return to + "<-" + *from
}

func TestAnExpectResultToAnExhaustedAgyClaudeBotIsRedirectedToCC0(t *testing.T) {
	e := promptEnv(t)
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('rbr','bravo','running','idle','pbr','abr','t')")
	e.f.agyFallback = map[string]*expertcluster.ClaudeFallback{"b": {To: "bravo", Reason: "agy Claude quota exhausted for b; redirected to idle cc0 claude sonnet/high bot"}}
	w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"please answer","client_request_id":"fb-1","expect_result":true,"queue_if_busy":true}`, asAlfa)
	v := decode(t, w.Body.String())
	if w.Code != http.StatusOK || v["redirected_from"] != "b" || v["redirected_to"] != "bravo" || !strings.Contains(v["fallback_reason"].(string), "exhausted") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	id := v["request_id"].(string)
	if got := redirectedFrom(t, e, id); got != "bravo<-b" {
		t.Fatal(got)
	}
	e.calls(t, "queue-if-busy:bravo:please answer:relay-request:"+id+":[]:false:-")
	again := decode(t, e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"please answer","client_request_id":"fb-1","expect_result":true,"queue_if_busy":true}`, asAlfa).Body.String())
	if again["request_id"] != id {
		t.Fatalf("a retry with the same request id must find the redirected request: %v", again)
	}
}

func TestAnExpectResultIsUnchangedWhenNoFallbackApplies(t *testing.T) {
	e := promptEnv(t)
	w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"please answer","client_request_id":"fb-2","expect_result":true,"queue_if_busy":true}`, asAlfa)
	v := decode(t, w.Body.String())
	if w.Code != http.StatusOK || v["redirected_from"] != nil || v["fallback_reason"] != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := redirectedFrom(t, e, v["request_id"].(string)); got != "b<-" {
		t.Fatal(got)
	}
}

func TestAnExhaustedAgyClaudeBotWithoutCC0StaysAndSaysWhy(t *testing.T) {
	e := promptEnv(t)
	e.f.agyFallback = map[string]*expertcluster.ClaudeFallback{"b": {Reason: "agy Claude quota exhausted for b, but this project has no running cc0 claude sonnet/high bot to fall back to; left on b"}}
	w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"please answer","client_request_id":"fb-3","expect_result":true,"queue_if_busy":true}`, asAlfa)
	v := decode(t, w.Body.String())
	if w.Code != http.StatusOK || v["redirected_from"] != nil || !strings.Contains(v["fallback_reason"].(string), "no running cc0") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := redirectedFrom(t, e, v["request_id"].(string)); got != "b<-" {
		t.Fatal(got)
	}
	e.calls(t, "queue-if-busy:b:please answer:relay-request:"+v["request_id"].(string)+":[]:false:-")
}

func TestAClusterOfOnlyExhaustedAgyClaudeMembersResolvesToOneWithACC0Fallback(t *testing.T) {
	e := resolveEnv(t)
	all := expertcluster.ScopeAll()
	e.f.scope = &all
	blocked := func(id string) expertcluster.Member {
		m := member(id, true, true)
		m.Kind, m.QuotaBlocked, m.BlockDrop = "agy", true, pickrules.DropLimitHit
		return m
	}
	e.f.clusters = []expertcluster.Cluster{{Name: "agy-sonnet", Members: []expertcluster.Member{blocked("b"), blocked("cx")}}}
	if code, body := e.resolve("bot:cluster:agy-sonnet", asPlain); code != http.StatusForbidden || !strings.Contains(body, "member_not_dispatchable") {
		t.Fatalf("no fallback keeps the old refusal: %d %s", code, body)
	}
	e.f.agyFallback = map[string]*expertcluster.ClaudeFallback{"cx": {To: "plain2", Reason: "r"}}
	if code, body := e.resolve("bot:cluster:agy-sonnet", asPlain); code != http.StatusOK || body != `{"to_agent":null,"to_bot_id":"cx","to_run_id":null}` {
		t.Fatalf("%d %s", code, body)
	}
}

func TestOnlyAUsedUpMemberIsOfferedForTheClaudeFallback(t *testing.T) {
	for _, drop := range []string{pickrules.DropSafetyStop, pickrules.DropModelDenied, pickrules.DropAccountUnknown} {
		e := resolveEnv(t)
		all := expertcluster.ScopeAll()
		e.f.scope = &all
		m := member("cx", true, true)
		m.Kind, m.QuotaBlocked, m.BlockDrop = "agy", true, drop
		e.f.clusters = []expertcluster.Cluster{{Name: "agy-sonnet", Members: []expertcluster.Member{m}}}
		e.f.agyFallback = map[string]*expertcluster.ClaudeFallback{"cx": {To: "plain2", Reason: "r"}}
		if code, body := e.resolve("bot:cluster:agy-sonnet", asPlain); code != http.StatusForbidden {
			t.Fatalf("%s: %d %s", drop, code, body)
		}
	}
}
