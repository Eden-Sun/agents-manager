package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/contract"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

var openAPITrialPath = filepath.Join("..", "..", "..", "docs", "openapi", "core.json")

func loadOpenAPITrial(t *testing.T) *openAPIDoc {
	t.Helper()
	doc, err := loadOpenAPIDoc(openAPITrialPath)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

type openAPIOperation struct {
	path      string
	responses map[string]any
}

func (d *openAPIDoc) getOperations(t *testing.T) map[string]openAPIOperation {
	t.Helper()
	paths, ok := d.root["paths"].(map[string]any)
	if !ok {
		t.Fatal("no paths")
	}
	out := map[string]openAPIOperation{}
	for path, item := range paths {
		methods, _ := item.(map[string]any)
		for method := range methods {
			if method != "get" {
				t.Errorf("%s: only GET operations are part of this trial, found %s", path, method)
			}
		}
		get, ok := methods["get"].(map[string]any)
		if !ok {
			t.Errorf("%s: no get operation", path)
			continue
		}
		responses, ok := get["responses"].(map[string]any)
		if !ok || len(responses) == 0 {
			t.Errorf("%s: no responses", path)
			continue
		}
		out[path] = openAPIOperation{path: path, responses: responses}
	}
	return out
}

func (d *openAPIDoc) responseSchema(op openAPIOperation, status int) (any, error) {
	r, ok := op.responses[strconv.Itoa(status)].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("status %d is not documented", status)
	}
	if ref, ok := r["$ref"].(string); ok {
		var err error
		if r, err = d.resolve(ref); err != nil {
			return nil, err
		}
	}
	content, _ := r["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	schema, ok := media["schema"]
	if !ok || len(content) != 1 {
		return nil, fmt.Errorf("status %d must document exactly one application/json schema", status)
	}
	return schema, nil
}

func TestOpenAPITrialDocument(t *testing.T) {
	doc := loadOpenAPITrial(t)
	if v, _ := doc.root["openapi"].(string); v != "3.1.0" {
		t.Errorf("openapi = %q, want 3.1.0", v)
	}
	var errs []string
	schemas, _ := doc.root["components"].(map[string]any)["schemas"].(map[string]any)
	if len(schemas) == 0 {
		t.Fatal("no component schemas")
	}
	for name, s := range schemas {
		doc.lintSchema(s, "#/components/schemas/"+name, &errs)
	}
	registered := map[string]bool{}
	for _, p := range routes.Patterns() {
		registered[p] = true
	}
	ops := doc.getOperations(t)
	if len(ops) != 6 {
		t.Errorf("the trial covers %d operations, want 6", len(ops))
	}
	for path, op := range ops {
		if !registered["GET "+path] {
			errs = append(errs, fmt.Sprintf("GET %s is documented but not registered", path))
		}
		for status := range op.responses {
			code, err := strconv.Atoi(status)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: response key %q is not a status code", path, status))
				continue
			}
			s, err := doc.responseSchema(op, code)
			if err != nil {
				errs = append(errs, path+": "+err.Error())
				continue
			}
			doc.lintSchema(s, path+" "+status, &errs)
		}
	}
	sort.Strings(errs)
	if len(errs) > 0 {
		t.Errorf("docs/openapi/core.json:\n%s", strings.Join(errs, "\n"))
	}
}

