package hookproc

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
)

func (e env) grokInFlight(delivered string) {
	e.t.Helper()
	e.turn("t1", "rk", "ck", "web", "跑一次測試")
	if delivered == "" {
		e.sql("UPDATE turns SET delivered_at=NULL WHERE id='t1'")
		return
	}
	e.sql("UPDATE turns SET delivered_at=? WHERE id='t1'", delivered)
}

func (e env) grokStop(mutate func(map[string]any), received string) hookrecv.HookBody {
	e.t.Helper()
	p := map[string]any{"hookEventName": "stop", "sessionId": "01a15c0b-4e13-7aa0-99bd-11db39c00879", "promptId": "p-grok", "reason": "end_turn", "stopHookActive": false, "lastAssistantMessage": "好"}
	if mutate != nil {
		mutate(p)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		e.t.Fatal(err)
	}
	b := body(e.t, "k", "grok", string(raw))
	if received != "" {
		b.ReceivedAt = &received
	}
	return b
}

func (e env) grokStopProcess(b hookrecv.HookBody) {
	e.t.Helper()
	if err := e.p.Process(ctx, b); err != nil {
		e.t.Fatal(err)
	}
}

func agoFixed(d time.Duration) string {
	return time.UnixMilli(1_790_000_000_000).Add(-d).UTC().Format(millisLayout)
}

func clearedGrok(t *testing.T, delivered string, mutate func(map[string]any), received string) bool {
	t.Helper()
	e := setup(t)
	e.grokInFlight(delivered)
	e.grokStopProcess(e.grokStop(mutate, received))
	return e.log.has("clear_limit k")
}

func TestAGrokTurnSentAfterTheHitAndAnsweredClearsIt(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.grokInFlight(e.ago(300 * time.Second))
	e.grokStopProcess(e.grokStop(nil, e.ago(time.Second)))
	if !e.log.has("clear_limit k") {
		t.Fatal("a turn sent after the hit that is answered clears it", e.log.all())
	}
}

func TestAGrokStopFiredBeforeTheNewTurnWasSentKeepsTheLimit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.grokInFlight(e.ago(300 * time.Second))
	e.grokStopProcess(e.grokStop(nil, e.ago(400*time.Second)))
	if e.log.has("clear_limit k") {
		t.Fatal("a Stop fired before the new turn was sent keeps the limit", e.log.all())
	}
}

func TestTheTurnsBeforeThisOneDoNotBlockIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ status, native string }{
		{"completed_fallback", ""},
		{"failed", ""},
		{"completed", ""},
		{"completed", "p-prev"},
	} {
		e := setup(t)
		e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at, completed_at, delivered_at) VALUES ('prev','ck','rk','web',?,'ok','前一句',?,?,?)", c.status, e.ago(500*time.Second), e.ago(505*time.Second), e.ago(505*time.Second))
		if c.native != "" {
			e.sql("UPDATE turns SET native_session_id='01a15c0b-4e13-7aa0-99bd-11db39c00879', native_turn_id=? WHERE id='prev'", c.native)
		}
		e.grokInFlight(e.ago(300 * time.Second))
		e.grokStopProcess(e.grokStop(nil, e.ago(time.Second)))
		if !e.log.has("clear_limit k") {
			t.Fatal(c.status, c.native, e.log.all())
		}
	}
}

func TestTheFallbackClosedTurnItselfNeverClears(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.grokInFlight(e.ago(300 * time.Second))
	e.sql("UPDATE turns SET status='completed_fallback', completed_at=?", e.ago(10*time.Second))
	e.grokStopProcess(e.grokStop(nil, e.ago(time.Second)))
	if e.log.has("clear_limit k") {
		t.Fatal("a fallback-closed turn with no in-flight turn never clears", e.log.all())
	}
}

