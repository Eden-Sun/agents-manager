package hookproc

import (
	"testing"
)

func resumeStart(session string) string {
	if session == "" {
		return `{"hook_event_name":"SessionStart","source":"resume"}`
	}
	return `{"hook_event_name":"SessionStart","session_id":"` + session + `","source":"resume"}`
}

func TestAReportedSessionIDConsumesTheMarker(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE runs SET resume_session_id='want' WHERE id='rc'")
	e.send("c", "claude", resumeStart("want"))
	if e.one("SELECT COALESCE(resume_session_id,'-') FROM runs WHERE id='rc'") != "-" {
		t.Fatal("the reported session consumes the marker", e.log.all())
	}
	e.send("c", "claude", resumeStart("other"))
	if e.one("SELECT COALESCE(resume_session_id,'-') FROM runs WHERE id='rc'") != "-" {
		t.Fatal("a second report finds no marker to consume")
	}
}

func TestAHookWithoutASessionIDLeavesTheRequestPending(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE runs SET resume_session_id='want' WHERE id='rc'")
	e.send("c", "claude", resumeStart(""))
	if e.one("SELECT COALESCE(resume_session_id,'-') FROM runs WHERE id='rc'") != "want" {
		t.Fatal("a hook without a session id leaves the request pending", e.log.all())
	}
}

func TestTheVerdictAndTheReportedSessionAreWrittenTogether(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE runs SET resume_session_id='want' WHERE id='rc'")
	e.send("c", "claude", resumeStart("want"))
	if got := e.one("SELECT COALESCE(resume_outcome,'-') || '|' || COALESCE(native_session_id,'-') FROM runs WHERE id='rc'"); got != "verified|want" {
		t.Fatal(got)
	}
}
