package relay

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func agoStamp(d time.Duration) string {
	return rstime.Time{Instant: time.Now().Add(-d)}.ISOMillis()
}

func TestAStoredReplyBasisHoldsOnlyWhileTheSpecialistsRequestIsOpenOrRecent(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	f.exec("UPDATE projects SET mode='expert' WHERE id=?", f.pid)
	spec, exe := f.bot("spec", "claude"), f.bot("exe", "claude")
	f.exec("UPDATE bots SET role='specialist' WHERE id=?", spec)
	f.exec("UPDATE bots SET role='executor' WHERE id=?", exe)
	auth := "reply:" + f.pid
	check := func() string {
		t.Helper()
		failed, err := f.deps.basisFailures(f.ctx, []sender{{From: exe, To: spec, Auth: &auth}})
		if err != nil {
			t.Fatal(err)
		}
		if len(failed) == 0 {
			return ""
		}
		return failed[0].Why
	}
	if why := check(); why != msgReplyGone {
		t.Fatalf("no request: %q", why)
	}
	req := db.NewULID()
	f.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at) VALUES(?,?,?,?,'x','[]','pending',?)", req, spec, exe, req, db.Now())
	if why := check(); why != "" {
		t.Fatalf("open request: %q", why)
	}
	f.exec("UPDATE relay_requests SET state='answered', answered_at=? WHERE id=?", agoStamp(time.Hour), req)
	if why := check(); why != "" {
		t.Fatalf("answered an hour ago: %q", why)
	}
	f.exec("UPDATE relay_requests SET state='answered', answered_at=?, notified_at=NULL WHERE id=?", agoStamp(25*time.Hour), req)
	if why := check(); why != msgReplyGone {
		t.Fatalf("answered 25 hours ago: %q", why)
	}
	f.exec("UPDATE relay_requests SET state='notified', notified_at=? WHERE id=?", agoStamp(time.Hour), req)
	if why := check(); why != "" {
		t.Fatalf("notified an hour ago: %q", why)
	}
	other := f.bot("other", "claude")
	f.exec("UPDATE bots SET role='specialist' WHERE id=?", other)
	f.exec("UPDATE relay_requests SET from_bot_id=?, state='pending', answered_at=NULL, notified_at=NULL WHERE id=?", other, req)
	if why := check(); why != msgReplyGone {
		t.Fatalf("request from a different specialist: %q", why)
	}
}

func TestAStoredDeputyBasisHoldsOnlyForTheConfiguredDeputysSameProjectTargets(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	dep := f.bot("dep", "claude")
	f.exec("UPDATE projects SET mode='expert', deputy_bot_id=? WHERE id=?", dep, f.pid)
	spec, exe, adv := f.bot("spec", "claude"), f.bot("exe", "claude"), f.bot("adv", "claude")
	f.exec("UPDATE bots SET role='specialist' WHERE id=?", spec)
	f.exec("UPDATE bots SET role='executor' WHERE id=?", exe)
	f.exec("UPDATE bots SET role='advisor' WHERE id=?", adv)
	auth := "deputy:" + f.pid
	check := func(from, to string) string {
		t.Helper()
		failed, err := f.deps.basisFailures(f.ctx, []sender{{From: from, To: to, Auth: &auth}})
		if err != nil {
			t.Fatal(err)
		}
		if len(failed) == 0 {
			return ""
		}
		return failed[0].Why
	}
	for _, to := range []string{spec, exe} {
		if why := check(dep, to); why != "" {
			t.Fatalf("deputy→%s: %q", to, why)
		}
	}
	if why := check(dep, adv); why != msgDeputyGone {
		t.Fatalf("deputy→advisor: %q", why)
	}
	if why := check(spec, exe); why != msgDeputyGone {
		t.Fatalf("non-deputy: %q", why)
	}
	f.exec("UPDATE bots SET parent_bot_id=? WHERE id=?", dep, exe)
	if why := check(dep, exe); why != msgDeputyGone {
		t.Fatalf("child target: %q", why)
	}
	f.exec("UPDATE bots SET parent_bot_id=NULL WHERE id=?", exe)
	f.exec("INSERT INTO projects(id,path,label,host,created_at,mode) VALUES('q','/tmp/q','q','local',?,'expert')", db.Now())
	q := f.bot("qspec", "claude")
	f.exec("UPDATE bots SET project_id='q', role='specialist' WHERE id=?", q)
	if why := check(dep, q); why != msgDeputyGone {
		t.Fatalf("cross-project target: %q", why)
	}
}
