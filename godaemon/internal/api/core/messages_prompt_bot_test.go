package core

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

const (
	alfaToken  = "tok-alfa-0123456789abcdef0123456789ab"
	bravoToken = "tok-bravo-0123456789abcdef0123456789a"
	mgrToken   = "tok-mgr-0123456789abcdef0123456789abc"
	pcToken    = "tok-pc-0123456789abcdef0123456789abcd"
	kidToken   = "tok-kid-0123456789abcdef0123456789abc"
)

const promptBots = `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, role, parent_bot_id) VALUES
  ('alfa', 'p', 'alfa', 'claude', '` + alfaToken + `', 't', 'user', NULL, NULL),
  ('bravo', 'p', 'bravo', 'claude', '` + bravoToken + `', 't', 'user', NULL, NULL),
  ('mgr', 'p', 'mgr', 'claude', '` + mgrToken + `', 't', 'user', 'manager', NULL),
  ('pc', 'p', 'pc', 'claude', '` + pcToken + `', 't', 'user', NULL, NULL),
  ('kid', 'p', 'kid', 'claude', '` + kidToken + `', 't', 'user', NULL, 'pc');
`

var (
	asAlfa = []string{"X-AM-Bot-Id", "alfa", "X-AM-Bot-Token", alfaToken}
	asMgr  = []string{"X-AM-Bot-Id", "mgr", "X-AM-Bot-Token", mgrToken}
)

func promptEnv(t *testing.T) *env {
	t.Helper()
	e := newEnvWith(t, promptBots)
	e.exec(t, promptBots)
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('agm', 'p', 'agm', 'claude', ?, 't', 'user')", agmToken)
	e.exec(t, "INSERT INTO supervisor_roles (role, bot_id, created_at, updated_at) VALUES ('responder', 'agm', 't', 't')")
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('rb','b','running','idle','pb','ab','t')")
	e.exec(t, "INSERT INTO conversations (id, bot_id, created_at) VALUES ('cb','b','t')")
	e.exec(t, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivery_verified, created_at) VALUES ('t1','cb','rb','web','in_flight','ok',1,'t')")
	e.f.out = ports.PromptOut{TurnID: "t1", MessageID: "m1", Delivery: "ok"}
	return e
}

func expertPromptEnv(t *testing.T) *env {
	e := promptEnv(t)
	e.exec(t, "UPDATE projects SET mode='expert' WHERE id='p'")
	e.exec(t, "UPDATE bots SET role='advisor', model='claude-opus-5-5' WHERE id='adv'")
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at, runtime_role_policy) VALUES ('rm','mgr','running','idle','pm','am','t','p:local:expert:manager')")
	return e
}

var asBravo = []string{"X-AM-Bot-Id", "bravo", "X-AM-Bot-Token", bravoToken}

func relayed(from string, as []string, crid string, extra string) (string, []string) {
	return `{"text":"幫我看一下","client_request_id":"` + crid + `","relay_from":"` + from + `"` + extra + `}`, as
}

func reasonOf(t *testing.T, body string) string {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(body)
	}
	s, _ := v["reason"].(string)
	return s
}

func decode(t *testing.T, body string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(body)
	}
	return v
}

func TestAnotherBotsTokenCannotSpeakAsAlfa(t *testing.T) {
	e := promptEnv(t)
	body, h := relayed("alfa", asBravo, "mismatch", "")
	w := e.do(http.MethodPost, "/api/bots/b/prompt", body, h)
	if w.Code != http.StatusForbidden || reasonOf(t, w.Body.String()) != "relay_from_mismatch" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.calls(t, "")
	e.nothingWritten(t)
}

func TestNobodyCanClaimToBeTheDaemonOverHTTP(t *testing.T) {
	e := promptEnv(t)
	for _, as := range [][]string{asUser, asAlfa} {
		body, h := relayed("daemon", as, "d", "")
		if w := e.do(http.MethodPost, "/api/bots/b/prompt", body, h); w.Code != http.StatusForbidden || reasonOf(t, w.Body.String()) != "relay_from_reserved" {
			t.Fatalf("%v: %d %s", as, w.Code, w.Body)
		}
	}
	e.calls(t, "")
	e.nothingWritten(t)
}

