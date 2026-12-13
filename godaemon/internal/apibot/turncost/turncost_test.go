package turncost

import (
	"context"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var ctx = context.Background()

const seedBots = `INSERT INTO projects (id, path, label, created_at) VALUES ('p', '/tmp/p', 'p', 't');
INSERT INTO bots (id, project_id, name, kind, model, hook_token, created_at) VALUES
  ('tc-bot', 'p', 'tc', 'claude-api', NULL, 'fake', 't'),
  ('oa', 'p', 'oa', 'openai-api', 'gpt-6-luna', 'fake2', 't');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('tc-conv', 'tc-bot', 't'), ('oa-conv', 'oa', 't');
`

func read[T any](t *testing.T, seed string, fn func(Queryer) (T, error)) (T, error) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seedBots+seed)
	var out T
	err := store.Read(func(q db.CoreConn) (err error) {
		out, err = fn(q)
		return err
	})
	return out, err
}

func js(t *testing.T, v any) string {
	t.Helper()
	s, err := serdejson.MarshalSortedString(v)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func same(t *testing.T, got any, want string) {
	t.Helper()
	if g := js(t, got); g != want {
		t.Fatalf("\n got: %s\nwant: %s", g, want)
	}
}

func decodeAny(t *testing.T, raw string) any {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

var rustContinuation = regexp.MustCompile(`\\\n\s*`)

func TestTheSQLIsRustsVerbatimAndOnlyReads(t *testing.T) {
	for name, stmt := range map[string]string{
		"totals": sqlTotals, "output": sqlOutput, "last": sqlLast, "last_usage": sqlLastUsage,
		"recent_turns": sqlRecentTurns, "cache_last": sqlCacheLast, "cache_working": sqlCacheWorking,
		"bot_kind": sqlBotKind, "timeline_turn": sqlTimelineTurn, "timeline_attempts": sqlTimelineAttempts,
		"timeline_checkpoint": sqlTimelineCheckpoint,
	} {
		want := map[string]string{
			"totals": "SELECT COUNT(*),\n                COALESCE(SUM(state='recorded'),0), COALESCE(SUM(state='reserved'),0), COALESCE(SUM(state='unknown'),0), COALESCE(SUM(state='failed'),0),\n                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(estimated_microusd,0) END),0),\n                COALESCE(SUM(CASE WHEN state='reserved' THEN reserved_microusd END),0),\n                COALESCE(SUM(CASE WHEN state='unknown' THEN COALESCE(estimated_microusd,reserved_microusd) END),0),\n                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.input_tokens'),0) - COALESCE(json_extract(usage_json,'$.cached_tokens'),0) - COALESCE(json_extract(usage_json,'$.cache_write_tokens'),0) END),0),\n                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.cache_read_input_tokens'),json_extract(usage_json,'$.cached_tokens'),0) END),0),\n                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.cache_creation_input_tokens'),json_extract(usage_json,'$.cache_write_tokens'),0) END),0)\n         FROM api_bot_attempts WHERE bot_id=?", "output": "SELECT COALESCE(SUM(COALESCE(json_extract(usage_json,'$.output_tokens'),0)),0) FROM api_bot_attempts WHERE bot_id=? AND state='recorded'", "last": "SELECT actual_speed, requested_speed, usage_json, created_at FROM api_bot_attempts WHERE bot_id=? AND state='recorded' ORDER BY created_at DESC, ordinal DESC LIMIT 1", "last_usage": "SELECT usage_json FROM api_bot_attempts WHERE bot_id=? AND state='recorded' ORDER BY created_at DESC, ordinal DESC LIMIT 1",
			"recent_turns": "SELECT turn_id, COUNT(*),\n                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(estimated_microusd,0) END),0),\n                COALESCE(SUM(CASE WHEN state='reserved' THEN reserved_microusd END),0),\n                COALESCE(SUM(state='reserved'),0),\n                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.input_tokens'),0) - COALESCE(json_extract(usage_json,'$.cached_tokens'),0) - COALESCE(json_extract(usage_json,'$.cache_write_tokens'),0) END),0),\n                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.output_tokens'),0) END),0),\n                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.cache_read_input_tokens'),json_extract(usage_json,'$.cached_tokens'),0) END),0),\n                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.cache_creation_input_tokens'),json_extract(usage_json,'$.cache_write_tokens'),0) END),0),\n                MAX(requested_speed), MIN(created_at),\n                MAX(json_extract(usage_json,'$.effort')),\n                MAX(json_extract(usage_json,'$.auto_lowered_effort')),\n                SUM(CASE WHEN state='recorded' THEN json_extract(usage_json,'$.reasoning_tokens') END)\n         FROM api_bot_attempts WHERE bot_id=? AND turn_id IS NOT NULL AND turn_id<>''\n         GROUP BY turn_id ORDER BY MAX(created_at) DESC, MAX(ordinal) DESC LIMIT 50", "cache_last": "SELECT a.finished_at, t.cache_ttl_secs FROM api_bot_attempts a LEFT JOIN turns t ON t.id=a.turn_id WHERE a.bot_id=? AND a.state='recorded' AND a.finished_at IS NOT NULL ORDER BY a.finished_at DESC, a.ordinal DESC LIMIT 1", "cache_working": "SELECT EXISTS(SELECT 1 FROM api_bot_attempts WHERE bot_id=? AND state='reserved')",
			"bot_kind": "SELECT kind FROM bots WHERE id=?", "timeline_turn": "SELECT t.id, t.status, t.created_at, t.completed_at, t.start_error, b.model, b.fast, t.cache_ttl_secs FROM turns t JOIN conversations c ON c.id = t.conversation_id JOIN bots b ON b.id = c.bot_id WHERE b.id = ? AND t.id = ?", "timeline_attempts": "SELECT id, session_id, ordinal, requested_speed, actual_speed, state, usage_json, reserved_microusd, estimated_microusd, created_at, finished_at FROM api_bot_attempts WHERE bot_id = ? AND turn_id = ? ORDER BY ordinal ASC, created_at ASC",
			"timeline_checkpoint": "SELECT checkpoint_json FROM api_bot_sessions WHERE id = ? AND bot_id = ?",
		}[name]
		if stmt != want {
			t.Errorf("%s drifted", name)
		}
		if !strings.HasPrefix(stmt, "SELECT ") || strings.Contains(stmt, ";") {
			t.Errorf("not a single read: %s", stmt)
		}
	}
}

func TestContextIsTheLastIterationAfterCompactionAndTopLevelOtherwise(t *testing.T) {
	for raw, want := range map[string]int64{
		`{"cache_creation_input_tokens":4332,"cache_read_input_tokens":20653,"input_tokens":2,"output_tokens":533,"iterations":[{"type":"compaction","cache_creation_input_tokens":130581,"input_tokens":38,"output_tokens":8192},{"type":"message","cache_creation_input_tokens":4332,"cache_read_input_tokens":20653,"input_tokens":2,"output_tokens":533}]}`: 24_987,
		`{"input_tokens":9,"iterations":[{"input_tokens":100},{"input_tokens":3}]}`:                                  3,
		`{"input_tokens":2,"cache_read_input_tokens":146154,"cache_creation_input_tokens":1856,"output_tokens":828}`: 148_012,
		`{"input_tokens":9,"iterations":[{"input_tokens":4}]}`:                                                       4,
		`{"input_tokens":7,"iterations":[]}`:                                                                         7,
		`{"input_tokens":7,"iterations":[{"input_tokens":1},5]}`:                                                     7,
		`{"input_tokens":7.0,"cache_read_input_tokens":"3","cache_creation_input_tokens":1}`:                         1,
		`{}`:   0,
		`null`: 0,
	} {
		if got := ContextTokens(decodeAny(t, raw)); got != want {
			t.Errorf("%s: %d, want %d", raw, got, want)
		}
	}
}

func TestCacheExpiryIsLastRequestPlusTheTurnsTTL(t *testing.T) {
	hour, odd := int64(3600), int64(42)
	same(t, cacheJSON(&lastRequest{"2026-11-15T03:00:00.000Z", &hour}, false), `{"expires_at":"2026-11-15T04:00:00.000Z","last_request_at":"2026-11-15T03:00:00.000Z","ttl_secs":3600,"working":false}`)
	same(t, cacheJSON(&lastRequest{"2026-11-15T03:00:00.000Z", nil}, true), `{"expires_at":"2026-11-15T03:05:00.000Z","last_request_at":"2026-11-15T03:00:00.000Z","ttl_secs":300,"working":true}`)
	same(t, cacheJSON(&lastRequest{"2026-11-15T03:00:00.000Z", &odd}, false), `{"expires_at":"2026-11-15T03:05:00.000Z","last_request_at":"2026-11-15T03:00:00.000Z","ttl_secs":300,"working":false}`)
	same(t, cacheJSON(&lastRequest{"soon", nil}, false), `{"expires_at":null,"last_request_at":"soon","ttl_secs":300,"working":false}`)
	same(t, cacheJSON(nil, false), `{"expires_at":null,"last_request_at":null,"ttl_secs":null,"working":false}`)
}

const attemptCols = "INSERT INTO api_bot_attempts(id,bot_id,turn_id,generation,ordinal,request_hash,requested_speed,actual_speed,state,usage_json,reserved_microusd,estimated_microusd,pricing_version,created_at,finished_at) VALUES "

func TestCacheInfoReadsTheLatestFinishedRequestAndOnlyClaudeHasATTL(t *testing.T) {
	seed := `INSERT INTO turns(id,conversation_id,origin,status,created_at,cache_ttl_secs) VALUES('long','tc-conv','web','completed','t',3600),('short','tc-conv','web','completed','t',300);
` + attemptCols + `
 ('a1','tc-bot','short',1,1,'h','standard',NULL,'recorded','{}',1,1,'v','t','2026-11-15T01:00:00.000Z'),
 ('a2','tc-bot','long',1,2,'h','standard',NULL,'recorded','{}',1,1,'v','t','2026-11-15T03:00:00.000Z'),
 ('a3','tc-bot','short',1,3,'h','standard',NULL,'failed',NULL,1,NULL,'v','t','2026-11-15T05:00:00.000Z'),
 ('o1','oa',NULL,1,1,'h','standard',NULL,'recorded','{}',1,1,'v','t','2026-11-15T03:00:00.000Z'),
 ('o2','oa',NULL,1,2,'h','standard',NULL,'reserved',NULL,1,NULL,'v','t',NULL);`
	for bot, want := range map[string]string{
		"tc-bot": `{"expires_at":"2026-11-15T04:00:00.000Z","last_request_at":"2026-11-15T03:00:00.000Z","ttl_secs":3600,"working":false}`,
		"oa":     `{"expires_at":null,"last_request_at":"2026-11-15T03:00:00.000Z","ttl_secs":null,"working":true}`,
		"nobody": `{"expires_at":null,"last_request_at":null,"ttl_secs":null,"working":false}`,
	} {
		got, err := read(t, seed, func(q Queryer) (map[string]any, error) { return CacheInfo(ctx, q, bot) })
		if err != nil {
			t.Fatal(err)
		}
		same(t, got, want)
	}
}

func TestEachTurnRowCarriesTheTimeOfItsFirstRequest(t *testing.T) {
	seed := `INSERT INTO turns(id,conversation_id,origin,status,created_at) VALUES('tc-turn','tc-conv','web','in_flight','t');
` + attemptCols + `
 ('a1','tc-bot','tc-turn',1,1,'h','standard',NULL,'reserved',NULL,100,NULL,'v1','2026-11-15T03:00:00.000Z',NULL),
 ('a2','tc-bot','tc-turn',1,2,'h','standard',NULL,'reserved',NULL,100,NULL,'v1','2026-11-15T03:01:00.000Z',NULL);`
	rows, err := read(t, seed, func(q Queryer) ([]map[string]any, error) { return RecentTurns(ctx, q, "tc-bot") })
	if err != nil {
		t.Fatal(err)
	}
	same(t, rows, `[{"auto_lowered_effort":false,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0.0,"effort":null,"in_flight":true,"input_tokens":0,"output_tokens":0,"requests":2,"reserved_usd":0.0002,"speed":"standard","started_at":"2026-11-15T03:00:00.000Z","turn_id":"tc-turn"}]`)
}

func TestRecentTurnsTakesOpenAICachedTokensOutOfTheInputAndKeepsReasoning(t *testing.T) {
	seed := `INSERT INTO turns(id,conversation_id,origin,status,created_at) VALUES('o-turn','oa-conv','web','completed','t'),('o-old','oa-conv','web','completed','t');
` + attemptCols + `
 ('o0','oa','o-old',1,0,'h','standard',NULL,'recorded','{"input_tokens":1}',1,1500000,'v','2026-11-15T02:00:00.000Z',NULL),
 ('o1','oa','o-turn',1,1,'h','fast',NULL,'recorded','{"input_tokens":1000,"cached_tokens":600,"cache_write_tokens":100,"output_tokens":50,"reasoning_tokens":20,"effort":"low","auto_lowered_effort":true}',1,250000,'v','2026-11-15T03:00:00.000Z',NULL),
 ('o2','oa',NULL,1,2,'h','standard',NULL,'recorded','{"input_tokens":5}',1,1,'v','2026-11-15T04:00:00.000Z',NULL);`
	rows, err := read(t, seed, func(q Queryer) ([]map[string]any, error) { return RecentTurns(ctx, q, "oa") })
	if err != nil {
		t.Fatal(err)
	}
	same(t, rows, `[{"auto_lowered_effort":true,"cache_read_tokens":600,"cache_write_tokens":100,"cost_usd":0.25,"effort":"low","in_flight":false,"input_tokens":300,"output_tokens":50,"reasoning_tokens":20,"requests":1,"reserved_usd":0.0,"speed":"fast","started_at":"2026-11-15T03:00:00.000Z","turn_id":"o-turn"},`+
		`{"auto_lowered_effort":false,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":1.5,"effort":null,"in_flight":false,"input_tokens":1,"output_tokens":0,"requests":1,"reserved_usd":0.0,"speed":"standard","started_at":"2026-11-15T02:00:00.000Z","turn_id":"o-old"}]`)
}

func TestRecentTurnsStopsAtFifty(t *testing.T) {
	seed := `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<51) INSERT INTO turns(id,conversation_id,origin,status,created_at) SELECT 'm'||i,'tc-conv','web','completed','t' FROM n;
INSERT INTO api_bot_attempts(id,bot_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at) SELECT 'a'||id,'tc-bot',id,1,CAST(substr(id,2) AS INTEGER),'h','standard','failed',1,'v','t' FROM turns;`
	rows, err := read(t, seed, func(q Queryer) ([]map[string]any, error) { return RecentTurns(ctx, q, "tc-bot") })
	if err != nil || len(rows) != 50 || rows[0]["turn_id"] != "m51" || rows[49]["turn_id"] != "m2" {
		t.Fatalf("%v %d", err, len(rows))
	}
}

func TestValuesTheRustRowTypeCannotHoldAreErrorsNotRoundedNumbers(t *testing.T) {
	seed := `INSERT INTO turns(id,conversation_id,origin,status,created_at) VALUES('x','tc-conv','web','completed','t');
` + attemptCols + `('a1','tc-bot','x',1,1,'h','standard',NULL,'recorded','{"input_tokens":2.0}',1,1,'v','t',NULL),
 ('o1','oa','x',1,1,'h','standard',NULL,'recorded','{"effort":3}',1,1,'v','t',NULL);`
	_, err := read(t, seed, func(q Queryer) (Totals, error) { return UsageTotals(ctx, q, "tc-bot") })
	if err == nil || err.Error() != "error occurred while decoding column 8: mismatched types; Rust type `i64` (as SQL type `INTEGER`) is not compatible with SQL type `REAL`" {
		t.Fatal(err)
	}
	_, err = read(t, seed, func(q Queryer) ([]map[string]any, error) { return RecentTurns(ctx, q, "oa") })
	if err == nil || err.Error() != "error occurred while decoding column 11: mismatched types; Rust type `core::option::Option<alloc::string::String>` (as SQL type `TEXT`) is not compatible with SQL type `INTEGER`" {
		t.Fatal(err)
	}
}

func TestLastRequestReadsBothUsageShapes(t *testing.T) {
	fast, claude, openai, broken := "fast",
		`{"input_tokens":100,"output_tokens":50,"cache_read_input_tokens":300,"cache_creation_input_tokens":100,"effort":"high","auto_lowered_effort":true}`,
		`{"input_tokens":1000,"cached_tokens":600,"cache_write_tokens":100,"output_tokens":50}`, `{"input_tokens":`
	same(t, lastJSON(&fast, "standard", &claude, "at"), `{"at":"at","auto_lowered_effort":true,"cache_creation_input_tokens":100,"cache_read_input_tokens":300,"effort":"high","input_tokens":100,"output_tokens":50,"speed":"fast"}`)
	same(t, lastJSON(nil, "standard", &openai, "at"), `{"at":"at","auto_lowered_effort":false,"cache_creation_input_tokens":100,"cache_read_input_tokens":600,"effort":null,"input_tokens":300,"output_tokens":50,"speed":"standard"}`)
	for _, usage := range []*string{nil, &broken} {
		same(t, lastJSON(nil, "standard", usage, "at"), `{"at":"at","auto_lowered_effort":false,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"effort":null,"input_tokens":0,"output_tokens":0,"speed":"standard"}`)
	}
}

func TestTheLastContextIsNullOnlyWhenThereIsNoReadableUsage(t *testing.T) {
	for usage, want := range map[string]string{"NULL": "null", "'null'": "0", `'{"input_tokens":5}'`: "5", `'{"input_tokens":'`: "null"} {
		got, err := read(t, attemptCols+`('a1','tc-bot',NULL,1,1,'h','standard',NULL,'recorded',`+usage+`,1,1,'v','t',NULL);`,
			func(q Queryer) (any, error) { return LastContextTokens(ctx, q, "tc-bot") })
		if err != nil {
			t.Fatal(err)
		}
		same(t, got, want)
	}
}

func TestTheHitRateIsNullWithoutInput(t *testing.T) {
	for want, totals := range map[string]Totals{"null": {}, "0.6": {Input: 100, CacheRead: 300, CacheCreation: 100}, "1.0": {CacheRead: 5}, "0.0": {Input: 5}} {
		same(t, totals.HitRate(), want)
	}
}

const timelineSeed = `UPDATE bots SET fast=1 WHERE id='oa';
INSERT INTO turns(id,conversation_id,origin,status,created_at,completed_at,start_error,cache_ttl_secs) VALUES
 ('t1','oa-conv','web','completed','2026-11-15T03:00:00.000Z','2026-11-15T03:00:01.500Z','boom',3600),
 ('t2','tc-conv','web','in_flight','2026-11-15T03:00:00.000Z',NULL,NULL,300),
 ('t3','tc-conv','web','completed','2026-11-15T03:00:01.000Z','2026-11-15T03:00:00.000Z',NULL,300);
INSERT INTO api_bot_sessions(id,bot_id,generation,checkpoint_json,created_at,updated_at,expires_at) VALUES('s1','oa',1,'{"messages":[1]}','t','t','t'),('s2','tc-bot',1,'{bad','t','t','t');
INSERT INTO api_bot_attempts(id,session_id,bot_id,turn_id,generation,ordinal,request_hash,requested_speed,actual_speed,state,usage_json,reserved_microusd,estimated_microusd,pricing_version,created_at,finished_at) VALUES
 ('a2','s1','oa','t1',1,2,'h','standard',NULL,'reserved',NULL,9,NULL,'v','c2',NULL),
 ('a1','s1','oa','t1',1,1,'h','fast','standard','recorded','{"input_tokens":1}',7,8,'v','c1','f1'),
 ('b1','s2','tc-bot','t2',1,1,'h','standard',NULL,'reserved',NULL,9,NULL,'v','c1',NULL);`

func TestTheTimelineRowsCarryEveryColumnInOrder(t *testing.T) {
	load := func(bot, turn string) string {
		t.Helper()
		got, err := read(t, timelineSeed, func(q Queryer) (any, error) {
			v, err := loadTurn(ctx, q, bot, turn)
			if v == nil {
				return nil, err
			}
			return *v, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return js(t, got)
	}
	want := `{"Attempts":[{"ActualSpeed":"standard","CreatedAt":"c1","EstimatedMicro":8,"FinishedAt":"f1","ID":"a1","Ordinal":1,"RequestedSpeed":"fast","ReservedMicro":7,"SessionID":"s1","State":"recorded","UsageRaw":"{\"input_tokens\":1}"},` +
		`{"ActualSpeed":null,"CreatedAt":"c2","EstimatedMicro":null,"FinishedAt":null,"ID":"a2","Ordinal":2,"RequestedSpeed":"standard","ReservedMicro":9,"SessionID":"s1","State":"reserved","UsageRaw":null}],` +
		`"BotFast":true,"BotID":"oa","CacheTTLSecs":3600,"Checkpoint":{"messages":[1]},"CompletedAt":"2026-11-15T03:00:01.500Z","CreatedAt":"2026-11-15T03:00:00.000Z","DurationMS":1500,"Model":"gpt-6-luna","StartError":"boom","Status":"completed","TurnID":"t1"}`
	if got := load("oa", "t1"); got != want {
		t.Fatalf("\n got: %s\nwant: %s", got, want)
	}
	want = `{"Attempts":[{"ActualSpeed":null,"CreatedAt":"c1","EstimatedMicro":null,"FinishedAt":null,"ID":"b1","Ordinal":1,"RequestedSpeed":"standard","ReservedMicro":9,"SessionID":"s2","State":"reserved","UsageRaw":null}],` +
		`"BotFast":false,"BotID":"tc-bot","CacheTTLSecs":300,"Checkpoint":null,"CompletedAt":null,"CreatedAt":"2026-11-15T03:00:00.000Z","DurationMS":null,"Model":"","StartError":null,"Status":"in_flight","TurnID":"t2"}`
	if got := load("tc-bot", "t2"); got != want {
		t.Fatalf("a NULL model decodes to the empty string and a broken checkpoint to none:\n got: %s\nwant: %s", got, want)
	}
	if got := load("tc-bot", "t3"); !strings.Contains(got, `"DurationMS":null`) || !strings.Contains(got, `"Attempts":[]`) {
		t.Fatalf("a turn that ends before it starts has no duration: %s", got)
	}
	for _, other := range []string{"t1", "nope"} {
		if got := load("tc-bot", other); got != "null" {
			t.Fatalf("%s is not this bot's turn: %s", other, got)
		}
	}
}

func TestTheOpenAIPriceTableReachesTheTimeline(t *testing.T) {
	p, ok := openAIPrice("gpt-6-luna")
	if want := []uint64{100_000, 125_000, 10_000, 500_000, 272_000}; !ok || !reflect.DeepEqual([]uint64{p.Input, p.CacheWrite, p.CacheRead, p.Output, p.LongContextOver}, want) {
		t.Fatalf("%v %+v", ok, p)
	}
	if _, ok := openAIPrice("claude-opus-5-5"); ok {
		t.Fatal("claude models are not in the OpenAI table")
	}
}
