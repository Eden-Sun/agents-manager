package hookproc

import "testing"

func TestAStatusLineWritesTheSessionOnlyWhileTheRunHasNone(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql(`CREATE TRIGGER session_written AFTER UPDATE OF native_session_id ON runs BEGIN UPDATE runs SET update_notice = COALESCE(update_notice,'') || 'w' WHERE id = NEW.id; END`)
	line := `{"hook_event_name":"StatusLine","status_line":" 5h:80% ","session_id":"s9","model":{"id":"m"}}`
	e.send("c", "claude", line)
	if got := e.one("SELECT native_session_id || '|' || COALESCE(update_notice,'') FROM runs WHERE id='rc'"); got != "s9|w" {
		t.Fatalf("the first status line stores the session with one write: %q", got)
	}
	e.send("c", "claude", line)
	e.send("c", "claude", `{"hook_event_name":"StatusLine","status_line":" 5h:81% ","session_id":"other","model":{"id":"m"}}`)
	if got := e.one("SELECT native_session_id || '|' || COALESCE(update_notice,'') FROM runs WHERE id='rc'"); got != "s9|w" {
		t.Fatalf("later status lines must neither replace the session nor write it again: %q", got)
	}
}