func TestABotWithItsOwnTokenIsAVerifiedRelay(t *testing.T) {
	e := promptEnv(t)
	body, h := relayed("alfa", asAlfa, "verified", "")
	want(t, e.do(http.MethodPost, "/api/bots/b/prompt", body, h), http.StatusOK, `{"turn_id":"t1","message_id":"m1","delivery":"ok"}`)
	e.calls(t, "intercept:b:alfa,prompt:b:幫我看一下:verified:[]:false:-")
	if r := e.f.relays[0]; r.From == nil || *r.From != "alfa" || r.Unverified || r.QueueClass != ports.QueueClassRelay {
		t.Fatalf("%+v", r)
	}
}

func TestAnUnsignedRelayIsRefusedAndWritesNothing(t *testing.T) {
	e := promptEnv(t)
	body, h := relayed("alfa", asUser, "unsigned", "")
	if w := e.do(http.MethodPost, "/api/bots/b/prompt", body, h); w.Code != http.StatusForbidden || reasonOf(t, w.Body.String()) != "relay_from_token_required" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	body, h = relayed("alfa", asUser, "sis", `,"start_if_stopped":true`)
	if w := e.do(http.MethodPost, "/api/bots/b/prompt", body, h); w.Code != http.StatusForbidden {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.calls(t, "")
	e.nothingWritten(t)
}

func TestRelayedDraftActionsAreRefusedBeforeTheLifecycle(t *testing.T) {
	e := promptEnv(t)
	for _, extra := range []string{`,"clear_draft":true,"expect_draft_token":"d"`, `,"submit_draft":true,"expect_draft_token":"d"`} {
		body, h := relayed("alfa", asAlfa, db.NewULID(), extra)
		want(t, e.do(http.MethodPost, "/api/bots/b/prompt", body, h), http.StatusBadRequest, `{"error":"bad_request","message":"clear_draft / submit_draft are for the user's own prompts, not relayed ones"}`)
	}
	e.calls(t, "intercept:b:alfa,intercept:b:alfa")
}

func TestRequestsToTheResponderFollowTheSameRule(t *testing.T) {
	e := promptEnv(t)
	e.f.intercept = map[string]any{"queued": true, "via": "inbox"}
	body, h := relayed("alfa", asBravo, "agm-mismatch", "")
	if w := e.do(http.MethodPost, "/api/bots/agm/prompt", body, h); w.Code != http.StatusForbidden {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	body, h = relayed("alfa", asAlfa, "agm-signed", "")
	want(t, e.do(http.MethodPost, "/api/bots/b/prompt", body, h), http.StatusAccepted, `{"queued":true,"via":"inbox"}`)
	body, h = relayed("alfa", asUser, "agm-unsigned", "")
	if w := e.do(http.MethodPost, "/api/bots/b/prompt", body, h); w.Code != http.StatusForbidden {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.calls(t, "intercept:b:alfa")
}

func TestAPresentButUnusableTokenIsAMismatchNotAMissingOne(t *testing.T) {
	e := promptEnv(t)
	for _, raw := range []string{"", "   ", "\xff\xfe"} {
		for _, as := range [][]string{asUser, {"X-AM-Bot-Id", "alfa"}} {
			body, h := relayed("alfa", as, "bad-token", "")
			r := e.req(http.MethodPost, "/api/bots/b/prompt", body, h)
			r.Header["X-Am-Bot-Token"] = []string{raw}
			if w := e.serve(r); w.Code != http.StatusUnauthorized {
				t.Fatalf("%q %v: %d %s", raw, as, w.Code, w.Body)
			}
		}
	}
	e.calls(t, "")
	e.nothingWritten(t)
}

func TestAWrongTokenNeverRevealsWhetherTheBotExists(t *testing.T) {
	e := promptEnv(t)
	for _, from := range []string{"alfa", "01MNOSUCHBOTIDATALL0000000", "gone"} {
		body, h := relayed(from, asBravo, "probe", "")
		if w := e.do(http.MethodPost, "/api/bots/b/prompt", body, h); w.Code != http.StatusForbidden || reasonOf(t, w.Body.String()) != "relay_from_mismatch" {
			t.Fatalf("%s: %d %s", from, w.Code, w.Body)
		}
	}
	body, h := relayed("01MNOSUCHBOTIDATALL0000000", asUser, "absent-nosig", "")
	if w := e.do(http.MethodPost, "/api/bots/b/prompt", body, h); w.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.calls(t, "")
	e.nothingWritten(t)
}

func TestABotCannotRelayAMessageToItself(t *testing.T) {
	e := promptEnv(t)
	for _, as := range [][]string{asUser, asAlfa} {
		body, h := relayed("alfa", as, "self", "")
		if w := e.do(http.MethodPost, "/api/bots/alfa/prompt", body, h); w.Code != http.StatusBadRequest || reasonOf(t, w.Body.String()) != "relay_self" {
			t.Fatalf("%v: %d %s", as, w.Code, w.Body)
		}
	}
	e.calls(t, "")
	e.nothingWritten(t)
	body, h := relayed("bravo", asBravo, "self-ok", "")
	if w := e.do(http.MethodPost, "/api/bots/b/prompt", body, h); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestABotPrincipalRelaysAsItselfAndBotOnlyFlagsAreRefused(t *testing.T) {
	e := promptEnv(t)
	if w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"x","client_request_id":"c1"}`, asAlfa); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if r := e.f.relays[0]; r.From == nil || *r.From != "alfa" {
		t.Fatalf("%+v", r)
	}
	for _, c := range []struct{ body, want string }{
		{`{"text":"x","share_reply_visible":true}`, `{"error":"forbidden","reason":"user_only"}`},
		{`{"text":"x","send_now":true}`, `{"error":"forbidden","reason":"user_only"}`},
		{`{"text":"x","start_if_stopped":true}`, `{"error":"forbidden","reason":"user_only"}`},
		{`{"text":"x","reply_quote":{"message_id":"m","quote":"q"}}`, `{"error":"bad_request","reason":"reply_quote_user_only"}`},
		{`{"text":"x","relay_from":"bravo"}`, ""},
	} {
		w := e.do(http.MethodPost, "/api/bots/b/prompt", c.body, asAlfa)
		if c.want == "" {
			if w.Code != http.StatusForbidden || reasonOf(t, w.Body.String()) != "relay_from_mismatch" {
				t.Fatalf("%s: %d %s", c.body, w.Code, w.Body)
			}
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(w.Body.String()), strings.TrimSuffix(c.want, "}")) {
			t.Fatalf("%s: %d %s", c.body, w.Code, w.Body)
		}
	}
	e.calls(t, "intercept:b:alfa,prompt:b:x:c1:[]:false:-")
}

func TestAResponderRoleMayStartOrInterrupt(t *testing.T) {
	e := promptEnv(t)
	if w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"x","client_request_id":"c","send_now":true}`, asAGM); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestClaudeAPINonAdvisorDispatchIsForbidden(t *testing.T) {
	e := expertPromptEnv(t)
	e.exec(t, "UPDATE bots SET role='executor' WHERE id='api'")
	w := e.do(http.MethodPost, "/api/bots/api/prompt", `{"text":"consult","client_request_id":"c1","expect_result":true}`, asMgr)
	if w.Code != http.StatusForbidden || decode(t, w.Body.String())["error"] != "member_not_dispatchable" || decode(t, w.Body.String())["message"] != "api 是 claude-api（純 API 模型），只接受顧問請教，或母子模式下同專案頂層 bot 的請教（--expect-result）" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestClaudeAPIAdvisorRefusesAttachmentsAndNonExpectResult(t *testing.T) {
	e := expertPromptEnv(t)
	want(t, e.do(http.MethodPost, "/api/bots/adv/prompt", `{"text":"consult","client_request_id":"c1"}`, asMgr), http.StatusBadRequest, `{"error":"bad_request","message":"api_native_prompt_unsupported: advisor requires expect_result"}`)
	want(t, e.do(http.MethodPost, "/api/bots/adv/prompt", `{"text":"consult","client_request_id":"c2","expect_result":true,"attachments":["att-1"]}`, asMgr), http.StatusBadRequest, `{"error":"bad_request","message":"api_native_prompt_unsupported"}`)
}

func requestRow(t *testing.T, e *env, id string) (string, *string) {
	t.Helper()
	var state string
	var errText *string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT state, error FROM relay_requests WHERE id=?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			t.Fatal("no request")
		}
		return rows.Scan(&state, &errText)
	}); err != nil {
		t.Fatal(err)
	}
	return state, errText
}

func TestClaudeAPIAdvisorTotalCapErrorFailsTheRelayRequest(t *testing.T) {
	e := expertPromptEnv(t)
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('ra','adv','running','idle','pa','aa','t')")
	e.f.capHit = true
	w := e.do(http.MethodPost, "/api/bots/adv/prompt", `{"text":"consult","client_request_id":"cap-c1","expect_result":true}`, asMgr)
	v := decode(t, w.Body.String())
	if w.Code != http.StatusAccepted || v["delivery"] != "failed" || v["error"] != "api_total_cap_reached:cap=1:spent=1.5" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if state, why := requestRow(t, e, v["request_id"].(string)); state != "failed" || why == nil || !strings.Contains(*why, "api_total_cap_reached") {
		t.Fatal(state, why)
	}
	e.calls(t, "")
}

func TestClaudeAPIAdvisorBusyStaysPending(t *testing.T) {
	e := expertPromptEnv(t)
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('ra','adv','running','idle','pa','aa','t')")
	e.exec(t, "INSERT INTO conversations (id, bot_id, created_at) VALUES ('ca','adv','t')")
	e.exec(t, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('tf','ca','ra','web','in_flight','ok','t')")
	w := e.do(http.MethodPost, "/api/bots/adv/prompt", `{"text":"busy question","client_request_id":"busy-c1","expect_result":true}`, asMgr)
	v := decode(t, w.Body.String())
	if w.Code != http.StatusAccepted || v["delivery"] != "pending" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if state, _ := requestRow(t, e, v["request_id"].(string)); state != "pending" {
		t.Fatal(state)
	}
	e.exec(t, "UPDATE turns SET status='completed' WHERE id='tf'")
	e.calls(t, "")
}

func TestClaudeAPIAdvisorIdlePromptsNativelyWithTheRelayKey(t *testing.T) {
	e := expertPromptEnv(t)
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('ra','adv','running','idle','pa','aa','t')")
	e.exec(t, "INSERT INTO conversations (id, bot_id, created_at) VALUES ('ca','adv','t')")
	e.exec(t, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivery_verified, created_at) VALUES ('ta','ca','ra','web','in_flight','ok',1,'t')")
	e.exec(t, "UPDATE turns SET status='completed' WHERE id='ta'")
	e.f.apiOut = ports.PromptOut{TurnID: "ta", MessageID: "ma", Delivery: "ok"}
	w := e.do(http.MethodPost, "/api/bots/adv/prompt", `{"text":"q","client_request_id":"api-1","expect_result":true,"cache_ttl":"1h"}`, asMgr)
	v := decode(t, w.Body.String())
	if w.Code != http.StatusOK || v["turn_id"] != "ta" || v["message_id"] != "ma" || v["delivery"] != "ok" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.calls(t, "api-prompt:adv:q:relay-request:"+v["request_id"].(string)+":3600:[]")
	if state, _ := requestRow(t, e, v["request_id"].(string)); state != "delivered" {
		t.Fatal(state)
	}
}

func TestClaudeAPIAdvisorStoppedAutoStartsOrFailsTheRequest(t *testing.T) {
	e := expertPromptEnv(t)
	w := e.do(http.MethodPost, "/api/bots/adv/prompt", `{"text":"consult stopped advisor","client_request_id":"c-ok","expect_result":true}`, asMgr)
	if v := decode(t, w.Body.String()); w.Code != http.StatusAccepted || v["delivery"] != "pending" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	reason := "start_failed:api_bot_disabled"
	e.f.apiStart = &reason
	w = e.do(http.MethodPost, "/api/bots/adv/prompt", `{"text":"consult stopped advisor","client_request_id":"c-stopped","expect_result":true}`, asMgr)
	v := decode(t, w.Body.String())
	if w.Code != http.StatusAccepted || v["delivery"] != "failed" || v["error"] != reason {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if state, why := requestRow(t, e, v["request_id"].(string)); state != "failed" || why == nil || *why != reason {
		t.Fatal(state, why)
	}
	e.calls(t, "api-start:adv,api-start:adv")
}

func TestParentChildTopLevelBotsCanConsultAnAPIBot(t *testing.T) {
	e := promptEnv(t)
	e.exec(t, "UPDATE projects SET mode='parent_child' WHERE id='p'")
	asPC := []string{"X-AM-Bot-Id", "pc", "X-AM-Bot-Token", pcToken}
	asKid := []string{"X-AM-Bot-Id", "kid", "X-AM-Bot-Token", kidToken}
	if w := e.do(http.MethodPost, "/api/bots/oa/prompt", `{"text":"consult","client_request_id":"p1"}`, asPC); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "requires expect_result") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := e.do(http.MethodPost, "/api/bots/oa/prompt", `{"text":"consult","client_request_id":"c1"}`, asKid); w.Code != http.StatusForbidden || decode(t, w.Body.String())["error"] != "member_not_dispatchable" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.exec(t, "UPDATE projects SET mode='expert' WHERE id='p'")
	if w := e.do(http.MethodPost, "/api/bots/oa/prompt", `{"text":"consult","client_request_id":"p2"}`, asPC); w.Code != http.StatusForbidden || decode(t, w.Body.String())["error"] != "member_not_dispatchable" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestAUserPromptToAClaudeAPIBotMayCarryAttachments(t *testing.T) {
	e := expertPromptEnv(t)
	if w := e.do(http.MethodPost, "/api/bots/adv/prompt", `{"text":"看圖","client_request_id":"u1","attachments":["att-1"]}`, asUser); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.calls(t, "prompt:adv:看圖:u1:[att-1]:false:-")
}

func TestAResultRequestRequiresABotPrincipal(t *testing.T) {
	e := promptEnv(t)
	want(t, e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"hello","expect_result":true}`, asUser), http.StatusBadRequest, `{"error":"bad_request","message":"expect_result requires a bot principal"}`)
	if n := e.count(t, "SELECT COUNT(*) FROM relay_requests"); n != 0 {
		t.Fatal(n)
	}
}

func (e *env) count(t *testing.T, stmt string, args ...any) int {
	t.Helper()
	var n int
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTheSameAuthenticatedRequestIDQueuesOnlyOnce(t *testing.T) {
	e := promptEnv(t)
	var ids []any
	for range 2 {
		w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"please answer","client_request_id":"stable-key","expect_result":true,"queue_if_busy":true}`, asAlfa)
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		ids = append(ids, decode(t, w.Body.String())["request_id"])
	}
	if ids[0] != ids[1] || e.count(t, "SELECT COUNT(*) FROM relay_requests WHERE from_bot_id='alfa' AND to_bot_id='b'") != 1 {
		t.Fatal(ids)
	}
	e.calls(t, "queue-if-busy:b:please answer:relay-request:"+ids[0].(string)+":[]:false:-")
	if r := e.f.relays[0]; r.From == nil || *r.From != "alfa" || r.QueueClass != ports.QueueClassRelay {
		t.Fatalf("%+v", r)
	}
	w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"other","client_request_id":"stable-key","expect_result":true}`, asAlfa)
	want(t, w, http.StatusConflict, `{"error":"conflict","reason":"client_request_id reused with different request"}`)
}

func TestTheFirstRequestHoldsTheLockAndRespectsATerminalState(t *testing.T) {
	for _, terminal := range []string{"failed", "delivered"} {
		e := promptEnv(t)
		rt := runtime.Load()
		locks := relay.NewLocks()
		rt.Requests.Locks = locks
		rt.Requests.AfterInsert = func(ctx context.Context, crid string) {
			if unlock, ok := locks.TryLock("relay-request:" + e.lastRequest(t)); ok {
				unlock()
				t.Error("the sweep must find the request locked")
			}
			if terminal == "delivered" {
				e.exec(t, "UPDATE relay_requests SET state='delivered', to_turn_id='t1' WHERE client_request_id=?", crid)
			} else {
				e.exec(t, "UPDATE relay_requests SET state='failed' WHERE client_request_id=?", crid)
			}
		}
		w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"work","client_request_id":"race","expect_result":true}`, asAlfa)
		v := decode(t, w.Body.String())
		if w.Code != http.StatusOK || v["state"] != terminal {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if (terminal == "delivered") != (v["turn_id"] == "t1") {
			t.Fatalf("%s", w.Body)
		}
		e.calls(t, "")
	}
}

