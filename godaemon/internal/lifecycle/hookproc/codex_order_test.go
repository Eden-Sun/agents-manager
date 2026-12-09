package hookproc

import (
	"testing"
	"time"
)

func codexOrderSetup(t *testing.T, session, native string) env {
	t.Helper()
	e := setup(t)
	e.turn("t1", "rx", "cx", "web", "hello codex")
	e.sql("UPDATE turns SET native_session_id=?, native_turn_id=NULL WHERE id='t1'", session)
	e.sql("UPDATE runs SET native_session_id=? WHERE id='rx'", session)
	return e
}

func (e env) codexTurns() string {
	return e.one("SELECT COUNT(*) FROM turns WHERE conversation_id='cx'")
}

func TestCodexLegacyNotifyThenStopCompletesTheTurnOnce(t *testing.T) {
	t.Parallel()
	const session, native = "sess-codex-ord1", "turn-native-001"
	e := codexOrderSetup(t, session, native)
	e.sendAt("x", "codex", `{"type":"agent-turn-complete","thread-id":"`+session+`","turn-id":"`+native+`","input-messages":["hello codex"],"last-assistant-message":"Legacy assistant reply"}`, e.ago(-time.Second))
	if e.status("t1") != "completed" || e.one("SELECT COALESCE(native_session_id,'') FROM turns WHERE id='t1'") != session || e.one("SELECT COALESCE(native_turn_id,'') FROM turns WHERE id='t1'") != native {
		t.Fatal("the legacy notify completes the turn with its native ids", e.status("t1"))
	}
	if e.codexTurns() != "1" || e.replies("t1") != "Legacy assistant reply" {
		t.Fatal("no extra external turn, exactly one reply", e.codexTurns(), e.replies("t1"))
	}
	e.sendAt("x", "codex", `{"hook_event_name":"Stop","session_id":"`+session+`","turn_id":"`+native+`","last_assistant_message":"Duplicate stop reply","stop_hook_active":false}`, e.ago(-2*time.Second))
	if e.status("t1") != "completed" || e.codexTurns() != "1" || e.replies("t1") != "Legacy assistant reply" {
		t.Fatal("a duplicate completion does not overwrite the reply", e.status("t1"), e.codexTurns(), e.replies("t1"))
	}
}

func TestCodexStopThenLegacyNotifyCompletesTheTurnOnce(t *testing.T) {
	t.Parallel()
	const session, native = "sess-codex-ord2", "turn-native-002"
	e := codexOrderSetup(t, session, native)
	e.sendAt("x", "codex", `{"hook_event_name":"Stop","session_id":"`+session+`","turn_id":"`+native+`","last_assistant_message":"{\"title\":\"A normal JSON reply\"}","stop_hook_active":false}`, e.ago(-time.Second))
	if e.status("t1") != "completed" || e.one("SELECT COALESCE(native_session_id,'') FROM turns WHERE id='t1'") != session || e.one("SELECT COALESCE(native_turn_id,'') FROM turns WHERE id='t1'") != native {
		t.Fatal("the Stop completes the turn with its native ids", e.status("t1"))
	}
	if e.codexTurns() != "1" || e.replies("t1") != `{"title":"A normal JSON reply"}` {
		t.Fatal("no extra external turn, the Stop's reply is kept", e.codexTurns(), e.replies("t1"))
	}
	e.sendAt("x", "codex", `{"type":"agent-turn-complete","thread-id":"`+session+`","turn-id":"`+native+`","input-messages":["hello codex"],"last-assistant-message":"Late legacy reply"}`, e.ago(-2*time.Second))
	if e.status("t1") != "completed" || e.codexTurns() != "1" || e.replies("t1") != `{"title":"A normal JSON reply"}` {
		t.Fatal("a late legacy notify does not overwrite the Stop's reply", e.status("t1"), e.replies("t1"))
	}
}
