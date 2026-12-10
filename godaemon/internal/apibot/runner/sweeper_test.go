package runner

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type sweepEnv struct {
	mu      sync.Mutex
	live    bool
	removed []string
}

func (e *sweepEnv) ShuttingDown() bool                     { return false }
func (e *sweepEnv) HasLiveTurn(string) bool                { return e.live }
func (e *sweepEnv) TurnTimeoutSecs(context.Context) uint64 { return 1800 }
func (e *sweepEnv) StartupGateReady() bool                 { return true }
func (e *sweepEnv) ExplicitRetireQuarantined(string) bool  { return false }
func (e *sweepEnv) RemoveSessionCursor(bot, session string) {
	e.mu.Lock()
	e.removed = append(e.removed, bot+"/"+session)
	e.mu.Unlock()
}

const attemptHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type sweepFixture struct {
	*adapterFixture
	env *sweepEnv
	sw  *Sweeper
}

func newSweepFixture(t *testing.T) *sweepFixture {
	t.Helper()
	f := &adapterFixture{t: t}
	f.store, _ = testdb.ShadowStore(t, baseSeed)
	env := &sweepEnv{}
	return &sweepFixture{adapterFixture: f, env: env, sw: &Sweeper{Store: f.store, Env: env, Clock: newClock()}}
}

func (f *sweepFixture) session(checkpoint string, revision int64, owner, updatedAt string) {
	f.exec("INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at) VALUES('s','b','r',?,1,?,?,?,?,?)",
		owner, revision, checkpoint, db.Now(), updatedAt, db.IsoIn(3600))
}

func (f *sweepFixture) attempt(id string, ordinal int, turn, state string, reserved int64, createdAt string, finishedAt any) {
	f.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at,finished_at) VALUES(?,'s','b','r',?,1,?,?,'standard',?,?,'v1',?,?)",
		id, turn, ordinal, attemptHash, state, reserved, createdAt, finishedAt)
}

func (f *sweepFixture) checkpoint() (int64, map[string]any, string) {
	f.t.Helper()
	rows := f.query("SELECT checkpoint_json, revision FROM api_bot_sessions WHERE id='s'")
	raw := rows[0]["checkpoint_json"].(string)
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	return rows[0]["revision"].(int64), v.(map[string]any), raw
}

func (f *sweepFixture) stuck() *StuckInfo { return f.sw.DetectStuck(context.Background(), "b") }

const pendingCheckpoint = `{"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}],"responses":[],"api_pending":true,"tool_pending":null,"completed_tool_ids":[]}`

func TestSweeperClearsAPIPendingAndSynthesizesToolResultWhenOwnerTurnFails(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	f.exec("UPDATE turns SET status='failed' WHERE id='t'")
	f.exec("UPDATE runs SET state='exited' WHERE id='r'")
	cp := `{"messages":[{"role":"user","content":[{"type":"text","text":"do something"}]},{"role":"assistant","content":[{"type":"text","text":"using tool"},{"type":"tool_use","id":"t1","name":"bash","input":{"command":"echo hi"}}]}],"responses":[],"api_pending":true,"tool_pending":"t1","completed_tool_ids":[]}`
	f.session(cp, 1, "t", db.Now())
	f.attempt("att-1", 0, "t", "reserved", 500, db.Now(), nil)
	if s := f.stuck(); s == nil || s.Reason != "checkpoint_pending_after_owner_exit" || s.Message != "回合結束但仍有未結算標記" {
		t.Fatalf("stuck %v", s)
	}
	report, err := f.sw.SweepOnce(context.Background())
	if err != nil || report.AbandonedCheckpoints != 1 {
		t.Fatalf("%v %v", report, err)
	}
	if f.one("SELECT state FROM api_bot_attempts WHERE id='att-1'") != "unknown" {
		t.Fatal("attempt must close as unknown")
	}
	rev, val, _ := f.checkpoint()
	if rev != 2 || val["api_pending"] != false || val["tool_pending"] != nil {
		t.Fatalf("checkpoint %d %v", rev, val)
	}
	if ids := val["completed_tool_ids"].([]any); len(ids) != 1 || ids[0] != "t1" {
		t.Fatalf("completed %v", ids)
	}
	msgs := val["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("messages %d", len(msgs))
	}
	last := msgs[2].(map[string]any)
	block := last["content"].([]any)[0].(map[string]any)
	if last["role"] != "user" || block["type"] != "tool_result" || block["tool_use_id"] != "t1" || block["content"] != "not executed: turn ended" || block["is_error"] != true {
		t.Fatalf("synthesized %v", last)
	}
	if f.stuck() != nil {
		t.Fatal("no longer stuck")
	}
}

