package expertcluster

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type alwaysActing struct{}

func (alwaysActing) Acting(context.Context, string) bool { return true }

func TestAChildBotNeverGetsADispatchScope(t *testing.T) {
	f := newRescopeFx(t)
	scope := func(id string, child bool) *Scope {
		t.Helper()
		b := f.bot(id)
		if child {
			b.ParentBotID = &f.e1
		}
		s, err := f.deps.SenderScope(f.ctx, b)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := scope(f.mgr, false); s == nil || !s.IsAll() {
		t.Fatal("頂層管理者可派全部成員", s)
	}
	if s := scope(f.mgr, true); s != nil {
		t.Fatal("掛在別人底下的管理者沒有派工範圍", s)
	}
	if s := scope(f.deputy, false); s == nil || !s.IsAll() {
		t.Fatal("代班中的頂層 advisor 可派全部成員", s)
	}
	if s := scope(f.deputy, true); s != nil {
		t.Fatal("掛在別人底下的 advisor 即使代班中也沒有派工範圍", s)
	}
	if s := scope(f.spec, false); s == nil || s.IsAll() || !s.Allows(f.e1) {
		t.Fatal("頂層 specialist 只能派可派的執行者", s)
	}
	if s := scope(f.spec, true); s != nil {
		t.Fatal("掛在別人底下的 specialist 沒有派工範圍", s)
	}
	f.deps.Deputy = alwaysActing{}
	if s := scope(f.spec, false); s == nil || !s.IsAll() {
		t.Fatal("代班中的頂層 specialist 可派全部成員", s)
	}
	if s := scope(f.spec, true); s != nil {
		t.Fatal("掛在別人底下的 specialist 即使代班中也沒有派工範圍", s)
	}
}

func TestADeletedOrHandedOffProjectHasNoDispatchableExecutors(t *testing.T) {
	f := newSpecFx(t)
	dispatchable := func() map[string]struct{} {
		t.Helper()
		var project *db.Project
		if err := f.store.Read(func(q db.CoreConn) error {
			var err error
			project, err = db.Fetch[db.Project](f.ctx, q, f.pid)
			return err
		}); err != nil || project == nil {
			t.Fatal(project, err)
		}
		ids, err := f.deps.DispatchableExecutors(f.ctx, *project, f.bot(f.spec))
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if got := dispatchable(); !reflect.DeepEqual(got, map[string]struct{}{f.e1: {}, f.e2: {}}) {
		t.Fatal(got)
	}
	for _, c := range []struct{ name, stmt string }{
		{"deleted", "UPDATE projects SET deleted_at='2026-01-01T00:00:00Z', handed_off_to=NULL WHERE id=?"},
		{"handed off", "UPDATE projects SET deleted_at=NULL, handed_off_to='m4p' WHERE id=?"},
	} {
		f.exec(c.stmt, f.pid)
		if got := dispatchable(); len(got) != 0 {
			t.Fatal(c.name, got)
		}
		if s := f.scope(f.spec); s != nil && (s.Allows(f.e1) || s.Allows(f.e2)) {
			t.Fatal(c.name, "specialist 不得派到已刪除或已移交專案的執行者")
		}
	}
	f.exec("UPDATE projects SET deleted_at=NULL, handed_off_to=NULL WHERE id=?", f.pid)
	if got := dispatchable(); len(got) != 2 {
		t.Fatal(got)
	}
}

func TestASenderMovedToAnotherProjectCannotClaimItsOldCluster(t *testing.T) {
	e := newEnv(t)
	e.expert()
	manager := e.expertMember("mgr-moved", "manager", "idle")
	a := e.expertMember("moved-a", "executor", "working")
	b := e.expertMember("moved-b", "executor", "idle")
	e.insertRequest("r-before", manager, a, "k-before", "haiku")
	e.insertRequest("r-after", manager, a, "k-after", "haiku")
	if got := e.claim("r-before", a, "haiku"); got == nil || *got != b {
		t.Fatal("派出者還在原專案時照舊挑閒置成員", got)
	}
	e.exec("INSERT INTO projects(id,path,label,host,created_at) VALUES('p2','/tmp/p2','p2','local',?)", db.Now())
	e.exec("UPDATE bots SET project_id='p2' WHERE id=?", manager)
	if got := e.claim("r-after", a, "haiku"); got != nil {
		t.Fatal("派出者搬專案後不得照舊 key 挑原專案成員", *got)
	}
	state, to, errText := e.state("r-after")
	if state != "failed" || to != a || errText == nil || !strings.Contains(*errText, "original cluster identity unavailable") {
		t.Fatal(state, to, errText)
	}
}

func TestPickToStartSkipsMembersTheManagerMayNotUse(t *testing.T) {
	a := m("a", "claude-haiku-4-5", "", "")
	a.Running, a.Active, a.ManagerUse = false, false, false
	b := m("b", "claude-haiku-4-5", "", "")
	b.Running, b.Active = false, false
	if got := idOf(PickToStartMember([]Member{a, b})); got != "b" {
		t.Fatal("停派的成員排在前面也不啟動", got)
	}
	if got := PickToStartMember([]Member{a}); got != nil {
		t.Fatal("只剩停派的成員時不啟動任何一顆", got.ID)
	}
}

func TestAClusterWithAnIdleMemberStartsNoOne(t *testing.T) {
	e := newEnv(t)
	e.expert()
	idle := e.expertMember("start-idle", "executor", "idle")
	stopped := e.claudeBot("start-stopped")
	e.exec("UPDATE bots SET role='executor', model='claude-haiku-5-5' WHERE id=?", stopped)
	started, done := e.deps.startOne(e.ctx, e.pid, "haiku")
	if done != nil {
		<-done
	}
	if started != nil || e.starter.n() != 0 {
		t.Fatal("有閒置成員就不啟動停著的", started, e.starter.calls)
	}
	e.status(idle, "working")
	started, done = e.deps.startOne(e.ctx, e.pid, "haiku")
	if started == nil || *started != stopped {
		t.Fatal("全員忙碌時才啟動停著的那顆", started)
	}
	<-done
	if e.starter.n() != 1 || e.starter.calls[0] != stopped {
		t.Fatal(e.starter.calls)
	}
}

func TestMemberIdleRequiresManagerUseAndUnblockedQuota(t *testing.T) {
	e := newEnv(t)
	a := e.expertMember("idle-a", "executor", "idle")
	if !e.deps.MemberIdle(e.ctx, a) {
		t.Fatal("可派、閒置、額度未擋的成員算閒置")
	}
	e.exec("UPDATE bots SET manager_use=0 WHERE id=?", a)
	if e.deps.MemberIdle(e.ctx, a) {
		t.Fatal("停派的成員不算閒置")
	}
	e.exec("UPDATE bots SET manager_use=1 WHERE id=?", a)
	if !e.deps.MemberIdle(e.ctx, a) {
		t.Fatal("恢復可派後算閒置")
	}
	e.quotas.set(qm.QuotaKey("local", "claude"), critical())
	if e.deps.MemberIdle(e.ctx, a) {
		t.Fatal("額度擋住的成員不算閒置")
	}
}

func TestABotInPhoneModeIsNotPickedOrStarted(t *testing.T) {
	e := newEnv(t)
	e.expert()
	a := e.expertMember("phone-a", "executor", "idle")
	e.deps.OnPhone = func(id string) bool { return id == a }
	if e.deps.MemberIdle(e.ctx, a) {
		t.Fatal("picked during a call")
	}
	e.exec("UPDATE runs SET state='exited' WHERE bot_id=?", a)
	if started, done := e.deps.startOne(e.ctx, e.pid, "haiku"); started != nil || done != nil {
		t.Fatal("started between the phone run and the normal run")
	}
}