func (e *env) lastRequest(t *testing.T) string {
	t.Helper()
	var id string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT id FROM relay_requests ORDER BY id DESC LIMIT 1")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&id)
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAPermanentDeliveryRefusalFailsTheRequestAndATransientOneKeepsItPending(t *testing.T) {
	e := promptEnv(t)
	e.f.err = &ports.LcError{Kind: ports.LcBad, Message: "nope"}
	w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"w","client_request_id":"perm","expect_result":true}`, asAlfa)
	v := decode(t, w.Body.String())
	if w.Code != http.StatusAccepted || v["delivery"] != "failed" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if state, why := requestRow(t, e, v["request_id"].(string)); state != "failed" || *why != "request could not be delivered" {
		t.Fatal(state)
	}
	e.f.err = &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "x"}}
	w = e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"w","client_request_id":"temp","expect_result":true}`, asAlfa)
	if v := decode(t, w.Body.String()); w.Code != http.StatusAccepted || v["delivery"] != "pending" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestExpectResultRefusesMismatchedRelaysAndIncompatibleFlags(t *testing.T) {
	e := promptEnv(t)
	for _, c := range []struct{ body, msg string }{
		{`{"text":" ","expect_result":true}`, "text must not be empty"},
		{`{"text":"x","expect_result":true,"queue_if_busy":true,"ack":true}`, "expect_result cannot be combined with interruption, startup, drafts or acknowledgement"},
		{`{"text":"x","expect_result":true,"attachments":["nope"]}`, "unknown attachment `nope`"},
		{`{"text":"x","expect_result":true,"cluster":"haiku"}`, ""},
	} {
		w := e.do(http.MethodPost, "/api/bots/b/prompt", c.body, asAlfa)
		if c.msg == "" {
			want(t, w, http.StatusForbidden, `{"error":"forbidden","reason":"cluster_manager_only"}`)
			continue
		}
		want(t, w, http.StatusBadRequest, `{"error":"bad_request","message":"`+c.msg+`"}`)
	}
	if e.count(t, "SELECT COUNT(*) FROM relay_requests") != 0 {
		t.Fatal("nothing persisted")
	}
	e.calls(t, "")
}

