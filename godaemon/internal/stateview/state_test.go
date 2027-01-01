package stateview

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"sort"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func sp(s string) *string { return &s }

func TestPreExpertRunsInPlainProjectsAreNotRolePending(t *testing.T) {
	if RolePolicyDrifted(nil, "p", "local", "parent_child", nil) {
		t.Fatal("plain project, no role, no recorded policy")
	}
	if !RolePolicyDrifted(nil, "p", "local", "expert", nil) {
		t.Fatal("expert project without a recorded policy")
	}
	if !RolePolicyDrifted(nil, "p", "local", "parent_child", sp("executor")) {
		t.Fatal("a role without a recorded policy")
	}
	if RolePolicyDrifted(sp("p:local:expert:executor"), "p", "local", "expert", sp("executor")) {
		t.Fatal("matching recorded policy")
	}
	if !RolePolicyDrifted(sp("p:local:parent_child:"), "p", "local", "expert", nil) {
		t.Fatal("recorded policy from another mode")
	}
}

func TestActiveRemoteRunWithoutDaemonURLIsPendingUntilRestarted(t *testing.T) {
	e := newEnv(t)
	bot := e.bot("p", "remote-pending")
	e.exec("UPDATE projects SET host='remote' WHERE id='p'")
	run := e.run(bot)
	b := botsOf(e.state())[0]
	if b["daemon_url_pending"] != true || b["role_pending"] != true || b["policy_pending"] != false {
		t.Fatalf("pending flags = %v %v %v", b["daemon_url_pending"], b["role_pending"], b["policy_pending"])
	}
	e.exec("UPDATE runs SET daemon_url_injected=1 WHERE id=?", run)
	if b := botsOf(e.state())[0]; b["daemon_url_pending"] != false {
		t.Fatalf("daemon_url_pending after injection = %v", b["daemon_url_pending"])
	}
}

func TestEachBotsRunLampAndQueuedTurnAreStillItsOwn(t *testing.T) {
	e := newEnv(t)
	running := e.bot("p", "running")
	run := e.run(running)
	queued := e.bot("p", "queued")
	e.bot("p", "idle")
	e.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES ('conv-q',?,'2026-09-15T00:00:00.000Z')", queued)
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES ('turn-q','conv-q','web','queued','pending','等著','2026-09-15T00:00:01.000Z')")
	by := func(st map[string]any, name string) map[string]any {
		for _, b := range botsOf(st) {
			if b["name"] == name {
				return b
			}
		}
		t.Fatalf("no bot %s", name)
		return nil
	}
	st := e.state()
	if r, _ := by(st, "running")["run"].(map[string]any); r == nil || r["id"] != run {
		t.Fatalf("running.run = %v", by(st, "running")["run"])
	}
	if by(st, "running")["lamp"] != "idle" || by(st, "running")["queued_turn"] != nil {
		t.Fatalf("running = %v %v", by(st, "running")["lamp"], by(st, "running")["queued_turn"])
	}
	qt, _ := by(st, "queued")["queued_turn"].(map[string]any)
	if qt == nil || qt["id"] != "turn-q" {
		t.Fatalf("queued.queued_turn = %v", by(st, "queued")["queued_turn"])
	}
	if by(st, "queued")["run"] != nil || by(st, "queued")["lamp"] != "offline" {
		t.Fatalf("queued = %v %v", by(st, "queued")["run"], by(st, "queued")["lamp"])
	}
	if by(st, "idle")["run"] != nil || by(st, "idle")["queued_turn"] != nil {
		t.Fatal("idle has neither run nor queued turn")
	}
	e.src.connected = false
	st = e.state()
	if by(st, "running")["lamp"] != "disconnected" || by(st, "idle")["lamp"] != "disconnected" {
		t.Fatalf("lamps while herdr is down = %v %v", by(st, "running")["lamp"], by(st, "idle")["lamp"])
	}
}