func seedOpenAPITrial(t *testing.T, fx liveAuthzFixture) {
	t.Helper()
	const stamp = "2026-12-01T00:00:0%d.000Z"
	attachments := `[{"id":"a1","name":"x.png","mime":"image/png","size":3,"path":"/tmp/x.png"}]`
	quote := `{"message_id":"m0","who":"assistant","when":"2026-12-01T00:00:00.000Z","quote":"q"}`
	stmts := []struct {
		q    string
		args []any
	}{
		{"INSERT INTO conversations(id,bot_id,created_at) VALUES('zr-conv-b',?,?)", []any{fx.ids.BotB, fmt.Sprintf(stamp, 0)}},
		{"INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,herdr_session,native_session_id,started_at,status_json,status_line) VALUES('zr-run-b',?,'running','working','pane-b','b-botb','test','sess-b',?,'{\"model\":{\"id\":\"x\"}}','line')", []any{fx.ids.BotB, fmt.Sprintf(stamp, 0)}},
		{"INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at,completed_at) VALUES('zr-turn-1','zr-conv-b','zr-run-b','web','completed','ok','crid-1',?,?)", []any{fmt.Sprintf(stamp, 1), fmt.Sprintf(stamp, 2)}},
		{"INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at) VALUES('zr-turn-2','zr-conv-b','web','queued','pending',?)", []any{fmt.Sprintf(stamp, 3)}},
		{"INSERT INTO messages(id,conversation_id,turn_id,role,content,source,attachments_json,created_at,sent_via,reply_quote_json) VALUES('zr-msg-1','zr-conv-b','zr-turn-1','user','hi','web',?,?,'send_now',?)", []any{attachments, fmt.Sprintf(stamp, 1), quote}},
		{"INSERT INTO messages(id,conversation_id,turn_id,role,content,source,incomplete,relay_from,created_at,keep_warm) VALUES('zr-msg-2','zr-conv-b','zr-turn-1','assistant','hello','hook',1,?,?,1)", []any{fx.ids.BotA, fmt.Sprintf(stamp, 2)}},
		{"INSERT INTO ledger_items(id,project_id,code_no,source_message_id,title,deliverable,created_at,updated_at) VALUES('zr-ledger-1',?,1,'zr-msg-1','ship it','deadbeefcafe',?,?)", []any{fx.ids.ProjectB, fmt.Sprintf(stamp, 1), fmt.Sprintf(stamp, 1)}},
		{"INSERT INTO panes(pane_id,host,workspace_id,tab_id,cwd,kind,owner_bot_id,project_id,purpose,foreground,listen_ports,last_output_at,first_seen,last_seen,owned_by,label) VALUES('pane-svc','local','w1','t1','/tmp/pb','service',?,?,'dev server','node','3000,+5173',?,?,?,'bot','svc')", []any{fx.ids.BotB, fx.ids.ProjectB, fmt.Sprintf(stamp, 0), fmt.Sprintf(stamp, 0), fmt.Sprintf(stamp, 0)}},
		{"INSERT INTO panes(pane_id,host,kind,last_output_at,first_seen,last_seen) VALUES('pane-shell','local','shell',?,?,?)", []any{fmt.Sprintf(stamp, 0), fmt.Sprintf(stamp, 0), fmt.Sprintf(stamp, 0)}},
	}
	for _, s := range stmts {
		if _, err := fx.conn.Exec(s.q, s.args...); err != nil {
			t.Fatalf("%s: %v", s.q, err)
		}
	}
}

type openAPITrialProbe struct {
	op     string
	target string
}

var openAPITrialProbes = []openAPITrialProbe{
	{"/api/session", "/api/session"},
	{"/api/state", "/api/state"},
	{"/api/bots/{id}/messages", "/api/bots/$BOT_B/messages?limit=200"},
	{"/api/bots/{id}/messages", "/api/bots/$BOT_B/messages?limit=1"},
	{"/api/bots/{id}/messages", "/api/bots/zr-missing-bot/messages"},
	{"/api/panes", "/api/panes"},
	{"/api/panes", "/api/panes?unowned=1"},
	{"/api/quota", "/api/quota"},
	{"/api/schedules/holidays", "/api/schedules/holidays"},
}

func openAPITrialRequests() []httpSurfaceRequest {
	var out []httpSurfaceRequest
	for _, p := range openAPITrialProbes {
		base := contract.RoleRequest{Method: http.MethodGet, Path: p.op, Target: p.target}
		for _, pr := range contract.RolePrincipals {
			r := base
			r.Principal = pr.Name
			out = append(out, httpSurfaceRequest{RoleRequest: r})
		}
		for _, id := range serviceSurfacePrincipals {
			r := base
			r.Principal = "service:" + id
			out = append(out, httpSurfaceRequest{RoleRequest: r, service: id})
		}
	}
	return out
}