func TestRetryingAClusterRequestAfterItMovedReturnsTheOriginal(t *testing.T) {
	e := promptEnv(t)
	e.exec(t, "UPDATE projects SET mode='expert' WHERE id='p'")
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, role, model) VALUES ('w1','p','w1','claude','h1','t','user','executor','claude-haiku-5-5'), ('w2','p','w2','claude','h2w','t','user','executor','claude-haiku-5-5')")
	e.exec(t, "UPDATE bots SET model='claude-haiku-5-5' WHERE id='mgr'")
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at, runtime_role_policy) VALUES ('rm','mgr','running','idle','pm','am','t','p:local:expert:manager'), ('r1','w1','running','working','p1','a1','t','p:local:expert:executor'), ('r2','w2','running','working','p2','a2','t','p:local:expert:executor')")
	rt := runtime.Load()
	cl := &expertcluster.Deps{Store: e.store, Quotas: noQuotas{}, Identities: noIdentities{}, FiveHour: noFiveHour{}, Deputy: &relay.Deps{Store: e.store, Locks: relay.NewLocks()}}
	rt.Cluster = cl
	send := func(text string) (int, map[string]any) {
		w := e.do(http.MethodPost, "/api/bots/w1/prompt", `{"text":"`+text+`","client_request_id":"stable-key","expect_result":true,"cluster":"haiku"}`, asMgr)
		return w.Code, decode(t, w.Body.String())
	}
	code, first := send("work")
	if code != http.StatusAccepted || first["delivery"] != "pending" || first["cluster"] != "haiku" {
		t.Fatal(code, first)
	}
	request := first["request_id"].(string)
	e.exec(t, "UPDATE runs SET agent_status='idle' WHERE bot_id='w2'")
	if got, err := cl.ClaimTarget(context.Background(), request, "w1", "haiku"); err != nil || got == nil || *got != "w2" {
		t.Fatal(got, err)
	}
	e.exec(t, "UPDATE runs SET agent_status='working' WHERE bot_id='w2'")
	for _, state := range []string{"pending", "delivered", "answered"} {
		e.exec(t, "UPDATE relay_requests SET state=? WHERE id=?", state, request)
		code, again := send("work")
		if code != http.StatusOK || again["request_id"] != request || again["state"] != state || e.count(t, "SELECT COUNT(*) FROM relay_requests WHERE from_bot_id='mgr'") != 1 {
			t.Fatal(state, code, again)
		}
	}
	if code, _ := send("different"); code != http.StatusConflict {
		t.Fatal(code)
	}
	e.calls(t, "")
}

