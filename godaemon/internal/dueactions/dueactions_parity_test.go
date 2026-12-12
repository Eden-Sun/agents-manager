package dueactions

import (
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const dueFixture = `
INSERT INTO projects(id,path,label,host,created_at) VALUES ('p','/fixture','fixture','test-host','1999-01-01');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','fixture','claude','fixture','1999-01-01');
INSERT INTO conversations(id,bot_id,created_at) VALUES ('c','b','1999-01-01');
INSERT INTO supervisors(id,bot_id,project_id,created_at,updated_at) VALUES ('AGM','b','p','1999-01-01','1999-01-01');`

func assignmentFixture(id, status, next, resume, attempts string) string {
	return "INSERT INTO supervisor_assignments(id,supervisor_id,target_bot_id,client_request_id,text,status,attempts,next_attempt_at,resume_at,error,created_at,updated_at) VALUES ('" + id + "','AGM','b','request-" + id + "','fixture','" + status + "'," + attempts + "," + next + "," + resume + ",'boom','1999-01-01','1999-01-01');"
}

func dueSnapshot(t *testing.T, s *db.CoreStore) snapshotJSON {
	t.Helper()
	raw, err := Snapshot(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	var out snapshotJSON
	if err := json.Unmarshal(raw, &out); err != nil || out.ByKind == nil || out.Items == nil {
		t.Fatalf("invalid snapshot %s: %v", raw, err)
	}
	return out
}

func duePending(t *testing.T, s *db.CoreStore) []DueAction {
	t.Helper()
	rows, err := Pending(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestEveryDurableDeadlineIsListedInDeadlineOrder(t *testing.T) {
	s, _ := testdb.ShadowStore(t, dueFixture+
		assignmentFixture("retry", "delivered", "'2030-01-01T10:00:00Z'", "NULL", "1")+
		assignmentFixture("resume", "quota_blocked", "NULL", "'2030-01-01T09:00:00Z'", "0")+`
 INSERT INTO turns(id,conversation_id,origin,status,delivery,prompt_text,next_flush_at,flush_retries,created_at) VALUES ('queued','c','web','queued','pending','x','2030-01-01T08:00:00Z',4,'1999-01-01');
 INSERT INTO supervisor_inbox(id,supervisor_id,event_key,kind,payload_json,state,notify_next_at,created_at,updated_at) VALUES ('inbox','AGM','event','test','{}','pending','2030-01-01T11:00:00Z','1999-01-01','1999-01-01');
 UPDATE supervisors SET watchdog_next_at='2030-01-01T12:00:00Z' WHERE id='AGM';
 INSERT INTO remote_bot_dir_purges(bot_id,host,attempts,next_attempt_at,updated_at) VALUES ('b','test-host',1,'2030-01-01T13:00:00Z','1999-01-01');
 INSERT INTO intents(id,kind,subject_id,host,payload_json,status,attempts,created_at,updated_at,expires_at) VALUES ('intent','test','b','test-host','{}','running',0,'1999-01-01','1999-01-01','2030-01-01T14:00:00Z');
 INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at,next_attempt_at) VALUES ('hook','b','claude','http','{}','1999-01-01','2030-01-01T15:00:00Z');`)
	rows := duePending(t, s)
	want := []string{"queue_retry/queued", "quota_resume/resume", "assignment_retry/retry", "responder_notify/inbox", "supervisor_watchdog/AGM", "remote_bot_dir_purge/b@test-host", "intent/intent", "hook_event/hook"}
	got := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.DueAt == nil {
			t.Fatalf("%s has no deadline", row.EntityID)
		}
		got = append(got, row.Kind+"/"+row.EntityID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("deadline order = %v, want %v", got, want)
	}
}

func TestClosedWorkIsNotPending(t *testing.T) {
	s, _ := testdb.ShadowStore(t, dueFixture+assignmentFixture("done", "completed", "'2030-01-01T10:00:00Z'", "NULL", "2"))
	if rows := duePending(t, s); len(rows) != 0 {
		t.Fatalf("closed work was listed: %+v", rows)
	}
}

func TestDueSummarySeparatesWaitingFromOverdueFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := testdb.ShadowStore(t, dueFixture+
			assignmentFixture("fine", "delivered", "'2099-01-01T00:00:00Z'", "NULL", "0")+
			assignmentFixture("stuck", "delivered", "'1999-01-01T00:00:00Z'", "NULL", "5"))
		out := dueSnapshot(t, s)
		if out.Pending != 2 || out.Overdue != 1 || out.Failing != 1 || out.ByKind["assignment_retry"] != (Counts{Pending: 2, Overdue: 1, Failing: 1}) || out.Soonest == nil || out.Soonest.EntityID != "stuck" || out.ItemsTruncated {
			t.Fatalf("summary = %+v", out)
		}
		if len(out.Items) != 1 || out.Items[0].EntityID != "stuck" || out.Items[0].LastError == nil || *out.Items[0].LastError != "boom" || !out.Items[0].Overdue {
			t.Fatalf("failure sample = %+v", out.Items)
		}
	})
}

func TestAnIdleDaemonReportsAnEmptyDueSummary(t *testing.T) {
	s, _ := testdb.ShadowStore(t, "")
	out := dueSnapshot(t, s)
	if out.Pending != 0 || out.Overdue != 0 || out.Failing != 0 || out.Soonest != nil || len(out.Items) != 0 || out.ItemsTruncated {
		t.Fatalf("idle summary = %+v", out)
	}
}

func TestDueCountsStayExactPastBothListingCaps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := testdb.ShadowStore(t, dueFixture+`
   WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<67)
   INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at,attempts,next_attempt_at)
   SELECT printf('h%04d',i),'b','claude','http','{}','1999-01-01',3,'1999-01-01T00:00:00Z' FROM n;`)
		out := dueSnapshot(t, s)
		if out.Pending != 67 || out.Overdue != 67 || out.Failing != 67 || out.ByKind["hook_event"] != (Counts{Pending: 67, Overdue: 67, Failing: 67}) || len(out.Items) != 20 || !out.ItemsTruncated {
			t.Fatalf("summary = %+v", out)
		}
		if rows := duePending(t, s); len(rows) != 50 {
			t.Fatalf("pending list length = %d, want 50", len(rows))
		}
	})
}

