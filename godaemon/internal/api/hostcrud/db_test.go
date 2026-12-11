package hostcrud

import (
	"context"
	"slices"
	"testing"
)

func (h *harness) needing(host string) []string {
	h.t.Helper()
	got, err := DBBotsNeedingCleanup(h.db, func(_ context.Context, host string) bool { return h.shared[host] })(context.Background(), host)
	if err != nil {
		h.t.Fatal(err)
	}
	return got
}

func TestADeletedBotOwedOnTheOldHostStillBlocksThatHostAfterItsProjectMoved(t *testing.T) {
	h := newHarness(t)
	h.exec(`UPDATE projects SET host='old' WHERE id='p1'`)
	h.exec(`INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,deleted_at) VALUES('bm','p1','deleted-then-moved','claude','tok','t','t')`)
	h.exec(`INSERT INTO remote_bot_dir_purges(bot_id,host,purged_at,attempts,updated_at) VALUES('bm','old',NULL,0,'t')`)
	h.exec(`UPDATE projects SET host='new' WHERE id='p1'`)
	if got := h.needing("old"); !slices.Contains(got, "bm") {
		t.Fatalf("the old host still owes its directory: %v", got)
	}
	if got := h.needing("new"); slices.Contains(got, "bm") {
		t.Fatalf("the new host is not blocked by it: %v", got)
	}
}

func TestABotRevivedOnAnotherHostDoesNotBlockTheOldHost(t *testing.T) {
	h := newHarness(t)
	h.exec(`UPDATE projects SET host='new' WHERE id='p1'`)
	h.exec(`INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('br','p1','revived','claude','tok','t')`)
	h.exec(`INSERT INTO remote_bot_dir_purges(bot_id,host,purged_at,attempts,updated_at) VALUES('br','old',NULL,0,'t')`)
	if got := h.needing("old"); slices.Contains(got, "br") {
		t.Fatalf("a live bot does not block the old host: %v", got)
	}
	if got := h.needing("new"); !slices.Equal(got, []string{"br"}) {
		t.Fatalf("a live bot on its own host is listed: %v", got)
	}
}

func TestPurgedOrSharedHostsOweNothingAndResultsAreSortedAndDistinct(t *testing.T) {
	h := newHarness(t)
	h.exec(`UPDATE projects SET host='rh', deleted_at='t' WHERE id='p1'`)
	h.exec(`INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,deleted_at) VALUES('b2','p1','b2','claude','t2','t','t'),('b1','p1','b1','claude','t1','t','t'),('b3','p1','b3','claude','t3','t','t')`)
	h.exec(`INSERT INTO remote_bot_dir_purges(bot_id,host,purged_at,attempts,updated_at) VALUES('b3','rh','done',0,'t'),('b1','rh','done',0,'t'),('b1','zz','done',0,'t')`)
	h.exec(`INSERT INTO runs(id,bot_id,state,started_at) VALUES('r1','b1','stopping','t'),('r3','b2','exited','t')`)
	if got := h.needing("rh"); !slices.Equal(got, []string{"b1", "b2"}) {
		t.Fatalf("%v", got)
	}
	h.shared["rh"] = true
	if got := h.needing("rh"); !slices.Equal(got, []string{"b1"}) {
		t.Fatalf("a shared host only waits for live runs: %v", got)
	}
}

func TestLiveProjectsSkipDeletedAndKeepOrder(t *testing.T) {
	h := newHarness(t)
	h.exec(`UPDATE projects SET position=5, created_at='a' WHERE id='p1'`)
	h.exec(`INSERT INTO projects(id,path,label,host,created_at,position) VALUES('p0','/a','zero','hx','b',1),('pd','/d','dead','hx','c',0),('p9','/9','nine','hx','0',5)`)
	h.exec(`UPDATE projects SET deleted_at='t' WHERE id='pd'`)
	got, err := DBLiveProjects(h.db)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || *got[0].ID != "p0" || got[0].Host != "hx" || got[0].Label != "zero" || *got[1].ID != "p9" || *got[2].ID != "p1" {
		t.Fatalf("%+v", got)
	}
}