func TestTheQueuedTurnJSONCarriesQueueClassButHidesThePrompt(t *testing.T) {
	e := newEnv(t)
	queued := e.bot("p", "queued")
	e.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES ('conv-q',?,'2026-09-15T00:00:00.000Z')", queued)
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at, queue_class) VALUES ('turn-r','conv-q','web','queued','pending','後到','2026-09-15T00:00:02.000Z','relay')")
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at, queue_class) VALUES ('turn-u','conv-q','web','queued','pending','先送','2026-09-15T00:00:03.000Z','user')")
	got := jsonText(t, botByID(t, e.state(), queued)["queued_turn"])
	want := `{"auto_resend":1,"awaits_idle":0,"awaits_start":0,"client_request_id":null,"completed_at":null,"conversation_id":"conv-q","created_at":"2026-09-15T00:00:03.000Z","delivery":"pending","delivery_verified":1,"id":"turn-u","native_session_id":null,"native_turn_id":null,"origin":"web","queue_class":"user","run_id":null,"start_error":null,"status":"queued"}`
	if got != want {
		t.Fatalf("queued_turn =\n%s\nwant\n%s", got, want)
	}
	if got := jsonText(t, botByID(t, e.state(), queued)["queued_turns"]); got != "["+want+"]" {
		t.Fatalf("queued_turns lists the user lane only: %s", got)
	}
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at, queue_class) VALUES ('turn-u3','conv-q','web','queued','pending','2026-09-15T00:00:05.000Z','user'),('turn-u2','conv-q','web','queued','pending','2026-09-15T00:00:04.000Z','user')")
	bot := botByID(t, e.state(), queued)
	var order []string
	for _, v := range bot["queued_turns"].([]any) {
		order = append(order, v.(map[string]any)["id"].(string))
	}
	if strings.Join(order, ",") != "turn-u,turn-u2,turn-u3" || jsonText(t, bot["queued_turn"]) != want {
		t.Fatalf("order = %v, queued_turn = %v", order, bot["queued_turn"])
	}
	idle := e.bot("p", "nothing-queued")
	if empty := jsonText(t, botByID(t, e.state(), idle)["queued_turns"]); empty != "[]" {
		t.Fatalf("no queued turn = %s", empty)
	}
}

func TestConfigIsReadOncePerStateWhateverTheHostCount(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		e.run(e.bot("p", "cfg"+string(rune('0'+i))))
	}
	e.src.configCalls.Store(0)
	e.state()
	if n := e.src.configCalls.Load(); n != 1 {
		t.Fatalf("config reads per state = %d, want 1", n)
	}
}

func TestStateProjectsAShortNameForLegacyChildrenWithoutRewritingTheDatabase(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET label='智選hub' WHERE id='p'")
	parent := e.bot("p", "parent")
	child := e.bot("p", "legacy")
	e.exec("UPDATE bots SET name='hub-dgs9j9-sheet', managed_by='child', parent_bot_id=?, inject_hooks=0 WHERE id=?", parent, child)
	if got := botByID(t, e.state(), child)["name"]; got != "sheet" {
		t.Fatalf("projected name = %v", got)
	}
	var stored string
	if err := e.store.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(e.ctx, "SELECT name FROM bots WHERE id=?", child)
		if err != nil {
			return err
		}
		defer r.Close()
		r.Next()
		return r.Scan(&stored)
	}); err != nil {
		t.Fatal(err)
	}
	if stored != "hub-dgs9j9-sheet" {
		t.Fatalf("stored name = %s", stored)
	}
}

func TestAChildBotIsAlwaysNullEvenWhenItsKeyIsHit(t *testing.T) {
	e := newEnv(t)
	parent := e.bot("p", "parent")
	child := e.bot("p", "child")
	e.exec("UPDATE bots SET parent_bot_id=?, managed_by='child' WHERE id=?", parent, child)
	until := "2099-01-01T00:00:00.000Z"
	hit := quota.LimitHit{Message: "usage limit", Until: &until}
	e.src.limitHits = map[string]quota.LimitHit{parent: hit, child: hit}
	st := e.state()
	if botByID(t, st, child)["limit_hit"] != nil {
		t.Fatal("a child bot never carries limit_hit")
	}
	got := jsonText(t, botByID(t, st, parent)["limit_hit"])
	if got != `{"bucket":null,"message":"usage limit","until":"2099-01-01T00:00:00.000Z"}` {
		t.Fatalf("top-level limit_hit = %s", got)
	}
}

