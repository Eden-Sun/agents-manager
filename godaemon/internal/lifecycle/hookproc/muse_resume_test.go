package hookproc

import (
	"testing"
)

func museStart(session string) map[string]any {
	return map[string]any{"cwd": "/work/muse-ws", "hook_event_name": "SessionStart", "model": "muse-spark-1.3", "model_provider": "meta", "permission_mode": "default", "session_id": session, "source": "startup", "transcript_path": nil}
}

func TestAResumedMuseSessionIsVerifiedOrReportedAsAMismatch(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ reported, outcome string }{
		{museSessionID, "verified"},
		{"01a265dc-0000-7000-8000-00000000f7e5", "mismatch"},
	} {
		e := setup(t)
		e.museSetup()
		e.sql("UPDATE runs SET resume_session_id=?, native_session_id=NULL WHERE id='rc'", museSessionID)
		e.museEvent(museStart(c.reported), e.real(0))
		if got := e.one("SELECT COALESCE(resume_outcome,'-') FROM runs WHERE id='rc'"); got != c.outcome {
			t.Fatalf("reported %s: resume_outcome = %s, want %s", c.reported, got, c.outcome)
		}
		if got := e.one("SELECT COALESCE(resume_session_id,'-') FROM runs WHERE id='rc'"); got != "-" {
			t.Fatalf("reported %s: resume_session_id = %s, want it cleared", c.reported, got)
		}
	}
}
