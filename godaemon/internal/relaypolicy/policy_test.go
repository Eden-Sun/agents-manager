package relaypolicy

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var bg = context.Background()

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p', '/tmp/p', 'p', 'local', 't');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('a', 'p', 'a', 'claude', 'ha', 't'), ('b', 'p', 'b', 'claude', 'hb', 't');
`

type deputy struct {
	open   bool
	acting map[string]bool
}

func (d *deputy) RedirectedOpen(context.Context, string, string) (bool, error) { return d.open, nil }
func (d *deputy) Acting(_ context.Context, bot string) bool                    { return d.acting[bot] }

type env struct {
	t   *testing.T
	p   Policy
	dep *deputy
}

func newEnv(t *testing.T) *env {
	t.Helper()
	s, _ := testdb.ShadowStore(t, seed)
	d := &deputy{acting: map[string]bool{}}
	return &env{t: t, p: Policy{Store: s, Deputy: d}, dep: d}
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if err := e.p.Store.Write(bg, func(q db.CoreConn) error {
		_, err := q.ExecContext(bg, stmt, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) bot(id, project, role string) {
	e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES (?,?,?,'claude',?,'t',?)", id, project, id, "h"+id, role)
}

func (e *env) run(bot, policy string) {
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at, runtime_role_policy) VALUES (?,?,'running','idle','ws',?,?,'s','t',?)",
		"r-"+bot, bot, "pane-"+bot, bot, policy)
}

func kindOf(err error) (relay.DenyKind, string, bool) {
	var pe *relay.PolicyError
	if !errors.As(err, &pe) {
		return 0, "", false
	}
	return pe.Kind, pe.Reason, true
}

func (e *env) ok(from, to string, a relay.Admission) {
	e.t.Helper()
	if err := e.p.PromptAllowed(bg, from, to, a); err != nil {
		e.t.Fatalf("%s→%s (%d): %v", from, to, a, err)
	}
}

func (e *env) deny(from, to string, a relay.Admission, reason string) {
	e.t.Helper()
	k, r, ok := kindOf(e.p.PromptAllowed(bg, from, to, a))
	if !ok || k != relay.DenyDenied || (reason != "" && r != reason) {
		e.t.Fatalf("%s→%s (%d): kind=%d reason=%q", from, to, a, k, r)
	}
}

func TestASharedBotCannotBeARelayTarget(t *testing.T) {
	e := newEnv(t)
	e.ok("a", "b", relay.AdmitNewRequest)
	e.exec("INSERT INTO shared_bots(bot_id,profile,workspace,created_at) VALUES ('b','restricted','/tmp/shared-ws','t')")
	for _, a := range []relay.Admission{relay.AdmitNewRequest, relay.AdmitDeliver} {
		e.deny("a", "b", a, SharedBotNotDispatchable)
	}
	e.ok("b", "a", relay.AdmitResultNotice)
}

func TestDeliveryAndResultNoticeAllowOfflineRequester(t *testing.T) {
	e := newEnv(t)
	e.ok("a", "b", relay.AdmitDeliver)
	e.ok("a", "b", relay.AdmitResultNotice)
	e.deny("a", "a", relay.AdmitNewRequest, "relay_self")
	e.exec("UPDATE bots SET deleted_at='t' WHERE id='a'")
	e.deny("a", "b", relay.AdmitResultNotice, "requester unavailable")
	e.deny("a", "b", relay.AdmitDeliver, "relay participant or project unavailable")
}

func TestExpertPolicyRechecksRoleProjectAndRunSnapshot(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert' WHERE id='p'")
	for _, b := range [][2]string{{"manager", "manager"}, {"advisor", "advisor"}, {"worker", "executor"}} {
		e.bot(b[0], "p", b[1])
		e.run(b[0], "p:local:expert:"+b[1])
	}
	e.ok("manager", "advisor", relay.AdmitNewRequest)
	e.ok("advisor", "manager", relay.AdmitNewRequest)
	e.ok("worker", "advisor", relay.AdmitNewRequest)
	e.deny("advisor", "worker", relay.AdmitDeliver, "executor 只接受 manager 派工，請改送給管理者 manager")
	e.exec("UPDATE bots SET parent_bot_id='advisor', managed_by='child' WHERE id='worker'")
	e.deny("advisor", "worker", relay.AdmitNewRequest, "")
	e.deny("advisor", "worker", relay.AdmitDeliver, "")
	e.ok("worker", "advisor", relay.AdmitDeliver)
	e.exec("UPDATE bots SET parent_bot_id=NULL, managed_by='user' WHERE id='worker'")
	e.exec("UPDATE runs SET state='stopped', ended_at='t' WHERE bot_id='advisor'")
	e.ok("advisor", "manager", relay.AdmitDeliver)
	e.ok("advisor", "manager", relay.AdmitResultNotice)
	e.deny("advisor", "manager", relay.AdmitNewRequest, "role_not_applied")
	e.exec("UPDATE bots SET role='advisor' WHERE id='manager'")
	e.deny("manager", "advisor", relay.AdmitNewRequest, "role_not_applied")
	e.deny("manager", "worker", relay.AdmitDeliver, "")
	e.exec("INSERT INTO projects(id,path,label,created_at) VALUES ('other','/tmp/other','other','t')")
	e.exec("UPDATE bots SET project_id='other' WHERE id='advisor'")
	e.deny("worker", "advisor", relay.AdmitNewRequest, "expert_cross_project")
	e.exec("UPDATE bots SET deleted_at='t' WHERE id='worker'")
	e.deny("worker", "manager", relay.AdmitDeliver, "relay participant or project unavailable")
}

func TestSpecialistAndDeputyBasesAreRecordedAndTheHintNamesTheManager(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert', specialist_dispatch=0 WHERE id='p'")
	e.bot("boss", "p", "manager")
	e.bot("spec", "p", "specialist")
	e.bot("exec", "p", "executor")
	e.run("spec", "p:local:expert:specialist")
	e.deny("spec", "exec", relay.AdmitNewRequest, "executor 只接受 manager 派工，本專案的「專家可直接派工給執行者」開關已關閉，請改送給管理者 boss")
	e.exec("UPDATE projects SET specialist_dispatch=1 WHERE id='p'")
	got, err := e.p.PromptBasis(bg, "spec", "exec", relay.AdmitNewRequest)
	if err != nil || got == nil || *got != "specialist:p" {
		t.Fatalf("%v %v", got, err)
	}
	e.dep.acting["spec"] = true
	if got, _ := e.p.PromptBasis(bg, "spec", "exec", relay.AdmitNewRequest); got == nil || *got != "specialist:p,deputy:p" {
		t.Fatalf("%v", got)
	}
	e.ok("boss", "exec", relay.AdmitDeliver)
	e.exec("UPDATE bots SET role='scheduler' WHERE id='exec'")
	e.deny("boss", "exec", relay.AdmitDeliver, "schedule_bot_not_dispatchable")
}

func TestAGMRoleReachesExpertProjectsButPlainBotsDoNot(t *testing.T) {
	e := newEnv(t)
	e.exec("INSERT INTO projects(id,path,label,host,created_at,mode) VALUES ('x','/tmp/x','expert-x','local','t','expert')")
	e.bot("worker", "x", "executor")
	e.deny("a", "worker", relay.AdmitNewRequest, "expert_cross_project")
	e.bot("front", "x", "manager")
	e.ok("a", "front", relay.AdmitNewRequest)
	e.deny("worker", "a", relay.AdmitNewRequest, "expert_cross_project")
	e.run("front", "x:local:expert:manager")
	e.ok("front", "a", relay.AdmitNewRequest)
	e.deny("b", "worker", relay.AdmitNewRequest, "expert_cross_project")
	if err := store.SetEnv(bg, e.p.Store, "b", "p", "/tmp"); err != nil {
		t.Fatal(err)
	}
	e.ok("b", "worker", relay.AdmitNewRequest)
	e.ok("b", "worker", relay.AdmitDeliver)
	e.exec("UPDATE bots SET manager_use=0 WHERE id='worker'")
	want := "worker 已被使用者停用（側欄『停用』鈕／manager_use=false），管理者無法派工；請使用者在 AG Man 側欄重新啟用"
	for _, a := range []relay.Admission{relay.AdmitNewRequest, relay.AdmitDeliver} {
		k, r, _ := kindOf(e.p.PromptAllowed(bg, "front", "worker", a))
		if k != relay.DenyMemberDisabled || r != want || MemberDisabledBody(r)["reason"] != "member_disabled" {
			t.Fatalf("%d: %d %q", a, k, r)
		}
	}
	e.ok("front", "worker", relay.AdmitResultNotice)
	e.ok("b", "worker", relay.AdmitNewRequest)
}

func TestAnOpenRedirectLetsDeliveryThrough(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert' WHERE id='p'")
	e.bot("exec", "p", "executor")
	e.bot("adv", "p", "advisor")
	e.deny("adv", "exec", relay.AdmitDeliver, "executor 只接受 manager 派工，請改送給管理者 （未指定）")
	e.dep.open = true
	e.ok("adv", "exec", relay.AdmitDeliver)
}

func TestAPIBotConsultableAndSpecialistDispatchAreRustsRules(t *testing.T) {
	r := func(s string) *string { return &s }
	pc := &db.Project{ID: "p", Mode: "parent_child"}
	top := &db.Bot{ID: "t", ProjectID: "p"}
	from := &db.Bot{ID: "f", ProjectID: "p"}
	if !APIBotConsultable(pc, top, from) || APIBotConsultable(pc, top, nil) || APIBotConsultable(pc, top, &db.Bot{ProjectID: "p", ParentBotID: r("x")}) {
		t.Fatal("parent_child")
	}
	if !APIBotConsultable(&db.Project{Mode: "expert"}, &db.Bot{Role: r("advisor")}, nil) || APIBotConsultable(&db.Project{ID: "p", Mode: "expert"}, top, from) {
		t.Fatal("advisor")
	}
	ex := &db.Project{ID: "p", Mode: "expert", SpecialistDispatch: 1}
	spec, exe := &db.Bot{ProjectID: "p", Role: r("specialist")}, &db.Bot{ProjectID: "p", Role: r("executor")}
	if !SpecialistDispatchAllows(ex, spec, exe) || SpecialistDispatchAllows(&db.Project{ID: "p", Mode: "expert"}, spec, exe) || SpecialistDispatchAllows(ex, exe, spec) {
		t.Fatal("specialist")
	}
}

func TestAnOpenRedirectOnlyAdmitsADelivery(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert' WHERE id='p'")
	e.bot("exec", "p", "executor")
	e.bot("adv", "p", "advisor")
	e.run("adv", "p:local:expert:advisor")
	e.dep.open = true
	e.ok("adv", "exec", relay.AdmitDeliver)
	e.deny("adv", "exec", relay.AdmitNewRequest, "executor 只接受 manager 派工，請改送給管理者 （未指定）")
}

func TestADisabledAdvisorOrSpecialistIsAMemberTheManagerCannotReach(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert' WHERE id='p'")
	e.bot("boss", "p", "manager")
	e.run("boss", "p:local:expert:manager")
	for _, r := range []string{"advisor", "specialist", "executor"} {
		e.bot(r, "p", r)
		e.ok("boss", r, relay.AdmitNewRequest)
		e.exec("UPDATE bots SET manager_use=0 WHERE id=?", r)
		if k, _, _ := kindOf(e.p.PromptAllowed(bg, "boss", r, relay.AdmitNewRequest)); k != relay.DenyMemberDisabled {
			t.Fatalf("%s: kind=%d", r, k)
		}
	}
}

func TestCrossProjectExpertRelaysNeedATopLevelFrontOnTheExpertSide(t *testing.T) {
	e := newEnv(t)
	e.exec("INSERT INTO projects(id,path,label,host,created_at,mode) VALUES ('x','/tmp/x','x','local','t','expert'), ('y','/tmp/y','y','local','t','expert')")
	e.bot("xfront", "x", "manager")
	e.bot("xworker", "x", "executor")
	e.bot("yfront", "y", "manager")
	e.run("xfront", "x:local:expert:manager")
	e.run("xworker", "x:local:expert:executor")
	e.ok("xfront", "a", relay.AdmitNewRequest)
	e.ok("a", "xfront", relay.AdmitNewRequest)
	e.ok("xfront", "yfront", relay.AdmitNewRequest)
	e.deny("xworker", "a", relay.AdmitNewRequest, "expert_cross_project")
	e.deny("xworker", "yfront", relay.AdmitNewRequest, "expert_cross_project")
	e.exec("UPDATE bots SET parent_bot_id='xworker', managed_by='child' WHERE id='xfront'")
	e.deny("xfront", "a", relay.AdmitNewRequest, "expert_cross_project")
	e.deny("a", "xfront", relay.AdmitNewRequest, "expert_cross_project")
}

func TestOnlyTheOwnParentIsDirectFamily(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert' WHERE id='p'")
	e.bot("adv", "p", "advisor")
	e.bot("kid", "p", "executor")
	e.bot("other", "p", "executor")
	e.exec("UPDATE bots SET parent_bot_id='adv', managed_by='child' WHERE id='kid'")
	e.ok("kid", "adv", relay.AdmitNewRequest)
	e.deny("kid", "other", relay.AdmitDeliver, "executor 只接受 manager 派工，請改送給管理者 （未指定）")
	e.deny("kid", "other", relay.AdmitNewRequest, "role_not_applied")
}

func TestSpecialistDispatchOnlyReachesExecutors(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert', specialist_dispatch=1 WHERE id='p'")
	e.bot("spec", "p", "specialist")
	e.bot("spec2", "p", "specialist")
	e.run("spec", "p:local:expert:specialist")
	e.deny("spec", "spec2", relay.AdmitNewRequest, "specialist 只接受 manager 派工，請改送給管理者 （未指定）")
	r := func(s string) *string { return &s }
	ex := &db.Project{ID: "p", Mode: "expert", SpecialistDispatch: 1}
	if SpecialistDispatchAllows(ex, &db.Bot{ProjectID: "p", Role: r("specialist")}, &db.Bot{ProjectID: "p", Role: r("specialist")}) {
		t.Fatal("specialist to specialist")
	}
}

func TestTheConfiguredDeputySpeaksAcrossProjectsLikeTheFrontManager(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert' WHERE id='p'")
	e.exec("INSERT INTO projects(id,path,label,created_at,mode) VALUES ('other','/tmp/other','other','t','expert')")
	e.bot("boss", "p", "manager")
	e.bot("dep", "p", "specialist")
	e.bot("spec", "p", "specialist")
	e.bot("hub", "other", "manager")
	e.bot("far", "other", "executor")
	for _, b := range []string{"dep", "spec"} {
		e.run(b, "p:local:expert:specialist")
	}
	e.deny("dep", "hub", relay.AdmitNewRequest, "expert_cross_project")
	e.exec("UPDATE projects SET deputy_bot_id='dep' WHERE id='p'")
	e.ok("dep", "hub", relay.AdmitNewRequest)
	e.deny("spec", "hub", relay.AdmitNewRequest, "expert_cross_project")
	e.deny("dep", "far", relay.AdmitNewRequest, "expert_cross_project")
	e.exec("INSERT INTO projects(id,path,label,created_at) VALUES ('plain','/tmp/plain','plain','t')")
	e.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES ('loose','plain','loose','claude','hloose','t')")
	e.ok("dep", "loose", relay.AdmitNewRequest)
	e.deny("spec", "loose", relay.AdmitNewRequest, "expert_cross_project")
	e.exec("UPDATE bots SET parent_bot_id='boss', managed_by='child' WHERE id='dep'")
	e.deny("dep", "hub", relay.AdmitNewRequest, "expert_cross_project")
}

func (e *env) request(id, from, to, state, answered, notified string) {
	e.exec("INSERT INTO relay_requests (id, from_bot_id, to_bot_id, client_request_id, prompt_text, attachments_json, state, created_at, answered_at, notified_at) VALUES (?,?,?,?,'x','[]',?,'t',NULLIF(?,''),NULLIF(?,''))",
		id, from, to, id, state, answered, notified)
}

func ago(d time.Duration) string {
	return rstime.Time{Instant: time.Now().Add(-d)}.ISOMillis()
}

func TestTheDeputyMayDispatchToTopLevelSpecialistsAndExecutorsWithoutActing(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert', deputy_bot_id='dep' WHERE id='p'")
	e.bot("dep", "p", "")
	e.bot("spec", "p", "specialist")
	e.bot("exec", "p", "executor")
	e.bot("spec2", "p", "specialist")
	e.run("dep", "p:local:expert:")
	e.run("spec2", "p:local:expert:specialist")
	e.exec("INSERT INTO projects(id,path,label,host,created_at,mode) VALUES ('q','/tmp/q','q','local','t','expert')")
	e.bot("qspec", "q", "specialist")
	e.ok("dep", "spec", relay.AdmitNewRequest)
	e.ok("dep", "exec", relay.AdmitNewRequest)
	if got, err := e.p.PromptBasis(bg, "dep", "spec", relay.AdmitNewRequest); err != nil || got == nil || *got != "deputy:p" {
		t.Fatalf("%v %v", got, err)
	}
	e.deny("dep", "qspec", relay.AdmitNewRequest, "expert_cross_project")
	e.deny("spec2", "spec", relay.AdmitNewRequest, "")
	e.exec("UPDATE bots SET role='scheduler' WHERE id='spec'")
	e.deny("dep", "spec", relay.AdmitNewRequest, "schedule_bot_not_dispatchable")
	e.exec("UPDATE bots SET role='specialist', parent_bot_id='dep', managed_by='child' WHERE id='exec'")
	e.deny("dep", "exec", relay.AdmitNewRequest, "")
}

func TestAMemberMayReplyToTheSpecialistThatDispatchedToIt(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert' WHERE id='p'")
	e.bot("boss", "p", "manager")
	e.bot("spec", "p", "specialist")
	e.bot("spec2", "p", "specialist")
	e.bot("exec", "p", "executor")
	e.bot("adv", "p", "advisor")
	e.run("exec", "p:local:expert:executor")
	e.run("adv", "p:local:expert:advisor")
	e.run("spec", "p:local:expert:specialist")
	e.exec("INSERT INTO projects(id,path,label,host,created_at,mode) VALUES ('q','/tmp/q','q','local','t','expert')")
	e.bot("qexec", "q", "executor")
	const hint = "specialist 只接受 manager 派工，請改送給管理者 boss"

	e.deny("exec", "spec", relay.AdmitNewRequest, hint)
	e.deny("adv", "spec", relay.AdmitNewRequest, hint)

	e.request("r-open", "spec", "exec", "pending", "", "")
	e.ok("exec", "spec", relay.AdmitNewRequest)
	if got, err := e.p.PromptBasis(bg, "exec", "spec", relay.AdmitNewRequest); err != nil || got == nil || *got != "reply:p" {
		t.Fatalf("%v %v", got, err)
	}
	e.deny("adv", "spec", relay.AdmitNewRequest, hint)

	e.exec("UPDATE relay_requests SET state='answered', answered_at=? WHERE id='r-open'", ago(time.Hour))
	e.ok("exec", "spec", relay.AdmitNewRequest)

	e.request("r-notified", "spec", "adv", "notified", "", ago(time.Hour))
	e.ok("adv", "spec", relay.AdmitNewRequest)

	e.request("r-old", "spec2", "exec", "answered", ago(25*time.Hour), "")
	e.deny("exec", "spec2", relay.AdmitNewRequest, "specialist 只接受 manager 派工，請改送給管理者 boss")
	e.exec("UPDATE relay_requests SET state='answered', answered_at=? WHERE id='r-open'", ago(25*time.Hour))
	e.deny("exec", "spec", relay.AdmitNewRequest, "")

	e.request("r-cross", "spec", "qexec", "pending", "", "")
	e.deny("qexec", "spec", relay.AdmitNewRequest, "expert_cross_project")
}

func TestSpecialistDispatchOffStillDeniesSpecialistToExecutor(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert', specialist_dispatch=0 WHERE id='p'")
	e.bot("boss", "p", "manager")
	e.bot("spec", "p", "specialist")
	e.bot("exec", "p", "executor")
	e.run("spec", "p:local:expert:specialist")
	e.request("r-open", "exec", "spec", "pending", "", "")
	e.deny("spec", "exec", relay.AdmitNewRequest, "executor 只接受 manager 派工，本專案的「專家可直接派工給執行者」開關已關閉，請改送給管理者 boss")
}