func TestOpenAPITrialLiveResponses(t *testing.T) {
	doc := loadOpenAPITrial(t)
	ops := doc.getOperations(t)
	fx := newLiveAuthzFixture(t)
	seedOpenAPITrial(t, fx)
	seen := map[string]int{}
	var bodies = map[string]any{}
	var errs []string
	for _, r := range openAPITrialRequests() {
		op, ok := ops[r.Path]
		if !ok {
			t.Fatalf("%s is probed but not documented", r.Path)
		}
		req, err := r.build(fx.ids)
		if err != nil {
			t.Fatal(err)
		}
		req.RemoteAddr = "127.0.0.1:1234"
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		res := rec.Result()
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		where := fmt.Sprintf("%s GET %s -> %d", r.Principal, r.Target, res.StatusCode)
		schema, err := doc.responseSchema(op, res.StatusCode)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v: %s", where, err, raw))
			continue
		}
		seen[fmt.Sprintf("%s %d", r.Path, res.StatusCode)]++
		if ct := surfaceContentType(res.Header); ct != "application/json" {
			errs = append(errs, fmt.Sprintf("%s: Content-Type %s, want application/json", where, ct))
			continue
		}
		v, err := decodeJSONNumbers(raw)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", where, err))
			continue
		}
		var bad []string
		doc.validate(schema, v, "$", &bad)
		for _, b := range bad {
			errs = append(errs, where+": "+b)
		}
		if res.StatusCode == http.StatusOK {
			bodies[r.Principal+" "+r.Target] = v
		}
	}
	for path, op := range ops {
		for status := range op.responses {
			if seen[path+" "+status] == 0 {
				errs = append(errs, fmt.Sprintf("GET %s documents %s but no probe produced it", path, status))
			}
		}
	}
	if len(errs) > 0 {
		if len(errs) > 60 {
			errs = append(errs[:60], fmt.Sprintf("… %d more", len(errs)-60))
		}
		t.Errorf("responses drifted from docs/openapi/core.json:\n%s", strings.Join(errs, "\n"))
	}

	page, _ := bodies["user /api/bots/$BOT_B/messages?limit=200"].(map[string]any)
	if msgs, _ := page["messages"].([]any); len(msgs) != 2 {
		t.Errorf("seeded messages did not come back: %v", page)
	} else if last, _ := msgs[1].(map[string]any); last["relay_from_name"] == nil {
		t.Errorf("relay fields were not exercised: %v", last)
	} else if first, _ := msgs[0].(map[string]any); first["ledger_items"] == nil {
		t.Errorf("ledger items were not exercised: %v", first)
	}
	if panes, _ := bodies["user /api/panes"].(map[string]any)["panes"].([]any); len(panes) != 2 {
		t.Errorf("seeded panes did not come back: %v", panes)
	}
	state, _ := bodies["user /api/state"].(map[string]any)
	if raw, _ := json.Marshal(state); !strings.Contains(string(raw), `"queued_turn":{`) || !strings.Contains(string(raw), `"run":{`) {
		t.Error("user state carries no bot with a run and a queued turn")
	}
	scoped, _ := bodies["self /api/state"].(map[string]any)
	if _, ok := scoped["hosts"]; ok || scoped == nil {
		t.Errorf("bot-scoped state was not exercised: %v", slices.Sorted(maps.Keys(scoped)))
	}
	t.Logf("checked %d responses: %v", len(openAPITrialRequests()), seen)
}

func TestOpenAPITrialQuotaShape(t *testing.T) {
	doc := loadOpenAPITrial(t)
	at := "2026-12-01T00:00:00.000Z"
	title := "Reset"
	until := "2026-12-02T00:00:00.000Z"
	bucket := "five_hour"
	plan := "Pro"
	account := "a@example.com"
	reason := "rate_limited"
	window := &quota.Window{UsedPct: 42.5, ResetsAt: &until, ObservedAt: &at}
	full := quota.Quota{
		FiveHour: window, SevenDay: window, Fable: window, ArgonWeekly: window, ClaudeGPTFiveHour: window, ClaudeGPTWeekly: window,
		ResetCredits: &quota.ResetCredits{Available: 1, Title: &title, ExpiresAt: &until, Credits: []quota.ResetCredit{{ID: "c1", Title: &title, Status: "available", GrantedAt: &at, ExpiresAt: &until}}},
		LimitHit:     &quota.LimitHit{Message: "limit", Until: &until, At: at, Bucket: &bucket},
		Plan:         &plan, UpdatedAt: at, Source: "statusline", Account: &account, Host: "local", ErrorReason: &reason,
	}
	bare := quota.Quota{UpdatedAt: at, Source: "probe", Host: "local"}
	fullV, err := quota.QuotaValue(full, false)
	if err != nil {
		t.Fatal(err)
	}
	fullV["reset_offer_snoozed_until"] = until
	bareV, err := quota.QuotaValue(bare, true)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"kinds": map[string]any{"codex": fullV, "claude": bareV, "grok": nil}})
	if err != nil {
		t.Fatal(err)
	}
	v, err := decodeJSONNumbers(raw)
	if err != nil {
		t.Fatal(err)
	}
	var errs []string
	doc.validate(map[string]any{"$ref": "#/components/schemas/Quota"}, v, "$", &errs)
	if len(errs) > 0 {
		t.Errorf("a populated quota snapshot does not match the Quota schema:\n%s", strings.Join(errs, "\n"))
	}
}