func TestTheStateDocumentHasRustsFieldSet(t *testing.T) {
	e := newEnv(t)
	bot := e.bot("p", "shape")
	st := e.state()
	top := []string{"cli_updates", "codex_reset", "connected", "daemon_seq", "default_connected", "deploy_wait", "herdr_session", "herdr_updates", "hosts", "identities", "platform", "projects", "restart_batch", "update_chains"}
	if got := strings.Join(keys(st), ","); got != strings.Join(top, ",") {
		t.Fatalf("top keys = %s", got)
	}
	project := st["projects"].([]any)[0].(map[string]any)
	if got := strings.Join(keys(project), ","); got != "bots,deputy,github,handed_off_to,host,id,label,mode,path,role_policy,specialist_dispatch,work_mode,workspace_id" {
		t.Fatalf("project keys = %s", got)
	}
	want := "agent_name,args,asleep,auto_approve,autostart,cluster,create_request_id,cwd,daemon_url_pending,effective_model,effort,env,fast,herdr_session,id,identity,inject_hooks,keep_warm_rounds_left,keep_warm_rounds_max,kind,lamp,limit_hit,live_apply_deferred,managed_by,manager_use,model,name,needs_restart,parent_bot_id,persona,policy_pending,preview,primary,primary_position,project_id,queued_turn,queued_turns,read_mark,role,role_pending,run,runtime_override,runtime_role_policy,scheduled,share_enabled,share_profile,track,turbo,unread"
	if got := strings.Join(keys(botByID(t, st, bot)), ","); got != want {
		t.Fatalf("bot keys =\n%s\nwant\n%s", got, want)
	}
	if project["specialist_dispatch"] != true || jsonText(t, project["role_policy"]) != "{}" {
		t.Fatalf("project defaults = %v %v", project["specialist_dispatch"], project["role_policy"])
	}
	b := botByID(t, st, bot)
	if jsonText(t, b["args"]) != "[]" || jsonText(t, b["env"]) != "{}" || b["agent_name"] != reconcile.AgentName("p", bot) {
		t.Fatalf("bot defaults = %v %v %v", b["args"], b["env"], b["agent_name"])
	}
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func childOf(e *env, parent, name string) string {
	e.t.Helper()
	child := e.bot("p", name)
	e.exec("UPDATE bots SET managed_by='child', parent_bot_id=? WHERE id=?", parent, child)
	return child
}

func pendingOf(t *testing.T, e *env, bot string) (fromState, fromPatch any) {
	t.Helper()
	fromState = botByID(t, e.state(), bot)["daemon_url_pending"]
	payload, ok := Builder{Store: e.store, Sources: e.src}.BotChangedPayload(e.ctx, bot)
	if !ok {
		t.Fatalf("BotChangedPayload(%s) returned false", bot)
	}
	fromPatch = payload["patch"].(map[string]any)["daemon_url_pending"]
	if fromState != fromPatch {
		t.Fatalf("bot %s: full state says %v, bot_changed patch says %v", bot, fromState, fromPatch)
	}
	return fromState, fromPatch
}

func TestAdoptedChildFollowsRemoteParentInjection(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET host='remote' WHERE id='p'")
	parent := e.bot("p", "parent")
	child := childOf(e, parent, "child")
	parentRun := e.run(parent)
	childRun := e.run(child)
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", childRun)

	if got, _ := pendingOf(t, e, child); got != true {
		t.Fatalf("adopted child, parent run not injected: daemon_url_pending = %v, want true", got)
	}
	e.exec("UPDATE runs SET daemon_url_injected=1 WHERE id=?", parentRun)
	if got, _ := pendingOf(t, e, child); got != false {
		t.Fatalf("adopted child, parent run injected: daemon_url_pending = %v, want false", got)
	}
}

func TestAdoptedChildChangesWhenParentRunChanges(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET host='remote' WHERE id='p'")
	parent := e.bot("p", "parent")
	child := childOf(e, parent, "child")
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", e.run(child))
	first := e.run(parent)
	e.exec("UPDATE runs SET daemon_url_injected=1 WHERE id=?", first)
	if got, _ := pendingOf(t, e, child); got != false {
		t.Fatalf("injected first parent run: daemon_url_pending = %v, want false", got)
	}
	e.exec("UPDATE runs SET state='stopped' WHERE id=?", first)
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES ('run-second', ?, 'running', 'idle', 'ws-1', 'pane-second', 'agent', 'test', '2026-09-15T00:00:00.000Z')", parent)
	if got, _ := pendingOf(t, e, child); got != true {
		t.Fatalf("restarted parent with a fresh run: daemon_url_pending = %v, want true", got)
	}
}

func TestAdoptedChildWithoutParentActiveRunIsNotPending(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET host='remote' WHERE id='p'")
	parent := e.bot("p", "parent")
	child := childOf(e, parent, "child")
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", e.run(child))
	if got, _ := pendingOf(t, e, child); got != false {
		t.Fatalf("parent has no active run: daemon_url_pending = %v, want false", got)
	}
	e.exec("UPDATE bots SET deleted_at='2026-09-16T00:00:00.000Z' WHERE id=?", parent)
	if got, _ := pendingOf(t, e, child); got != false {
		t.Fatalf("parent deleted: daemon_url_pending = %v, want false", got)
	}
}

func TestAdoptedChildOfAdoptedParentIsNotPending(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET host='remote' WHERE id='p'")
	parent := e.bot("p", "parent")
	child := childOf(e, parent, "child")
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", e.run(parent))
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", e.run(child))
	if got, _ := pendingOf(t, e, child); got != false {
		t.Fatalf("adopted parent: daemon_url_pending = %v, want false", got)
	}
}

func TestAdoptedTopLevelRemoteBotIsNotPending(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET host='remote' WHERE id='p'")
	bot := e.bot("p", "adopted")
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", e.run(bot))
	if got, _ := pendingOf(t, e, bot); got != false {
		t.Fatalf("adopted top-level remote bot: daemon_url_pending = %v, want false", got)
	}
}

func TestStartedRemoteBotKeepsInjectionRule(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET host='remote' WHERE id='p'")
	bot := e.bot("p", "started")
	run := e.run(bot)
	if got, _ := pendingOf(t, e, bot); got != true {
		t.Fatalf("started remote bot, not injected: daemon_url_pending = %v, want true", got)
	}
	e.exec("UPDATE runs SET daemon_url_injected=1 WHERE id=?", run)
	if got, _ := pendingOf(t, e, bot); got != false {
		t.Fatalf("started remote bot, injected: daemon_url_pending = %v, want false", got)
	}
}

func TestLocalAdoptedChildIsNotPending(t *testing.T) {
	e := newEnv(t)
	parent := e.bot("p", "parent")
	child := childOf(e, parent, "child")
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", e.run(child))
	e.run(parent)
	if got, _ := pendingOf(t, e, child); got != false {
		t.Fatalf("local adopted child: daemon_url_pending = %v, want false", got)
	}
}

func flagsOf(t *testing.T, e *env, bot string) (rolePending, policyPending, urlPending any) {
	t.Helper()
	b := botByID(t, e.state(), bot)
	payload, ok := Builder{Store: e.store, Sources: e.src}.BotChangedPayload(e.ctx, bot)
	if !ok {
		t.Fatalf("BotChangedPayload(%s) returned false", bot)
	}
	patch := payload["patch"].(map[string]any)
	for _, k := range []string{"role_pending", "policy_pending", "daemon_url_pending"} {
		if b[k] != patch[k] {
			t.Fatalf("bot %s %s: full state says %v, bot_changed patch says %v", bot, k, b[k], patch[k])
		}
	}
	return b["role_pending"], b["policy_pending"], b["daemon_url_pending"]
}

func TestAdoptedChildInExpertProjectIsNotPolicyPending(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert', host='remote' WHERE id='p'")
	parent := e.bot("p", "parent")
	child := childOf(e, parent, "child")
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", e.run(child))
	rolePending, policyPending, _ := flagsOf(t, e, child)
	if rolePending != false || policyPending != false {
		t.Fatalf("adopted child, no recorded policy: role_pending=%v policy_pending=%v, want false false", rolePending, policyPending)
	}
}

func TestAdoptedChildWithRoleIsNotPolicyPending(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert', host='remote' WHERE id='p'")
	parent := e.bot("p", "parent")
	child := childOf(e, parent, "child")
	e.exec("UPDATE bots SET role='executor' WHERE id=?", child)
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", e.run(child))
	rolePending, policyPending, _ := flagsOf(t, e, child)
	if rolePending != false || policyPending != false {
		t.Fatalf("adopted child with a role: role_pending=%v policy_pending=%v, want false false", rolePending, policyPending)
	}
}

func TestAdoptedTopLevelBotInExpertProjectStaysPolicyPending(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert', host='remote' WHERE id='p'")
	bot := e.bot("p", "adopted")
	e.exec("UPDATE bots SET role='executor' WHERE id=?", bot)
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", e.run(bot))
	rolePending, policyPending, _ := flagsOf(t, e, bot)
	if rolePending != true || policyPending != true {
		t.Fatalf("adopted top-level bot: role_pending=%v policy_pending=%v, want true true", rolePending, policyPending)
	}
}

func TestAdoptedChildWithRecordedOtherModePolicyStaysPending(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert', host='remote' WHERE id='p'")
	parent := e.bot("p", "parent")
	child := childOf(e, parent, "child")
	e.exec("UPDATE bots SET role='executor' WHERE id=?", child)
	e.exec("UPDATE runs SET adopted=1, runtime_role_policy='p:remote:parent_child:executor' WHERE id=?", e.run(child))
	rolePending, policyPending, _ := flagsOf(t, e, child)
	if rolePending != true || policyPending != true {
		t.Fatalf("adopted child with another mode's policy: role_pending=%v policy_pending=%v, want true true", rolePending, policyPending)
	}
}

func TestAdoptedChildOfDeletedParentWithActiveRunIsNotURLPending(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET host='remote' WHERE id='p'")
	parent := e.bot("p", "parent")
	child := childOf(e, parent, "child")
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", e.run(child))
	e.run(parent)
	e.exec("UPDATE bots SET deleted_at='2026-09-16T00:00:00.000Z' WHERE id=?", parent)
	if _, _, url := flagsOf(t, e, child); url != false {
		t.Fatalf("deleted parent with an active run: daemon_url_pending = %v, want false", url)
	}
}

func TestCyclicParentIDsTerminateWithoutPending(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET host='remote' WHERE id='p'")
	a := e.bot("p", "a")
	b := e.bot("p", "b")
	e.exec("UPDATE bots SET managed_by='child', parent_bot_id=? WHERE id=?", b, a)
	e.exec("UPDATE bots SET managed_by='child', parent_bot_id=? WHERE id=?", a, b)
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", e.run(a))
	e.exec("UPDATE runs SET adopted=1 WHERE id=?", e.run(b))
	for _, bot := range []string{a, b} {
		if _, _, url := flagsOf(t, e, bot); url != false {
			t.Fatalf("cyclic parents, bot %s: daemon_url_pending = %v, want false", bot, url)
		}
	}
	e.exec("UPDATE bots SET parent_bot_id=? WHERE id=?", a, a)
	if _, _, url := flagsOf(t, e, a); url != false {
		t.Fatalf("self parent: daemon_url_pending = %v, want false", url)
	}
}