func TestTheRouteGuardsRustsResponseStrings(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		raw, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		src.Write(raw)
	}
	for _, m := range []string{
		`"expect_result requires a bot principal"`, `"expect_result requires authenticated relay"`, `"text must not be empty"`,
		`"expect_result cannot be combined with interruption, startup, drafts or acknowledgement"`,
		`"target is not a member of that cluster"`, `"reason": "cluster_manager_only"`, `"reason": "cluster_not_dispatchable"`,
		`"clear_draft / submit_draft are for the user's own prompts, not relayed ones"`,
		`"api_native_prompt_unsupported: advisor requires expect_result"`,
		`（純 API 模型），只接受顧問請教，或母子模式下同專案頂層 bot 的請教（--expect-result）`,
		`secs = 300`,
	} {
		if !strings.Contains(src.String(), m) {
			t.Fatalf("core sources no longer have %s", m)
		}
	}
}

func TestAStoppedMemberIsStartedAndTheRelayRequestIsPersisted(t *testing.T) {
	e := expertPromptEnv(t)
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, role) VALUES ('wk','p','start-worker','claude','hw','t','user','executor')")
	runtime.Load().Cluster = &expertcluster.Deps{Store: e.store, Quotas: noQuotas{}, Identities: noIdentities{}, FiveHour: noFiveHour{}, Deputy: &relay.Deps{Store: e.store, Locks: relay.NewLocks()}}
	e.f.start = func(bot string) error {
		e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('r-wk', ?, 'running', 'idle', 'p-wk', 'a-wk', 't')", bot)
		return nil
	}
	w := e.do(http.MethodPost, "/api/bots/wk/prompt", `{"text":"do it","client_request_id":"auto-1","expect_result":true}`, asMgr)
	v := decode(t, w.Body.String())
	if w.Code != http.StatusOK || v["turn_id"] != "t1" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.calls(t, "start:wk,queue-if-busy:wk:do it:relay-request:"+v["request_id"].(string)+":[]:false:-")
	if state, _ := requestRow(t, e, v["request_id"].(string)); state != "delivered" {
		t.Fatal(state)
	}
	if r := e.f.relays[0]; r.From == nil || *r.From != "mgr" || r.QueueClass != ports.QueueClassRelay {
		t.Fatalf("%+v", r)
	}
}

