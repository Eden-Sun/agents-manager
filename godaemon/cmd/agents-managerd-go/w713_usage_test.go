package main

import (
	"context"
	"net/http"
	"testing"
)

const w713Seed = `
INSERT INTO bots(id,project_id,name,kind,model,hook_token,created_at) VALUES('w713-api','b7-p','api','claude-api','claude-sonnet-4-6','w713-proof','t');
INSERT INTO conversations(id,bot_id,created_at) VALUES('w713-conv','w713-api','t');
INSERT INTO turns(id,conversation_id,origin,status,created_at,completed_at) VALUES('w713-turn','w713-conv','web','completed','2000-01-01T03:00:00Z','2000-01-01T03:00:02Z');
INSERT INTO api_bot_attempts(id,bot_id,turn_id,generation,ordinal,request_hash,requested_speed,state,usage_json,reserved_microusd,estimated_microusd,pricing_version,created_at,finished_at) VALUES
('w713-attempt','w713-api','w713-turn',1,0,'h','standard','recorded','{"input_tokens":9,"iterations":[{"type":"message","input_tokens":4}]}',0,0,'v','2000-01-01T03:00:00Z','2000-01-01T03:00:01Z');
`

const w713Usage = "/api/bots/w713-api/api-usage"
const w713Timeline = "/api/bots/w713-api/turns/w713-turn/api-timeline"

func TestWiredAPIUsageAndTimelineRefuseBothMachinePrincipals(t *testing.T) {
	e := b1Core(t)
	apibotExec(t, e.c, w713Seed)
	for _, path := range []string{w713Usage, w713Timeline} {
		for name, headers := range map[string]map[string]string{
			"bot":   {"X-AM-Bot-Id": "w713-api", "X-AM-Bot-Token": "w713-proof"},
			"child": b1Proof(),
		} {
			t.Run(path+"/"+name, func(t *testing.T) {
				body := w7JSON(t, e.as(headers, http.MethodGet, path), http.StatusForbidden)
				if body["reason"] != "user_only" {
					t.Fatalf("%s refusal: %v", name, body)
				}
			})
		}
		w7JSON(t, e.as(map[string]string{"X-AM-Token": bp1UIToken}, http.MethodGet, path), http.StatusOK)
	}
	if len(e.upstream()) != 0 {
		t.Fatalf("private reads forwarded: %v", e.upstream())
	}
}

func TestWiredAPIUsageShowsTheSingleIterationAndCurrentStuckState(t *testing.T) {
	e := b1Core(t)
	e.c.state.Startup.SetReady(false)
	if err := apibotStep(t, e.c).run(context.Background()); err != nil || !e.c.apibot.gate.Ready() {
		t.Fatalf("startup gate: %v", err)
	}
	apibotExec(t, e.c, w713Seed)
	get := func(path string) map[string]any {
		return w7JSON(t, e.as(map[string]string{"X-AM-Token": bp1UIToken}, http.MethodGet, path), http.StatusOK)
	}

	u := get(w713Usage)
	if u["context"].(map[string]any)["tokens"] != float64(4) || u["stuck"] != nil {
		t.Fatalf("single-iteration context or healthy state: %v", u)
	}
	items := get(w713Timeline)["timeline"].([]any)
	if len(items) != 2 {
		t.Fatalf("want one request and turn-end rows: %v", items)
	}
	req, end := items[0].(map[string]any), items[1].(map[string]any)
	if req["type"] != "request" || req["input_tokens"] != float64(4) || end["type"] != "turn_end" {
		t.Fatalf("timeline: %v", items)
	}

	apibotExec(t, e.c, "UPDATE api_bot_attempts SET state='reserved' WHERE id='w713-attempt'")
	u = get(w713Usage)
	stuck, _ := u["stuck"].(map[string]any)
	if stuck["reason"] != "reserved_attempt_timeout" || stuck["message"] != "請求預留逾時未有結果" || u["cache_hit_rate"] != nil {
		t.Fatalf("stuck state or zero-input cache hit rate: %v", u)
	}
}
