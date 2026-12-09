package hookproc

import (
	"testing"
)

func TestAHookFromAnotherProviderCannotClaimThisBotsSession(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE runs SET resume_session_id='native-expected' WHERE id='rc'")
	e.send("c", "codex", `{"type":"agent-turn-complete","thread-id":"01a0b8c6-e80a-7360-87e7-405fd448490f","turn-id":"t1","last-assistant-message":"done"}`)
	if got := e.one("SELECT COALESCE(resume_session_id,'-') FROM runs WHERE id='rc'"); got != "native-expected" {
		t.Fatal("the marker was consumed by another provider", got, e.log.all())
	}
	if got := e.one("SELECT COALESCE(native_session_id,'NULL') || '|' || COALESCE(resume_outcome,'NULL') FROM runs WHERE id='rc'"); got != "NULL|NULL" {
		t.Fatal(got)
	}
}