func TestReplayingANotifiedRequestAfterANewConversationDoesNotDeliverAgain(t *testing.T) {
	e := promptEnv(t)
	e.exec(t, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at, completed_at) VALUES ('tn','cb','web','completed','ok','t','t')")
	e.exec(t, "INSERT INTO relay_requests (id, from_bot_id, to_bot_id, client_request_id, prompt_text, attachments_json, to_turn_id, state, created_at) VALUES ('rq','alfa','b','stable','please answer','[]','tn','notified','t')")
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('archived','p','archived-owner','claude','archived','t')")
	e.exec(t, "UPDATE conversations SET bot_id='archived' WHERE id='cb'")
	e.exec(t, "INSERT INTO conversations (id, bot_id, created_at) VALUES ('cb2','b','t')")
	w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"please answer","client_request_id":"stable","expect_result":true}`, asAlfa)
	want(t, w, http.StatusOK, `{"delivery":"notified","message_id":null,"request_id":"rq","state":"notified","turn_id":"tn"}`)
	if n := e.count(t, "SELECT COUNT(*) FROM turns WHERE conversation_id='cb2'"); n != 0 {
		t.Fatal(n)
	}
	e.calls(t, "")
}

func TestAPlainSignedRelayStillPassesTheRelayPolicy(t *testing.T) {
	e := promptEnv(t)
	e.exec(t, "UPDATE bots SET role='scheduler' WHERE id='b'")
	w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"hi","client_request_id":"plain-1","relay_from":"alfa"}`, asAlfa)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "schedule_bot_not_dispatchable") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.calls(t, "")
}

