package core

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

var _ FollowupViewer = (*relay.Deps)(nil)

func (e *env) request(t *testing.T, id, from, to, state, prompt string, extra string) {
	t.Helper()
	e.exec(t, "INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at) VALUES(?,?,?,'k-'||?,?,'[]',?,?)",
		id, from, to, id, prompt, state, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	if extra != "" {
		e.exec(t, "UPDATE relay_requests SET "+extra+" WHERE id=?", id)
	}
}

func (e *env) requests(t *testing.T, query string, headers []string) []map[string]any {
	t.Helper()
	w := e.do(http.MethodGet, "/api/relay-requests"+query, "", headers)
	if w.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", query, w.Code, w.Body)
	}
	var out struct {
		Requests []map[string]any `json:"requests"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Requests
}

func ago(d time.Duration) string { return time.Now().UTC().Add(-d).Format("2006-01-02T15:04:05.000Z") }

func TestActivePhaseFollowsTheTargetLampAndTurnQueue(t *testing.T) {
	s := func(v string) *string { return &v }
	for _, c := range []struct {
		state                 string
		turn, delivery, agent *string
		waiting               bool
		want                  string
	}{
		{"pending", nil, nil, nil, false, "queued"},
		{"pending", s("queued"), nil, s("working"), false, "queued"},
		{"pending", s("in_flight"), s("pending"), s("working"), false, "queued"},
		{"pending", s("in_flight"), nil, s("working"), false, "queued"},
		{"pending", s("in_flight"), s("ok"), s("working"), false, "running"},
		{"pending", s("in_flight"), s("ok"), s("idle"), false, "running"},
		{"pending", s("in_flight"), s("ok"), nil, false, "running"},
		{"pending", s("in_flight"), s("ok"), s("blocked"), false, "blocked"},
		{"pending", s("in_flight"), s("pending"), s("blocked"), false, "queued"},
		{"pending", s("in_flight"), s("unknown"), s("working"), false, "running"},
		{"pending", s("in_flight"), s("unknown"), s("blocked"), false, "blocked"},
		{"pending", s("in_flight"), s("unknown"), s("idle"), false, "queued"},
		{"pending", s("in_flight"), s("unknown"), nil, false, "queued"},
		{"delivered", s("queued"), nil, s("idle"), false, "queued"},
		{"delivered", s("queued"), nil, s("blocked"), false, "queued"},
		{"delivered", s("in_flight"), s("pending"), s("blocked"), false, "blocked"},
		{"delivered", s("in_flight"), s("pending"), s("working"), false, "running"},
		{"delivered", s("in_flight"), s("pending"), s("idle"), false, "running"},
		{"notified", s("completed"), s("ok"), s("working"), true, "running"},
		{"notified", s("completed"), s("ok"), s("idle"), true, ""},
		{"notified", s("completed"), s("ok"), s("working"), false, ""},
		{"answered", nil, nil, nil, false, ""},
	} {
		got := activePhase(c.state, c.turn, c.delivery, c.agent, c.waiting)
		if (got == nil) != (c.want == "") || (got != nil && *got != c.want) {
			t.Fatalf("%+v: %v", c, got)
		}
	}
}

func TestRelayRequestQueryOnlyShowsCallersParticipation(t *testing.T) {
	e := resolveEnv(t)
	e.request(t, "r1", "plain", "b", "pending", "text", "")
	e.request(t, "r2", "b", "cx", "pending", "text", "")
	rows := e.requests(t, "?open=1", asPlain)
	if len(rows) != 1 || rows[0]["from_bot_id"] != "plain" || rows[0]["to_bot_id"] != "b" {
		t.Fatalf("%v", rows)
	}
	if rows := e.requests(t, "?open=1", asUser); len(rows) != 2 {
		t.Fatalf("user: %v", rows)
	}
}

func TestActiveListNeedsFromAndOnlyShowsTheSendersOpenWork(t *testing.T) {
	e := resolveEnv(t)
	for _, qs := range []string{"?active=1", "?active=1&from="} {
		w := e.do(http.MethodGet, "/api/relay-requests"+qs, "", asPlain)
		if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != `{"error":"bad_request","reason":"active_requires_from"}` {
			t.Fatalf("%s: %d %s", qs, w.Code, w.Body)
		}
	}
	e.request(t, "pend", "plain", "b", "pending", "你是 X 的執行者。#2309 接著做 /home/u/wt/task.md", "")
	e.request(t, "done", "plain", "b", "answered", "done", "answered_at='t'")
	e.request(t, "other", "b", "plain", "pending", "other", "")
	rows := e.requests(t, "?active=1&from=plain", asPlain)
	if len(rows) != 1 || rows[0]["id"] != "pend" || rows[0]["phase"] != "queued" || rows[0]["title"] != "#2309 接著做 task.md" || rows[0]["work_started_at"] != nil {
		t.Fatalf("%v", rows)
	}
	if _, has := rows[0]["prompt_text"]; has {
		t.Fatal("prompt_text leaked")
	}
}

func TestActiveListHidesRowsTheCallerIsNotPartOf(t *testing.T) {
	e := resolveEnv(t)
	e.request(t, "kp", "b", "cx", "pending", "x", "")
	if rows := e.requests(t, "?active=1&from=b", asPlain); len(rows) != 0 {
		t.Fatalf("stranger: %v", rows)
	}
	e.request(t, "kq", "b", "plain", "pending", "x", "")
	if rows := e.requests(t, "?active=1&from=b", asPlain); len(rows) != 1 || rows[0]["id"] != "kq" {
		t.Fatalf("target: %v", rows)
	}
}

func TestActiveListLampsADeliveredRequestByTheTargetRun(t *testing.T) {
	e := resolveEnv(t)
	targets := []string{"b", "cx", "api"}
	for _, b := range targets {
		e.exec(t, "INSERT INTO conversations (id, bot_id, created_at) VALUES (?, ?, 't')", "conv-"+b, b)
	}
	cases := []struct{ turn, agent, created, phase string }{
		{"in_flight", "blocked", "2026-12-05T01:00:00.000Z", "blocked"},
		{"in_flight", "working", "2026-12-05T02:00:00.000Z", "running"},
		{"queued", "idle", "2026-12-05T03:00:00.000Z", "queued"},
	}
	for i, c := range cases {
		id := string(rune('a' + i))
		e.exec(t, "INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,started_at) VALUES(?,?,'running',?,?,?,'t')", "run-"+id, targets[i], c.agent, "pane-"+id, "lamp-"+id)
		e.exec(t, "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'external',?,'pending',?)", "turn-"+id, "conv-"+targets[i], "run-"+id, c.turn, c.created)
		e.request(t, "req-"+id, "plain", targets[i], "delivered", "x", "to_run_id='run-"+id+"', to_turn_id='turn-"+id+"'")
	}
	rows := e.requests(t, "?active=1&from=plain", asPlain)
	if len(rows) != 3 {
		t.Fatalf("%v", rows)
	}
	for i, c := range cases {
		id := "req-" + string(rune('a'+i))
		for _, r := range rows {
			if r["id"] == id && (r["phase"] != c.phase || r["work_started_at"] != c.created) {
				t.Fatalf("%s: %v", id, r)
			}
		}
	}
}

func TestActivePendingPhaseFollowsTurnDelivery(t *testing.T) {
	e := resolveEnv(t)
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('exe', 'p', 'exe', 'claude', 'x', 't')")
	for _, b := range []string{"b", "cx", "api", "exe"} {
		e.exec(t, "INSERT INTO conversations (id, bot_id, created_at) VALUES (?, ?, 't')", "conv-p"+b, b)
	}
	cases := []struct {
		turn, delivery, agent, phase string
	}{
		{"in_flight", "pending", "working", "queued"},
		{"in_flight", "ok", "working", "running"},
		{"in_flight", "ok", "blocked", "blocked"},
		{"in_flight", "pending", "blocked", "queued"},
	}
	targets := []string{"b", "cx", "api", "exe"}
	deliveries := []string{"'pending'", "'ok'", "'ok'", "'pending'"}
	for i, c := range cases {
		id := string(rune('p' + i))
		e.exec(t, "INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,started_at) VALUES(?,?,'running',?,?,?,'t')", "run-p"+id, targets[i], c.agent, "pane-p"+id, "lamp-p"+id)
		e.exec(t, "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'external',?,"+deliveries[i]+",?)", "turn-p"+id, "conv-p"+targets[i], "run-p"+id, c.turn, "2026-12-05T0"+string(rune('1'+i))+":00:00.000Z")
		e.request(t, "req-p"+id, "plain", targets[i], "pending", "x", "to_run_id='run-p"+id+"', to_turn_id='turn-p"+id+"'")
	}
	rows := e.requests(t, "?active=1&from=plain", asPlain)
	if len(rows) != 4 {
		t.Fatalf("%v", rows)
	}
	for i, c := range cases {
		id := "req-p" + string(rune('p'+i))
		found := false
		for _, r := range rows {
			if r["id"] == id {
				found = true
				if r["phase"] != c.phase {
					t.Fatalf("%s: %v", id, r)
				}
			}
		}
		if !found {
			t.Fatalf("missing %s: %v", id, rows)
		}
	}
}

func TestActiveRowsLeaveOutNotifiedPastTheFollowupWindow(t *testing.T) {
	e := resolveEnv(t)
	old := ago(3 * time.Hour)
	for _, id := range []string{"o1", "o2", "o3"} {
		e.request(t, id, "plain", "b", "notified", "old", "created_at='"+old+"', notified_at='"+old+"'")
	}
	e.request(t, "fresh", "plain", "b", "pending", "x", "")
	rows := e.requests(t, "?active=1&from=plain", asPlain)
	if len(rows) != 1 || rows[0]["id"] != "fresh" {
		t.Fatalf("%v", rows)
	}
}

func TestActiveListKeepsANotifiedRequestWhoseTargetIsStillWorking(t *testing.T) {
	e := resolveEnv(t)
	e.exec(t, "INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,started_at) VALUES('rk','b','running','working','pk','keep','t')")
	e.exec(t, "INSERT INTO conversations (id, bot_id, created_at) VALUES ('cb', 'b', 't')")
	e.exec(t, "INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at) VALUES ('tk','cb','web','completed','ok','t'), ('tq','cb','web','completed','ok','t')")
	e.request(t, "kept", "plain", "b", "notified", "x", "to_run_id='rk', to_turn_id='tk', created_at='"+ago(15*time.Minute)+"', notified_at='"+ago(10*time.Minute)+"'")
	e.request(t, "quiet", "plain", "b", "notified", "x", "to_turn_id='tq', notified_at='"+ago(10*time.Minute)+"'")
	e.f.followups = map[string]map[string]any{"kept": {"state": "waiting", "notices": 1, "until": "u"}, "quiet": {"state": "ended", "notices": 1, "until": "u"}}
	rows := e.requests(t, "?active=1&from=plain", asPlain)
	if len(rows) != 1 || rows[0]["id"] != "kept" || rows[0]["phase"] != "running" || rows[0]["followup"].(map[string]any)["state"] != "waiting" {
		t.Fatalf("%v", rows)
	}
	all := e.requests(t, "?from=plain", asPlain)
	for _, r := range all {
		if r["id"] == "quiet" && (r["phase"] != nil || r["followup"].(map[string]any)["state"] != "ended") {
			t.Fatalf("%v", r)
		}
	}
}

func TestRelayRequestRowsCarryEveryRustField(t *testing.T) {
	e := resolveEnv(t)
	e.request(t, "parent", "b", "plain", "delivered", "p", "")
	e.request(t, "child", "plain", "cx", "pending", "c", "origin_request_id='parent', cluster='haiku', redirected_from='adv'")
	rows := e.requests(t, "?from=plain&to=cx", asUser)
	if len(rows) != 1 {
		t.Fatalf("%v", rows)
	}
	want := []string{"id", "from_bot_id", "to_bot_id", "to_run_id", "to_turn_id", "state", "created_at", "answered_at", "notified_at", "notice_turn_id", "processed_at", "attempts", "error", "redirected_from", "origin_from_bot_id", "title", "cluster", "work_started_at", "phase", "followup", "waiting_background"}
	if len(rows[0]) != len(want) {
		t.Fatalf("%v", rows[0])
	}
	for _, k := range want {
		if _, ok := rows[0][k]; !ok {
			t.Fatalf("missing %s", k)
		}
	}
	if rows[0]["origin_from_bot_id"] != "b" || rows[0]["cluster"] != "haiku" || rows[0]["attempts"] != float64(0) {
		t.Fatalf("%v", rows[0])
	}
	if rows := e.requests(t, "?from=b", asPlain); len(rows) != 1 {
		t.Fatalf("no chain without active: %v", rows)
	}
	if rows := e.requests(t, "?active=1&from=b", asPlain); len(rows) != 2 {
		t.Fatalf("via chain: %v", rows)
	}
	if w := e.do(http.MethodGet, "/api/relay-requests?from=a&from=b", "", asPlain); w.Code != http.StatusBadRequest || w.Body.String() != `{"error":"bad_request","message":"Failed to deserialize query string: duplicate field `+"`from`"+`"}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestRelayRequestsSQLIsRustsWordForWord(t *testing.T) {
	for name, drifted := range map[string]bool{
		"via_chain":   relayViaChain != "EXISTS(SELECT 1 FROM chain c JOIN relay_requests p ON p.id=c.anc_id WHERE c.child_id=r.id AND p.from_bot_id=?)",
		"rows_head":   relayRowsHead != "WITH RECURSIVE chain(child_id,anc_id,depth) AS (SELECT id,origin_request_id,1 FROM relay_requests WHERE origin_request_id IS NOT NULL UNION ALL SELECT c.child_id,p.origin_request_id,c.depth+1 FROM chain c JOIN relay_requests p ON p.id=c.anc_id WHERE p.origin_request_id IS NOT NULL AND c.depth<3) SELECT r.id,r.from_bot_id,r.to_bot_id,r.to_run_id,r.to_turn_id,r.state,r.created_at,r.answered_at,r.notified_at,r.notice_turn_id,r.processed_at,r.attempts,r.error,r.redirected_from,r.cluster,r.prompt_text,t.created_at AS turn_created_at,t.status AS turn_status,t.delivery AS turn_delivery,rn.agent_status AS run_agent_status,(SELECT p.from_bot_id FROM relay_requests p WHERE p.id=r.origin_request_id) AS origin_from_bot_id FROM relay_requests r LEFT JOIN turns t ON t.id=r.to_turn_id LEFT JOIN runs rn ON rn.id=r.to_run_id WHERE (? IS NULL OR r.from_bot_id=? OR r.to_bot_id=? OR (?=1 AND ",
		"rows_from":   relayRowsFrom != ")) AND (? IS NULL OR r.from_bot_id=? OR (?=1 AND ",
		"rows_to":     relayRowsTo != ")) AND (? IS NULL OR r.to_bot_id=?) AND (?=0 OR r.state IN ('pending','delivered')) AND (?=0 OR (r.state IN ('pending','delivered') OR (r.state='notified' AND ",
		"rows_tail":   relayRowsTail != ">=?))) ORDER BY r.created_at DESC",
		"notified_ts": relayNotifiedTS != "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', r.notified_at), r.notified_at)",
	} {
		if drifted {
			t.Fatalf("%s drifted", name)
		}
	}
}

func TestOnlyNotifiedRequestsCarryAFollowup(t *testing.T) {
	e := resolveEnv(t)
	e.exec(t, "INSERT INTO conversations (id, bot_id, created_at) VALUES ('cb', 'b', 't')")
	e.exec(t, "INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at) VALUES ('answered','cb','web','completed','ok','t'), ('notified','cb','web','completed','ok','t')")
	for _, state := range []string{"answered", "notified"} {
		e.request(t, state, "plain", "b", state, state, "to_turn_id='"+state+"', notified_at='t'")
	}
	e.f.followups = map[string]map[string]any{"answered": {"state": "ended"}, "notified": {"state": "ended"}}
	for _, r := range e.requests(t, "?from=plain", asPlain) {
		if got := r["followup"] != nil; got != (r["id"] == "notified") {
			t.Fatalf("%v: followup %v", r["id"], r["followup"])
		}
	}
	if !slices.Equal(e.f.followed, []string{"notified"}) {
		t.Fatalf("followup looked up for %v", e.f.followed)
	}
}

func TestAFollowupWindowPastTimeDurationKeepsTheWorkingNotifiedRequest(t *testing.T) {
	e := resolveEnv(t)
	t.Setenv("AM_RELAY_FOLLOWUP_SEC", "9223372037")
	e.exec(t, "INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,started_at) VALUES('rk','b','running','working','pk','keep','t')")
	e.exec(t, "INSERT INTO conversations (id, bot_id, created_at) VALUES ('cb', 'b', 't')")
	e.exec(t, "INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at) VALUES ('tk','cb','web','completed','ok','t'), ('tq','cb','web','completed','ok','t')")
	e.request(t, "kept", "plain", "b", "notified", "x", "to_run_id='rk', to_turn_id='tk', created_at='"+ago(15*time.Minute)+"', notified_at='"+ago(10*time.Minute)+"'")
	e.request(t, "ancient", "plain", "b", "notified", "x", "to_run_id='rk', to_turn_id='tq', created_at='1700-01-01T00:00:00.000Z', notified_at='1700-01-01T00:00:00.000Z'")
	e.f.followups = map[string]map[string]any{"kept": {"state": "waiting"}, "ancient": {"state": "waiting"}}
	rows := e.requests(t, "?active=1&from=plain", asPlain)
	if len(rows) != 1 || rows[0]["id"] != "kept" || rows[0]["phase"] != "running" {
		t.Fatalf("%v", rows)
	}
	if len(e.up.Seen()) != 0 {
		t.Fatalf("proxied %v", e.up.Seen())
	}
}

func TestOnlyACutoffChronoCannotRepresentIsLeftToRust(t *testing.T) {
	e := resolveEnv(t)
	t.Setenv("AM_RELAY_FOLLOWUP_SEC", "8250000000000")
	e.requests(t, "?from=plain", asPlain)
	if len(e.up.Seen()) != 0 {
		t.Fatalf("the -259406 cutoff is inside chrono's range and an empty list needs no until: %v", e.up.Seen())
	}
	for _, v := range []string{"8400000000000", "9223372036854776"} {
		t.Setenv("AM_RELAY_FOLLOWUP_SEC", v)
		hits := len(e.up.Seen())
		if w := e.do(http.MethodGet, "/api/relay-requests?from=plain", "", asPlain); w.Code != http.StatusInternalServerError || w.Body.String() != `{"error":"internal","message":"relay follow-up window is out of range"}` || len(e.up.Seen()) != hits {
			t.Fatalf("%s: %d %s %v", v, w.Code, w.Body, e.up.Seen())
		}
	}
	if w := e.do(http.MethodGet, "/api/relay-requests?active=1", "", asPlain); w.Code != http.StatusBadRequest {
		t.Fatalf("active_requires_from comes first: %d", w.Code)
	}
}

func TestANotifiedRowWhoseUntilChronoCannotRepresentIsLeftToRust(t *testing.T) {
	e := resolveEnv(t)
	t.Setenv("AM_RELAY_FOLLOWUP_SEC", "8250000000000")
	e.exec(t, "INSERT INTO conversations (id, bot_id, created_at) VALUES ('cb', 'b', 't')")
	e.exec(t, "INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at) VALUES ('t1','cb','web','completed','ok','t'), ('t2','cb','web','completed','ok','t')")
	e.request(t, "noturn", "plain", "b", "notified", "x", "notified_at='"+ago(10*time.Minute)+"'")
	e.request(t, "answered", "plain", "b", "answered", "x", "to_turn_id='t1', notified_at='"+ago(10*time.Minute)+"'")
	e.requests(t, "?from=plain", asPlain)
	if len(e.up.Seen()) != 0 {
		t.Fatalf("Rust computes no until for these rows: %v", e.up.Seen())
	}
	e.request(t, "late", "plain", "b", "notified", "x", "to_turn_id='t2', notified_at='"+ago(10*time.Minute)+"'")
	if w := e.do(http.MethodGet, "/api/relay-requests?from=plain", "", asPlain); w.Code != http.StatusInternalServerError || w.Body.String() != `{"error":"internal","message":"relay follow-up window is out of range"}` || len(e.up.Seen()) != 0 {
		t.Fatalf("%d %s %v", w.Code, w.Body, e.up.Seen())
	}
}