func TestWithoutUsableTimesOrADeliveredInFlightTurnNothingClears(t *testing.T) {
	t.Parallel()
	if clearedGrok(t, "", nil, agoFixed(time.Second)) {
		t.Fatal("the turn has no delivered_at")
	}
	if clearedGrok(t, agoFixed(300*time.Second), nil, "") {
		t.Fatal("no received_at")
	}
	if clearedGrok(t, agoFixed(300*time.Second), nil, "not-a-time") {
		t.Fatal("an unparseable received_at")
	}
	if clearedGrok(t, agoFixed(300*time.Second), nil, agoFixed(-time.Hour)) {
		t.Fatal("a received_at later than now is not trusted")
	}
	for _, sql := range []string{"UPDATE turns SET status='completed'", "UPDATE turns SET delivery='unknown'", "UPDATE turns SET origin='external'"} {
		e := setup(t)
		e.grokInFlight(e.ago(300 * time.Second))
		e.sql(sql)
		e.grokStopProcess(e.grokStop(nil, e.ago(time.Second)))
		if e.log.has("clear_limit k") {
			t.Fatal(sql, e.log.all())
		}
	}
}

func TestAnEmptyOrFailureGrokReplyNeverClears(t *testing.T) {
	t.Parallel()
	for _, reply := range []string{
		"   ",
		"You hit your weekly limit.",
		"Turn failed: Request failed (402): Grok Build usage balance exhausted",
		"API error (status 402 Payment Required): Grok Build usage balance exhausted",
		"sorry\nYou've hit your usage limit",
	} {
		if clearedGrok(t, agoFixed(300*time.Second), func(p map[string]any) { p["lastAssistantMessage"] = reply }, agoFixed(time.Second)) {
			t.Fatal(reply)
		}
	}
}

func TestOnlyAnEndTurnStopCounts(t *testing.T) {
	t.Parallel()
	if clearedGrok(t, agoFixed(300*time.Second), func(p map[string]any) { p["reason"] = "shutdown" }, agoFixed(time.Second)) {
		t.Fatal("a shutdown Stop is not a success")
	}
	if clearedGrok(t, agoFixed(300*time.Second), func(p map[string]any) { p["stopHookActive"] = true }, agoFixed(time.Second)) {
		t.Fatal("a Stop re-fired by the stop hook is not a success")
	}
}

func TestAStopFromAnotherRunOrProviderKeepsTheLimit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.grokInFlight(e.ago(300 * time.Second))
	b := e.grokStop(nil, e.ago(time.Second))
	b.RunID = ptr("some-other-run")
	e.grokStopProcess(b)
	if e.log.has("clear_limit k") {
		t.Fatal("the run fence does not let it through", e.log.all())
	}
	e = setup(t)
	e.grokInFlight(e.ago(300 * time.Second))
	bp := body(t, "k", "claude", `{"hook_event_name":"Stop","sessionId":"x","lastAssistantMessage":"好","reason":"end_turn"}`)
	at := e.ago(time.Second)
	bp.ReceivedAt = &at
	e.grokStopProcess(bp)
	if e.log.has("clear_limit k") {
		t.Fatal("another provider's Stop never clears a grok limit", e.log.all())
	}
}

func TestALateStopOfAPreviousRunsSessionKeepsTheLimit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE runs SET state='stopped', native_session_id=? WHERE id='rk'", "01a15c0b-4e13-7aa0-99bd-11db39c00879")
	e.sql(`INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at, native_session_id)
VALUES ('rk2','k','running','working','ws-1','pane-2','agent','test',?,'the-current-session')`, e.ago(301*time.Second))
	e.sql("UPDATE turns SET status='completed' WHERE conversation_id='ck'")
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at, delivered_at)
VALUES ('t2','ck','rk2','web','in_flight','ok','x',?,?)`, e.ago(301*time.Second), e.ago(300*time.Second))
	e.grokStopProcess(e.grokStop(nil, e.ago(time.Second)))
	if e.log.has("clear_limit k") {
		t.Fatal("a late Stop of a previous run's session is fenced", e.log.all())
	}
}

func TestARemoteHostKeepsTheGrokLimit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE projects SET host='remote1' WHERE id=(SELECT project_id FROM bots WHERE id='k')")
	e.grokInFlight(e.ago(300 * time.Second))
	e.grokStopProcess(e.grokStop(nil, e.ago(time.Second)))
	if e.log.has("clear_limit k") {
		t.Fatal("the clock on a remote host cannot be verified", e.log.all())
	}
}