func clusterPromptEnv(t *testing.T) *env {
	e := promptEnv(t)
	all := expertcluster.ScopeAll()
	e.f.scope = &all
	e.f.clusters = []expertcluster.Cluster{{Name: "haiku", Members: []expertcluster.Member{{ID: "b", Kind: "claude", ManagerUse: true, Running: true, Active: true, Idle: true}}}}
	return e
}

func sendToCluster(t *testing.T, e *env, crid string) (int, map[string]any) {
	t.Helper()
	w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"work","client_request_id":"`+crid+`","expect_result":true,"cluster":"haiku"}`, asAlfa)
	return w.Code, decode(t, w.Body.String())
}

func TestABusyClusterMemberLeavesTheRequestPendingWithoutClaiming(t *testing.T) {
	e := clusterPromptEnv(t)
	code, v := sendToCluster(t, e, "busy")
	if code != http.StatusAccepted || v["delivery"] != "pending" || v["cluster"] != "haiku" {
		t.Fatal(code, v)
	}
	e.calls(t, "")
}

func TestAClusterClaimThatLandsElsewhereStaysPending(t *testing.T) {
	e := clusterPromptEnv(t)
	e.f.idle = true
	other := "w2"
	e.f.claim = &other
	code, v := sendToCluster(t, e, "moved")
	if code != http.StatusAccepted || v["delivery"] != "pending" || v["cluster"] != "haiku" {
		t.Fatal(code, v)
	}
	e.calls(t, "claim:b")
}

func TestAClusterOutsideTheSendersScopeIsForbidden(t *testing.T) {
	e := clusterPromptEnv(t)
	none := expertcluster.ScopeSpecialist(nil)
	e.f.scope = &none
	code, v := sendToCluster(t, e, "scope")
	if code != http.StatusForbidden || v["reason"] != "cluster_not_dispatchable" {
		t.Fatal(code, v)
	}
	e.calls(t, "")
}

func TestAStartingClaudeAPIAdvisorStaysPendingWithoutAnotherStart(t *testing.T) {
	e := expertPromptEnv(t)
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('ra','adv','starting','unknown','pa','aa','t')")
	w := e.do(http.MethodPost, "/api/bots/adv/prompt", `{"text":"q","client_request_id":"st-1","expect_result":true}`, asMgr)
	if v := decode(t, w.Body.String()); w.Code != http.StatusAccepted || v["delivery"] != "pending" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.calls(t, "")
}

func TestAClaudeAPIRelayWithoutACacheTTLUsesFiveMinutes(t *testing.T) {
	e := expertPromptEnv(t)
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('ra','adv','running','idle','pa','aa','t')")
	e.exec(t, "INSERT INTO conversations (id, bot_id, created_at) VALUES ('ca','adv','t')")
	e.exec(t, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivery_verified, created_at) VALUES ('ta','ca','ra','web','completed','ok',1,'t')")
	e.f.apiOut = ports.PromptOut{TurnID: "ta", MessageID: "ma", Delivery: "ok"}
	w := e.do(http.MethodPost, "/api/bots/adv/prompt", `{"text":"q","client_request_id":"ttl-1","expect_result":true}`, asMgr)
	v := decode(t, w.Body.String())
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.calls(t, "api-prompt:adv:q:relay-request:"+v["request_id"].(string)+":300:[]")
}

func TestAResentRequestReturnsTheOriginalBeforeAnyNewCheck(t *testing.T) {
	for _, c := range []struct {
		name, change string
	}{
		{"member stopped", "UPDATE runs SET state='stopped', ended_at='t' WHERE bot_id='b'"},
		{"permission revoked", "UPDATE bots SET role='scheduler' WHERE id='b'"},
		{"attachment deleted", "DELETE FROM attachments WHERE id='att-r'"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := promptEnv(t)
			e.exec(t, "INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, state, created_at) VALUES ('att-r','alfa','a.txt','text/plain',1,'/l/a','/p/a.txt','local','ready','t')")
			body := `{"text":"please answer","client_request_id":"resend","expect_result":true,"attachments":["att-r"]}`
			w := e.do(http.MethodPost, "/api/bots/b/prompt", body, asAlfa)
			if w.Code != http.StatusOK {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			first := decode(t, w.Body.String())
			before := strings.Join(e.f.calls, ",")
			e.exec(t, c.change)
			w = e.do(http.MethodPost, "/api/bots/b/prompt", body, asAlfa)
			again := decode(t, w.Body.String())
			if w.Code != http.StatusOK || again["request_id"] != first["request_id"] || e.count(t, "SELECT COUNT(*) FROM relay_requests") != 1 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			e.calls(t, before)
		})
	}
}