func TestSweeperSettlesReservedAttemptExceedingHardDeadline(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	f.session(pendingCheckpoint, 1, "t", db.IsoIn(-400))
	f.attempt("att-reserved-timeout", 0, "t", "reserved", 300, db.IsoIn(-2500), nil)
	if s := f.stuck(); s == nil || s.Reason != "reserved_attempt_timeout" || s.Message != "請求預留逾時未有結果" {
		t.Fatalf("stuck %v", s)
	}
	report, err := f.sw.SweepOnce(context.Background())
	if err != nil || report.ReservedTimeouts != 1 {
		t.Fatalf("%v %v", report, err)
	}
	rows := f.query("SELECT state, finished_at FROM api_bot_attempts WHERE id='att-reserved-timeout'")
	if rows[0]["state"] != "unknown" || rows[0]["finished_at"] == nil {
		t.Fatalf("attempt %v", rows)
	}
	if _, val, _ := f.checkpoint(); val["api_pending"] != false {
		t.Fatal("api_pending must clear")
	}
}

func TestSweeperClearsAPIPendingForStaleUnknownAttempt(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	f.session(pendingCheckpoint, 1, "t", db.IsoIn(-400))
	f.attempt("att-stale-unk", 0, "t", "unknown", 400, db.IsoIn(-400), db.IsoIn(-400))
	if s := f.stuck(); s == nil || s.Reason != "unknown_attempt_stuck" || s.Message != "未知結果請求卡住未結清" {
		t.Fatalf("stuck %v", s)
	}
	report, err := f.sw.SweepOnce(context.Background())
	if err != nil || report.StaleUnknowns != 1 {
		t.Fatalf("%v %v", report, err)
	}
	if f.one("SELECT state FROM api_bot_attempts WHERE id='att-stale-unk'") != "unknown" {
		t.Fatal("attempt stays unknown")
	}
	if _, val, _ := f.checkpoint(); val["api_pending"] != false {
		t.Fatal("api_pending must clear")
	}
	if f.stuck() != nil {
		t.Fatal("no longer stuck")
	}
}

func TestSweeperNeverTouchesASessionWithATurnInFlightBecauseOfAnOldUnknownAttempt(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	f.env.live = true
	f.exec("UPDATE turns SET status='failed' WHERE id='t'")
	f.exec("UPDATE turns SET status='in_flight' WHERE id='t2'")
	updated := db.Now()
	f.session(pendingCheckpoint, 812, "t2", updated)
	old := db.IsoIn(-20 * 3600)
	f.attempt("att-old-unknown", 55, "t", "unknown", 400, old, old)
	f.attempt("att-live", 144, "t2", "reserved", 500, db.Now(), nil)
	report, err := f.sw.SweepOnce(context.Background())
	if err != nil || report != (SweepReport{}) {
		t.Fatalf("%v %v", report, err)
	}
	rows := f.query("SELECT revision, updated_at, checkpoint_json FROM api_bot_sessions WHERE id='s'")
	if rows[0]["revision"] != int64(812) || rows[0]["updated_at"] != updated || rows[0]["checkpoint_json"] != pendingCheckpoint {
		t.Fatalf("checkpoint moved: %v", rows)
	}
	if f.one("SELECT state FROM api_bot_attempts WHERE id='att-live'") != "reserved" {
		t.Fatal("live attempt must stay reserved")
	}
	if f.stuck() != nil {
		t.Fatal("a turn in flight is not stuck")
	}
}