func TestHundredsOfUndatedRowsCannotHideTheSoonestDeadline(t *testing.T) {
	s, _ := testdb.ShadowStore(t, dueFixture+`
  WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<205)
  INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at)
  SELECT printf('n%04d',i),'b','claude','http','{}','1999-01-01' FROM n;
  INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at,next_attempt_at)
  VALUES ('dated','b','claude','http','{}','1999-01-01','2030-01-01T00:00:00Z');`)
	first, err := Soonest(t.Context(), s)
	if err != nil || first == nil || first.EntityID != "dated" {
		t.Fatalf("soonest = %+v, %v", first, err)
	}
	out := dueSnapshot(t, s)
	if out.Soonest == nil || out.Soonest.EntityID != "dated" || out.Pending != 206 {
		t.Fatalf("summary = %+v", out)
	}
}

func TestDueActionsSurviveOpeningASecondStoreOnTheSameDatabase(t *testing.T) {
	s, path := testdb.ShadowStore(t, dueFixture+
		assignmentFixture("retry", "delivered", "'2099-01-01T00:00:00Z'", "NULL", "1")+
		assignmentFixture("resume", "quota_blocked", "NULL", "'2099-01-01T00:00:00Z'", "0"))
	ids := func(s *db.CoreStore) []string {
		var ids []string
		for _, row := range duePending(t, s) {
			ids = append(ids, row.EntityID)
		}
		return ids
	}
	before := ids(s)
	if !slices.Equal(before, []string{"retry", "resume"}) {
		t.Fatalf("original pending = %v", before)
	}
	live, _ := testdb.Fresh(t, "")
	re, err := db.OpenShadowRW(path, live)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	reopened, err := db.NewCoreStore(re)
	if err != nil {
		t.Fatal(err)
	}
	if after := ids(reopened); !slices.Equal(after, before) {
		t.Fatalf("reopened pending = %v, want %v", after, before)
	}
}

func TestOnlyAnAttemptedAndUnfinishedRemotePurgeIsDue(t *testing.T) {
	s, _ := testdb.ShadowStore(t, dueFixture+`
 INSERT INTO remote_bot_dir_purges(bot_id,host,purged_at,attempts,last_error,updated_at) VALUES
 ('b','untried',NULL,0,NULL,'1999-01-01'),('b','test-host',NULL,2,'boom','1999-01-01'),('b','finished','1999-01-01',2,NULL,'1999-01-01');`)
	rows := duePending(t, s)
	if len(rows) != 1 || rows[0].EntityID != "b@test-host" || rows[0].Attempts != 2 || rows[0].LastError == nil || *rows[0].LastError != "boom" {
		t.Fatalf("purges = %+v", rows)
	}
}
