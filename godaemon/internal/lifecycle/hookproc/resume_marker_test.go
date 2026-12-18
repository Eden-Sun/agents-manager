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

func TestAResumeKeepsTheCacheEstimateUntilTheFirstRealUsage(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.send("c", "claude", `{"hook_event_name":"SessionStart","session_id":"s1","source":"resume","seconds_since_last_response":11001,"context_tokens":82060,"prompt_cache_likely_expired":true,"estimated_cache_write_usd":0.6565}`)
	if got := e.one("SELECT COALESCE(json_extract(status_json,'$._agm_resume_cache.estimated_cache_write_usd'),'-') FROM runs WHERE id='rc'"); got != "0.6565" {
		t.Fatal("the estimate is stored on the run:", got, e.log.all())
	}
	e.send("c", "claude", `{"hook_event_name":"StatusLine","session_id":"s1","status_line":"x","context_window":{"current_usage":null,"total_input_tokens":0}}`)
	if got := e.one("SELECT COALESCE(json_extract(status_json,'$._agm_resume_cache.likely_expired'),'-') FROM runs WHERE id='rc'"); got != "1" {
		t.Fatal("an empty redraw keeps the estimate:", got)
	}
	e.send("c", "claude", `{"hook_event_name":"StatusLine","session_id":"s1","status_line":"y","context_window":{"current_usage":{"input_tokens":3,"cache_read_input_tokens":82000}}}`)
	if got := e.one("SELECT COALESCE(json_extract(status_json,'$._agm_resume_cache'),'-') FROM runs WHERE id='rc'"); got != "-" {
		t.Fatal("real usage drops the estimate:", got)
	}
}