func TestAnOldUnknownAttemptDoesNotRewriteACheckpointWhenANewerAttemptExists(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	f.session(pendingCheckpoint, 7, "t", db.IsoIn(-900))
	f.attempt("att-a", 1, "t", "unknown", 400, db.IsoIn(-3000), db.IsoIn(-3000))
	f.attempt("att-b", 2, "t", "recorded", 400, db.IsoIn(-2000), db.IsoIn(-2000))
	report, err := f.sw.SweepOnce(context.Background())
	if err != nil || report.StaleUnknowns != 0 {
		t.Fatalf("%v %v", report, err)
	}
	rev, val, _ := f.checkpoint()
	if rev != 7 || val["api_pending"] != true {
		t.Fatalf("%d %v", rev, val["api_pending"])
	}
}

func TestSweeperSettlesEveryUnreturnedFunctionCallOfAStuckOpenAISession(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	f.exec("UPDATE bots SET kind='openai-api', model='gpt-6-luna' WHERE id='b'")
	f.exec("UPDATE turns SET status='failed' WHERE id='t'")
	f.exec("UPDATE runs SET state='exited' WHERE id='r'")
	call := func(id, callID string) map[string]any {
		return map[string]any{"type": "function_call", "id": id, "call_id": callID, "name": "bash", "arguments": `{"command":"true"}`, "status": "completed"}
	}
	items := []any{map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}, "encrypted_content": "ENC"}, call("fc_1", "call_1"), call("fc_2", "call_2"), call("fc_3", "call_3")}
	messages := []any{map[string]any{"role": "user", "content": "do three things"}}
	for _, item := range items {
		messages = append(messages, map[string]any{"role": "item", "content": item})
	}
	messages = append(messages, map[string]any{"role": "tool_results", "content": map[string]any{"results": []any{map[string]any{"call_id": "call_1", "output": "ok", "is_error": false}}}})
	cp, err := serdejson.MarshalSortedString(map[string]any{
		"v": 2, "provider": "openai", "messages": messages,
		"responses":    []any{map[string]any{"id": "resp_1", "model": "gpt-6-luna", "content": items, "stop_reason": "completed", "usage": nil}},
		"api_pending":  false,
		"tool_pending": "call_2", "completed_tool_ids": []any{"call_1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.session(cp, 1, "t", db.Now())
	if f.stuck() == nil {
		t.Fatal("must be stuck")
	}
	report, err := f.sw.SweepOnce(context.Background())
	if err != nil || report.AbandonedCheckpoints != 1 {
		t.Fatalf("%v %v", report, err)
	}
	_, val, raw := f.checkpoint()
	if val["provider"] != "openai" || val["api_pending"] != false || val["tool_pending"] != nil {
		t.Fatalf("checkpoint %v", val)
	}
	after := val["messages"].([]any)
	if len(after) != len(messages) {
		t.Fatalf("messages %d want %d", len(after), len(messages))
	}
	results := after[len(after)-1].(map[string]any)["content"].(map[string]any)["results"].([]any)
	if len(results) != 3 {
		t.Fatalf("results %v", results)
	}
	for i, id := range []string{"call_1", "call_2", "call_3"} {
		r := results[i].(map[string]any)
		if r["call_id"] != id {
			t.Fatalf("result %d %v", i, r)
		}
		if i > 0 && (r["output"] != "not executed: turn ended" || r["is_error"] != true) {
			t.Fatalf("result %d %v", i, r)
		}
	}
	if strings.Contains(raw, "tool_use_id") {
		t.Fatal("no Claude-shaped block may appear")
	}
	done := map[string]bool{}
	for _, id := range val["completed_tool_ids"].([]any) {
		done[id.(string)] = true
	}
	if !done["call_1"] || !done["call_2"] || !done["call_3"] {
		t.Fatalf("completed %v", done)
	}
	if f.stuck() != nil {
		t.Fatal("no longer stuck")
	}
}

func TestSweeperRemovesTheCursorAfterAbandonedSessionCommit(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	f.exec("UPDATE turns SET status='failed' WHERE id='t'")
	f.session(pendingCheckpoint, 1, "t", db.Now())
	if _, err := f.sw.SweepOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.env.removed) != 1 || f.env.removed[0] != "b/s" {
		t.Fatalf("removed %v", f.env.removed)
	}
}
