package hookproc

import (
	"testing"
)

func (e env) handoffFootprint() string {
	return e.one("SELECT (SELECT COUNT(*) FROM turns) || '|' || (SELECT COUNT(*) FROM messages) || '|' || (SELECT state || '/' || agent_status FROM runs WHERE id='rc')")
}

func TestAnUnreadableHandoffLookupRecoversToIgnoringAHandedOffProject(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	e.sql("UPDATE projects SET handed_off_to='agm-host'")
	before := e.handoffFootprint()
	e.sql("ALTER TABLE projects RENAME COLUMN handed_off_to TO gone")
	if err := e.p.Process(ctx, body(t, "c", "claude", `{"hook_event_name":"Stop","prompt_id":"p1","last_assistant_message":"做完了"}`)); err == nil {
		t.Fatal("an unreadable handoff lookup fails the hook so the inbox retries")
	}
	if e.handoffFootprint() != before {
		t.Fatal("a failed lookup has no hook side effects", e.handoffFootprint(), before)
	}
	e.sql("ALTER TABLE projects RENAME COLUMN gone TO handed_off_to")
	e.send("c", "claude", `{"hook_event_name":"Stop","prompt_id":"p1","last_assistant_message":"做完了"}`)
	if e.handoffFootprint() != before || e.status("t1") != "in_flight" {
		t.Fatal("after recovery the handed-off project is still not processed", e.status("t1"))
	}
}

func TestAnOwnedProjectHookIsStillProcessed(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	before := e.handoffFootprint()
	e.send("c", "claude", `{"hook_event_name":"Stop","prompt_id":"p1","last_assistant_message":"做完了"}`)
	if e.handoffFootprint() == before {
		t.Fatal("an owned project's Stop is processed", e.log.all())
	}
}
