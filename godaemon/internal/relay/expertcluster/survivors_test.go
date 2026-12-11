package expertcluster

import (
	"database/sql"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func TestAMemberOffTheMenuSortsAfterOneOnIt(t *testing.T) {
	on, off := Member{ID: "on", MenuPos: ip(3)}, Member{ID: "off"}
	if cmpMenu(off, on) != 1 || cmpMenu(on, off) != -1 || cmpMenu(off, off) != 0 {
		t.Fatal(cmpMenu(off, on), cmpMenu(on, off), cmpMenu(off, off))
	}
}

func TestCollidingClusterNamesAreNumberedInKeyOrderNotArrivalOrder(t *testing.T) {
	cs := Group([]Member{m("c", "claude-haiku-5-5", "", ""), m("d", "claude-haiku-5-5", "", ""),
		m("a", "claude-haiku-4-5", "", ""), m("b", "claude-haiku-4-5", "", "")})
	if !reflect.DeepEqual(ids(cs), []string{"haiku", "haiku-2"}) || deref(cs[0].Model) != "claude-haiku-4-5" {
		t.Fatal(ids(cs), deref(cs[0].Model))
	}
}

func TestOnlyThisProjectsTopLevelExecutorsFormClusters(t *testing.T) {
	role := func(r string) *string { return &r }
	bots := []db.Bot{
		{ID: "m1", ProjectID: "p1", Kind: "claude", Model: sp("claude-haiku-5-5"), Role: role("manager")},
		{ID: "m2", ProjectID: "p1", Kind: "claude", Model: sp("claude-haiku-5-5"), Role: role("manager")},
	}
	if cs := ClustersOf(bots, nil, "p1"); len(cs) != 0 {
		t.Fatal(ids(cs))
	}
}

func TestQuotaWindowsAreJudgedOnTheInjectedClock(t *testing.T) {
	e := newEnv(t)
	a := e.expertMember("clock-a", "executor", "idle")
	q := critical()
	q.FiveHour.ResetsAt = sp("2026-01-01T00:00:00Z")
	q.FiveHour.ObservedAt = sp("2025-12-31T22:00:00Z")
	q.UpdatedAt = "2025-12-31T22:00:00Z"
	e.quotas.set(qm.QuotaKey("local", "claude"), q)
	if memberByID(e.executors(), a).QuotaBlocked {
		t.Fatal("window already reset on the wall clock")
	}
	e.deps.Clock = portstest.NewFakeClock(ports.UnixMillis(time.Date(2025, 12, 31, 23, 0, 0, 0, time.UTC).UnixMilli()))
	if !memberByID(e.executors(), a).QuotaBlocked {
		t.Fatal("window still open on the injected clock")
	}
}

func TestAnUnknownBotIsNeverIdle(t *testing.T) {
	e := newEnv(t)
	e.expertMember("known", "executor", "idle")
	if e.deps.MemberIdle(e.ctx, "no-such-bot") {
		t.Fatal("unknown bot idle")
	}
}

func busyPair(e *env, model, prefix string) (string, string) {
	busy := e.expertMember(prefix+"-busy", "executor", "working")
	e.exec("UPDATE bots SET model=? WHERE id=?", model, busy)
	stopped := e.claudeBot(prefix + "-stopped")
	e.exec("UPDATE bots SET role='executor', model=? WHERE id=?", model, stopped)
	return busy, stopped
}

func TestStartingAClusterStartsAMemberOfThatCluster(t *testing.T) {
	e := newEnv(t)
	e.expert()
	busyPair(e, "claude-haiku-5-5", "h")
	_, sonnetStopped := busyPair(e, "claude-sonnet-5-5", "s")
	started, done := e.deps.startOne(e.ctx, e.pid, "sonnet")
	if started == nil || *started != sonnetStopped {
		t.Fatal(started, ids(e.clusters()))
	}
	<-done
}

func TestAStartWithoutAStarterIsLoggedNotACrash(t *testing.T) {
	e := newEnv(t)
	e.expert()
	busyPair(e, "claude-haiku-5-5", "h")
	e.deps.Starter = nil
	started, done := e.deps.startOne(e.ctx, e.pid, "haiku")
	if started == nil {
		t.Fatal("nothing picked")
	}
	<-done
}

func TestAClaimForAMissingRequestAnswersNothing(t *testing.T) {
	e := newEnv(t)
	e.expert()
	a := e.expertMember("w1", "executor", "idle")
	e.expertMember("w2", "executor", "idle")
	for _, target := range []string{"haiku", "auto:cheap"} {
		if got := e.claim("no-such-request", a, target); got != nil {
			t.Fatal(target, *got)
		}
	}
}

func TestAClaimThatKeepsTheTargetLeavesTheRequestUntouched(t *testing.T) {
	e := newEnv(t)
	e.expert()
	manager := e.expertMember("mgr", "manager", "idle")
	a := e.expertMember("w1", "executor", "idle")
	e.expertMember("w2", "executor", "working")
	e.insertRequest("rq", manager, a, "k", "haiku")
	e.exec("UPDATE relay_requests SET attempts=3, error='earlier failure' WHERE id='rq'")
	if got := e.claim("rq", a, "haiku"); got == nil || *got != a {
		t.Fatal(got)
	}
	var attempts int64
	var errText sql.NullString
	e.row("SELECT attempts, error FROM relay_requests WHERE id='rq'", nil, &attempts, &errText)
	if attempts != 3 || errText.String != "earlier failure" {
		t.Fatal(attempts, errText)
	}
}
