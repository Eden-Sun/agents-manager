package core

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

var _ = APIUsagePorts{Config: (*config.Store)(nil), Stuck: (*runner.Sweeper)(nil)}

type usageFake struct {
	cfg   config.Config
	err   error
	stuck *runner.StuckInfo
	asked []string
}

func (f *usageFake) Get() (config.Config, error) { return f.cfg, f.err }
func (f *usageFake) DetectStuck(_ context.Context, bot string) *runner.StuckInfo {
	f.asked = append(f.asked, bot)
	return f.stuck
}

const usageBotToken = "bot-token-api-0123456789abcdef0123456"

const usageSeed = `INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, deleted_at) VALUES ('api-gone', 'p', 'ag', 'claude-api', 'x', 't', 't');
INSERT INTO conversations(id,bot_id,created_at) VALUES('c-api','api','t'),('c-oa','oa','t');
INSERT INTO turns(id,conversation_id,origin,status,created_at,completed_at,cache_ttl_secs) VALUES
 ('t1','c-api','web','completed','2026-11-15T03:00:00.000Z','2026-11-15T03:00:02.000Z',3600),
 ('t2','c-api','web','in_flight','2026-11-15T03:05:00.000Z',NULL,300),
 ('o1','c-oa','web','completed','2026-11-15T03:00:00.000Z',NULL,300);
INSERT INTO api_bot_attempts(id,bot_id,turn_id,generation,ordinal,request_hash,requested_speed,actual_speed,state,usage_json,reserved_microusd,estimated_microusd,pricing_version,created_at,finished_at) VALUES
 ('a0','api','t1',1,0,'h','standard','standard','recorded','{"input_tokens":100,"output_tokens":50,"cache_read_input_tokens":300,"cache_creation_input_tokens":100}',4000000,2000,'v','2026-11-15T03:00:00.000Z','2026-11-15T03:00:01.000Z'),
 ('a1','api','t2',1,1,'h','fast',NULL,'reserved',NULL,4100000,NULL,'v','2026-11-15T03:05:00.000Z',NULL),
 ('a2','api',NULL,1,2,'h','standard',NULL,'unknown',NULL,4200000,NULL,'v','2026-11-15T03:06:00.000Z',NULL),
 ('a3','api',NULL,1,3,'h','standard',NULL,'failed',NULL,4300000,NULL,'v','2026-11-15T03:07:00.000Z',NULL),
 ('b0','oa','o1',1,0,'h','standard',NULL,'recorded','{"input_tokens":1000,"cached_tokens":600,"cache_write_tokens":100,"output_tokens":50,"reasoning_tokens":20,"effort":"low","auto_lowered_effort":true}',1,250000,'v','2026-11-15T03:00:00.000Z','2026-11-15T03:00:01.000Z');
`

