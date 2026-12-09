package hookproc

import (
	"strings"
	"testing"
)

func TestAPermanentFailureIsRecordedButNeverAutoContinued(t *testing.T) {
	t.Parallel()
	for _, errKind := range []string{"account_on_hold", "billing_error", "invalid_request", "model_not_found"} {
		e := setup(t)
		e.turn("t1", "rc", "cc", "web", "x")
		e.send("c", "claude", `{"hook_event_name":"StopFailure","prompt_id":"p1","error":"`+errKind+`","last_assistant_message":"API Error: 403 account on hold"}`)
		if e.status("t1") != "failed" || e.log.has("api_failure rc") || e.count("limit c") != 0 {
			t.Fatal(errKind, e.status("t1"), e.log.all())
		}
		note := e.one("SELECT COALESCE((SELECT content FROM messages WHERE conversation_id='cc' AND role='system' ORDER BY rowid DESC LIMIT 1),'')")
		if !strings.Contains(note, "不會自動重試的錯誤") || !strings.Contains(note, "API Error: 403 account on hold") {
			t.Fatal(errKind, note)
		}
	}
}

func TestOnlyAnExhaustedQuotaMarksTheClaudeAccountAsLimitHit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	e.send("c", "claude", `{"hook_event_name":"StopFailure","prompt_id":"p1","error":"rate_limit","last_assistant_message":"API Error: 429 Too Many Requests"}`)
	if e.status("t1") != "failed" || e.count("limit c") != 0 {
		t.Fatal("a transient 429 is not a limit hit", e.log.all())
	}
	e.turn("t2", "rc", "cc", "web", "y")
	e.send("c", "claude", `{"hook_event_name":"StopFailure","prompt_id":"p2","error":"rate_limit","last_assistant_message":"You've hit your usage limit · resets 5pm"}`)
	if e.status("t2") != "failed" || e.count("limit c") != 1 {
		t.Fatal("an exhausted quota marks the limit", e.log.all())
	}
}