func usageEnv(t *testing.T) (*env, *usageFake) {
	t.Helper()
	e := newEnvWith(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('api','p','api','claude-api','"+usageBotToken+"','t','user');")
	e.exec(t, usageSeed)
	f := &usageFake{cfg: config.DefaultConfig()}
	f.cfg.ClaudeAPI.APIBot.MaxAPICallsPerTurn, f.cfg.ClaudeAPI.APIBot.TurnTimeoutSecs, f.cfg.ClaudeAPI.APIBot.CompactAtInputTokens = 21, 1801, 150_000
	f.cfg.OpenAIAPI.APIBot.MaxAPICallsPerTurn, f.cfg.OpenAIAPI.APIBot.TurnTimeoutSecs = 7, 601
	rt := *runtime.Load()
	rt.APIUsage = APIUsagePorts{Config: f, Stuck: f}
	if err := Configure(rt); err != nil {
		t.Fatal(err)
	}
	return e, f
}

func (e *env) usage(bot string, headers []string) (int, string) {
	w := e.do(http.MethodGet, "/api/bots/"+bot+"/api-usage", "", headers)
	return w.Code, strings.TrimSpace(w.Body.String())
}

const claudeUsageBody = `{"attempts":{"failed":1,"recorded":1,"reserved":1,"total":4,"unknown":1},"bot_id":"api",` +
	`"cache":{"expires_at":"2026-11-15T04:00:01.000Z","last_request_at":"2026-11-15T03:00:01.000Z","ttl_secs":3600,"working":true},"cache_hit_rate":0.6,` +
	`"context":{"compact_at":150000,"tokens":500},"cost_microusd":{"recorded":2000,"reserved":4100000,"unknown":4200000},` +
	`"last":{"at":"2026-11-15T03:00:00.000Z","auto_lowered_effort":false,"cache_creation_input_tokens":100,"cache_read_input_tokens":300,"effort":null,"input_tokens":100,"output_tokens":50,"speed":"standard"},` +
	`"stuck":null,"tokens":{"cache_creation":100,"cache_read":300,"input":100,"output":50},"turns":[` +
	`{"auto_lowered_effort":false,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0.0,"effort":null,"in_flight":true,"input_tokens":0,"max_calls":21,"output_tokens":0,"requests":1,"reserved_usd":4.1,"speed":"fast","started_at":"2026-11-15T03:05:00.000Z","turn_id":"t2","turn_timeout_secs":1801},` +
	`{"auto_lowered_effort":false,"cache_read_tokens":300,"cache_write_tokens":100,"cost_usd":0.002,"effort":null,"in_flight":false,"input_tokens":100,"max_calls":21,"output_tokens":50,"requests":1,"reserved_usd":0.0,"speed":"standard","started_at":"2026-11-15T03:00:00.000Z","turn_id":"t1","turn_timeout_secs":1801}]}`

func TestAPIUsageSumsAttemptsAndIsUserOnly(t *testing.T) {
	e, f := usageEnv(t)
	want(t, e.do(http.MethodGet, "/api/bots/api/api-usage", "", asUser), http.StatusOK, claudeUsageBody)
	if strings.Join(f.asked, ",") != "api" {
		t.Fatalf("asked %v", f.asked)
	}
	forbidden := `{"error":"forbidden","reason":"user_only"}`
	self := []string{"X-AM-Bot-Id", "api", "X-AM-Bot-Token", usageBotToken}
	for _, path := range []string{"/api/bots/api/api-usage", "/api/bots/api/turns/t1/api-timeline"} {
		for _, who := range [][]string{self, asPlain, asAGM} {
			want(t, e.do(http.MethodGet, path, "", who), http.StatusForbidden, forbidden)
		}
	}
	if len(f.asked) != 1 || len(e.up.Seen()) != 0 {
		t.Fatalf("a refused bot reaches nothing: %v %v", f.asked, e.up.Seen())
	}
}

func TestAPIUsageReadsTheOpenAIShapeAndItsOwnLimits(t *testing.T) {
	e, f := usageEnv(t)
	f.stuck = &runner.StuckInfo{Reason: "reserved_attempt_timeout", Message: "請求預留逾時未有結果"}
	want(t, e.do(http.MethodGet, "/api/bots/oa/api-usage", "", asUser), http.StatusOK, `{"attempts":{"failed":0,"recorded":1,"reserved":0,"total":1,"unknown":0},"bot_id":"oa",`+
		`"cache":{"expires_at":null,"last_request_at":"2026-11-15T03:00:01.000Z","ttl_secs":null,"working":false},"cache_hit_rate":0.6,`+
		`"context":{"compact_at":null,"tokens":1000},"cost_microusd":{"recorded":250000,"reserved":0,"unknown":0},`+
		`"last":{"at":"2026-11-15T03:00:00.000Z","auto_lowered_effort":true,"cache_creation_input_tokens":100,"cache_read_input_tokens":600,"effort":"low","input_tokens":300,"output_tokens":50,"speed":"standard"},`+
		`"stuck":{"message":"請求預留逾時未有結果","reason":"reserved_attempt_timeout"},"tokens":{"cache_creation":100,"cache_read":600,"input":300,"output":50},"turns":[`+
		`{"auto_lowered_effort":true,"cache_read_tokens":600,"cache_write_tokens":100,"cost_usd":0.25,"effort":"low","in_flight":false,"input_tokens":300,"max_calls":7,"output_tokens":50,"reasoning_tokens":20,"requests":1,"reserved_usd":0.0,"speed":"standard","started_at":"2026-11-15T03:00:00.000Z","turn_id":"o1","turn_timeout_secs":601}]}`)
}

func TestAPIUsageOfAnUnusedBotIsNullsNotZeros(t *testing.T) {
	e, f := usageEnv(t)
	f.cfg.ClaudeAPI.APIBot.CompactAtInputTokens = 0
	want(t, e.do(http.MethodGet, "/api/bots/adv/api-usage", "", asUser), http.StatusOK, `{"attempts":{"failed":0,"recorded":0,"reserved":0,"total":0,"unknown":0},"bot_id":"adv",`+
		`"cache":{"expires_at":null,"last_request_at":null,"ttl_secs":null,"working":false},"cache_hit_rate":null,"context":{"compact_at":null,"tokens":null},`+
		`"cost_microusd":{"recorded":0,"reserved":0,"unknown":0},"last":null,"stuck":null,"tokens":{"cache_creation":0,"cache_read":0,"input":0,"output":0},"turns":[]}`)
}

func TestAPIUsageAndTimelineRefuseInRustsOrder(t *testing.T) {
	e, _ := usageEnv(t)
	rt := *runtime.Load()
	rt.APIUsage = APIUsagePorts{}
	if err := Configure(rt); err != nil {
		t.Fatal(err)
	}
	noBot := `{"error":"not_found","what":"bot"}`
	for path, c := range map[string]struct {
		code int
		body string
	}{
		"/api/bots/nobody/api-usage":               {http.StatusNotFound, noBot},
		"/api/bots/api-gone/api-usage":             {http.StatusNotFound, noBot},
		"/api/bots/gone/api-usage":                 {http.StatusNotFound, noBot},
		"/api/bots/b/api-usage":                    {http.StatusBadRequest, `{"error":"bad_request","reason":"not_api_bot"}`},
		"/api/bots/nobody/turns/t1/api-timeline":   {http.StatusNotFound, noBot},
		"/api/bots/api-gone/turns/t1/api-timeline": {http.StatusNotFound, noBot},
		"/api/bots/b/turns/nope/api-timeline":      {http.StatusBadRequest, `{"error":"bad_request","message":"only claude-api bots have api timeline"}`},
		"/api/bots/api/turns/nope/api-timeline":    {http.StatusNotFound, `{"error":"not_found","what":"turn"}`},
		"/api/bots/api/turns/o1/api-timeline":      {http.StatusNotFound, `{"error":"not_found","what":"turn"}`},
	} {
		if w := e.do(http.MethodGet, path, "", asUser); w.Code != c.code || strings.TrimSpace(w.Body.String()) != c.body {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}

func TestAPIUsageWithoutItsPortsIsNotWired(t *testing.T) {
	for what, drop := range map[string]func(*APIUsagePorts){
		"api_usage_config": func(p *APIUsagePorts) { p.Config = nil },
		"api_usage_stuck":  func(p *APIUsagePorts) { p.Stuck = nil },
	} {
		e, _ := usageEnv(t)
		rt := *runtime.Load()
		drop(&rt.APIUsage)
		if err := Configure(rt); err != nil {
			t.Fatal(err)
		}
		want(t, e.do(http.MethodGet, "/api/bots/api/api-usage", "", asUser), http.StatusServiceUnavailable, notWiredBody(what))
		if w := e.do(http.MethodGet, "/api/bots/api/turns/t1/api-timeline", "", asUser); w.Code != http.StatusOK {
			t.Fatalf("the timeline needs neither port: %d %s", w.Code, w.Body)
		}
		if len(e.up.Seen()) != 0 {
			t.Fatalf("not proxied: %v", e.up.Seen())
		}
	}
}

func TestAPIUsageFailuresAreUpstreamNotZeros(t *testing.T) {
	e, f := usageEnv(t)
	f.err = errors.New("config broke")
	want(t, e.do(http.MethodGet, "/api/bots/api/api-usage", "", asUser), http.StatusBadGateway, `{"error":"upstream","message":"config broke"}`)
	f.err = nil
	e.exec(t, "UPDATE api_bot_attempts SET usage_json='{bad' WHERE id='a0'")
	if code, body := e.usage("api", asUser); code != http.StatusBadGateway || !strings.Contains(body, "malformed JSON") {
		t.Fatalf("%d %s", code, body)
	}
	e.exec(t, "UPDATE api_bot_attempts SET ordinal='x' WHERE id='a0'")
	want(t, e.do(http.MethodGet, "/api/bots/api/turns/t1/api-timeline", "", asUser), http.StatusBadGateway,
		"{\"error\":\"upstream\",\"message\":\"error occurred while decoding column 2: mismatched types; Rust type `i64` (as SQL type `INTEGER`) is not compatible with SQL type `TEXT`\"}")
}

func TestAPITimelineAnswersTheTurnsBreakdown(t *testing.T) {
	e, _ := usageEnv(t)
	want(t, e.do(http.MethodGet, "/api/bots/api/turns/t1/api-timeline", "", asUser), http.StatusOK, `{"bot_id":"api","completed_at":"2026-11-15T03:00:02.000Z","created_at":"2026-11-15T03:00:00.000Z","duration_ms":2000,"halt_reason":"end_turn","status":"completed","summary":{"breakdown":{`+
		`"cache_read":{"cost_usd":0.00006,"percentage":3.0,"tokens":300},"cache_write":{"cost_usd":0.0008,"percentage":40.0,"tokens":100},"compaction":{"cost_usd":0.0,"percentage":0.0,"tokens":0},`+
		`"input":{"cost_usd":0.0004,"percentage":20.0,"tokens":100},"output":{"cost_usd":0.001,"percentage":50.0,"tokens":50},"server_tool":{"cost_usd":0.0,"percentage":0.0,"tokens":0}},`+
		`"largest_item":{"category":"output","cost_usd":0.001,"label":"輸出","percentage":50.0},"suggestions":["快取冷掉重寫花費 $0.001；若在快取保留期（1 小時）內送出，快取讀取僅需 $0.000，可省約 $0.001（省 98%）。"],"total_cost_usd":0.002},`+
		`"timeline":[{"cache_read_tokens":300,"cache_write_tokens":100,"cost_usd":0.002,"duration_ms":1000,"input_tokens":100,"iteration_type":"message","ordinal":0,"output_tokens":50,"speed":"standard","stop_reason":null,"timestamp":"2026-11-15T03:00:00.000Z","type":"request"},`+
		`{"halt_reason":"end_turn","status":"completed","timestamp":"2026-11-15T03:00:02.000Z","type":"turn_end"}],"total_cost_usd":0.002,"turn_id":"t1"}`)
}

func TestUnconfiguredAPIUsageAnswersNotWired(t *testing.T) {
	e, _ := usageEnv(t)
	reset()
	for _, path := range []string{"/api/bots/api/api-usage", "/api/bots/api/turns/t1/api-timeline"} {
		if w := e.do(http.MethodGet, path, "", asUser); w.Code != http.StatusServiceUnavailable || w.Body.String() != `{"error":"unavailable","reason":"live_not_wired"}` || len(e.up.Seen()) != 0 {
			t.Fatalf("%s: %d %s unhandled %v", path, w.Code, w.Body, e.up.Seen())
		}
	}
}
