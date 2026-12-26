package reconcile

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestD3b2HostReconcileSkipsAPIButReconcilesCLIAndFailsClosedOnReadError(t *testing.T) {
	pe := newPassEnv(t)
	api := pe.bot("d3b2-api", "claude-api", "p-local")
	cli := pe.bot("d3b2-cli", "claude", "p-local")
	pe.exec("INSERT INTO runs(id,bot_id,state,agent_status,herdr_session,started_at) VALUES('d3b2-api-run',?,'running','idle','test',?)", api, db.Now())
	pe.exec("INSERT INTO runs(id,bot_id,state,agent_status,herdr_session,pane_id,started_at) VALUES('d3b2-cli-run',?,'running','idle','test','d3b2-missing',?)", cli, db.Now())
	pe.mustReconcile()
	if pe.runOf(api).State != "running" || pe.runOf(cli).State != "exited" {
		t.Fatal("api skipped, cli reconciled")
	}
	pe.hide("bots")
	err := pe.reconcile()
	pe.unhide("bots")
	if err == nil || pe.runOf(api).State != "running" {
		t.Fatal("an unreadable bot list fails the pass")
	}
}

func TestNr1791UnmappedStartExitsOnlyWhenHerdrConfirmsNoAgents(t *testing.T) {
	pe := newPassEnv(t)
	bot := pe.bot("alfa", "claude", "p-local")
	pe.insertRun(bot, "starting", nil, "")
	pe.herdr.setAgents(agent("unidentified", hPane{id: "unknown-pane", ws: "unknown-workspace", tab: "unknown-tab"}, "idle"))
	pe.mustReconcile()
	if pe.runOf(bot).State != "starting" {
		t.Fatal("missing identity with a possible agent stays unknown")
	}
	pe.herdr.setAgents()
	pe.herdr.fail("agent.list", errors.New("unavailable"))
	if pe.reconcile() == nil || pe.runOf(bot).State != "starting" {
		t.Fatal("RPC failure is not evidence of absence")
	}
	pe.mustReconcile()
	if pe.runOf(bot).State != "exited" {
		t.Fatal("confirmed empty herdr cannot keep a starting zombie")
	}
}

func TestNr1791RenamedRunIgnoresReusedNamesAndProjectLabels(t *testing.T) {
	pe := newPassEnv(t)
	ws, root := pe.herdr.workspace()
	stranger := pe.herdr.tab(ws)
	bot := pe.bot("alfa", "claude", "p-local")
	oldName := agentName("local", bot)
	run := pe.insertRun(bot, "running", &root, oldName)
	pe.exec("UPDATE projects SET label='changed' WHERE id='p-local'")
	pe.exec("UPDATE runs SET native_session_id='sess-root' WHERE id=?", run)
	pe.herdr.setAgents(withSession(agent("renamed", root, "working"), "sess-root"), agent(oldName, stranger, "idle"))
	pe.mustReconcile()
	kept := pe.runOf(bot)
	if kept.ID != run || opt(kept.PaneID) != root.id || opt(kept.AgentName) != "renamed" || len(pe.children()) != 0 {
		t.Fatal("a reused name does not establish parenthood")
	}
}

func TestNr1791ParentClaimDoesNotProveAChildInstance(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	parent := pe.bot("alfa", "claude", "p-local")
	kid, run := pe.child(parent, "kid", "old", root)
	pe.hints.claim(parent, root.id)
	pe.herdr.setAgents(agent("replacement", root, "working"))
	pe.mustReconcile()
	kept := pe.runOf(kid)
	if kept.ID != run || kept.State != "running" || opt(kept.AgentName) != "old" || pe.botRow(kid).DeletedAt != nil {
		t.Fatal("parent claim cannot attach a different child")
	}
	pe.exec("UPDATE runs SET native_session_id='original-instance' WHERE id=?", run)
	pe.herdr.setAgents(withSession(agent("replacement", root, "working"), "different-instance"))
	pe.mustReconcile()
	kept = pe.runOf(kid)
	if kept.ID != run || opt(kept.AgentName) != "old" || opt(kept.NativeSessionID) != "original-instance" || len(pe.children()) != 1 {
		t.Fatal("a different native instance is not the child")
	}
}

func (pe *passEnv) st(agents ...ports.HerdrAgentInfo) *passState {
	return &passState{host: "local", session: "test", client: passClient{h: pe.herdr, fence: ports.HostFence{HostID: "local", Generation: 1}, session: "test"},
		agents: agents, hints: map[string]string{}, claimed: map[string]struct{}{}}
}

func TestNr1791AdoptionReusesNativeIdentityInsteadOfChildNickname(t *testing.T) {
	pe := newPassEnv(t)
	ws, root := pe.herdr.workspace()
	other := pe.herdr.tab(ws)
	parent := pe.bot("alfa", "claude", "p-local")
	kid, run := pe.child(parent, "display-renamed", "old", root)
	pe.exec("UPDATE runs SET state='exited', native_session_id='native-child' WHERE id=?", run)
	pe.exec("INSERT INTO bot_sleeps (bot_id,idle_minutes,slept_at) VALUES (?,90,?)", kid, db.Now())
	a := withSession(agent("renamed", root, "idle"), "native-child")
	par := *pe.botRow(parent)
	id, err := pe.pass.adoptChild(context.Background(), pe.st(), a, "renamed", par, "new-display", "claude")
	if err != nil || id != kid {
		t.Fatal("renaming must reuse the proven native identity", id, err)
	}
	if pe.n64("SELECT COUNT(*) FROM bot_sleeps WHERE bot_id=?", kid) != 0 {
		t.Fatal("adoption clears the sleep marker")
	}
	pe.exec("UPDATE runs SET state='exited' WHERE bot_id=?", kid)
	reused := withSession(agent("renamed", other, "idle"), "another-native")
	id, err = pe.pass.adoptChild(context.Background(), pe.st(), reused, "old", par, "display-renamed", "claude")
	if err != nil || id == kid {
		t.Fatal("reusing a nickname must not inherit an old child", id, err)
	}
}

func TestNr1791ChildRenameWithNativeEvidenceIsIndependentOfClaimedNames(t *testing.T) {
	pe := newPassEnv(t)
	ws, root := pe.herdr.workspace()
	pane := pe.herdr.tab(ws)
	parent := pe.bot("alfa", "claude", "p-local")
	pe.insertRun(parent, "running", &root, "renamed")
	kid, run := pe.child(parent, "kid", "old", pane)
	pe.exec("UPDATE runs SET native_session_id='child-instance' WHERE id=?", run)
	pe.herdr.setAgents(agent("renamed", root, "idle"), withSession(agent("renamed", pane, "working"), "child-instance"))
	pe.mustReconcile()
	kept := pe.runOf(kid)
	if kept.ID != run || opt(kept.AgentName) != "renamed" || kept.AgentStatus != "working" || opt(pe.botRow(kid).ParentBotID) != parent || len(pe.children()) != 1 {
		t.Fatal(kept)
	}
}

func TestNr1791ParentReplacementRequiresExplicitOwnershipAfterParentRename(t *testing.T) {
	pe := newPassEnv(t)
	ws, root := pe.herdr.workspace()
	old := pe.herdr.tab(ws)
	next := pe.herdr.tab(ws)
	parent := pe.bot("alfa", "claude", "p-local")
	parentRun := pe.insertRun(parent, "running", &root, "stale-name")
	pe.exec("UPDATE runs SET terminal_id='term-parent' WHERE id=?", parentRun)
	child, _ := pe.child(parent, "old", "stale-name-old", old)
	pe.herdr.closePane(old.id)
	successor := agent("changed-successor", next, "idle")
	successor.TabID = root.tab
	agents := []ports.HerdrAgentInfo{withTerminal(agent("changed", root, "idle"), "term-parent"), successor}
	for _, c := range []struct {
		owner string
		want  bool
	}{{"", false}, {parent, true}, {"other-bot", false}} {
		st := pe.st(agents...)
		if c.owner != "" {
			st.hints[next.id] = c.owner
		}
		got, err := pe.pass.parentReplacedChild(context.Background(), st, *pe.botRow(child))
		if err != nil || got != c.want {
			t.Fatalf("only the explicit parent ID establishes replacement ownership: %q → %v %v", c.owner, got, err)
		}
	}
}

func TestAnExplicitClaimStillAdoptsANamedChildAfterItsParentHasEnded(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	parent := pe.bot("alfa", "claude", "p-local")
	pe.hints.claim(parent, root.id)
	pe.herdr.setAgents(agent("unrelated-display", root, "idle"))
	pe.mustReconcile()
	kids := pe.children()
	if len(kids) != 1 || opt(kids[0].ParentBotID) != parent || opt(pe.runOf(kids[0].ID).PaneID) != root.id {
		t.Fatal(kids)
	}
	if len(pe.hints.consumed) != 1 {
		t.Fatal("the claim is consumed")
	}
}

func adoptionWaitsForDeleteLock(t *testing.T, projectDeleted bool) {
	pe := newPassEnv(t)
	parentID := pe.bot("adoption-parent", "claude", "p-local")
	par := *pe.botRow(parentID)
	ws, _ := pe.herdr.workspace()
	pane := pe.herdr.tab(ws)
	a := agent("proj-adoption-parent-kid", pane, "idle")
	guard, err := pe.locks.LockBot(context.Background(), parentID)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := pe.pass.adoptChild(context.Background(), pe.st(), a, "proj-adoption-parent-kid", par, "kid", "claude")
		done <- err
	}()
	select {
	case <-done:
		t.Fatal("adoption must share the parent lock instead of inserting a child during delete")
	case <-time.After(50 * time.Millisecond):
	}
	if projectDeleted {
		pe.exec("UPDATE projects SET deleted_at=? WHERE id='p-local'", db.Now())
	} else {
		pe.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), parentID)
	}
	guard.Unlock()
	if err := <-done; err == nil {
		t.Fatal("stale reconciliation state must not resurrect a deleted owner")
	}
	if pe.n64("SELECT COUNT(*) FROM bots WHERE parent_bot_id=?", parentID) != 0 ||
		pe.n64("SELECT COUNT(*) FROM runs WHERE bot_id IN (SELECT id FROM bots WHERE parent_bot_id=?)", parentID) != 0 {
		t.Fatal("deleted parent/project must not acquire an orphan child")
	}
}

func TestChildAdoptionWaitsForParentDeleteLockAndRechecksParentLiveness(t *testing.T) {
	adoptionWaitsForDeleteLock(t, false)
}

func TestChildAdoptionWaitsForProjectDeleteLockAndRechecksProjectLiveness(t *testing.T) {
	adoptionWaitsForDeleteLock(t, true)
}

func TestHostPassSweepsAfterTheLockedPassAndFailsClosed(t *testing.T) {
	pe := newPassEnv(t)
	pe.mustReconcile()
	if pe.runs.swept != 1 {
		t.Fatal("the locked pass sweeps stuck turns")
	}
	if _, err := pe.pass.ReconcileWithoutSweep(context.Background(), "local"); err != nil || pe.runs.swept != 1 {
		t.Fatal("the recheck pass does not sweep")
	}
	if _, err := pe.pass.ReconcileLocked(context.Background(), "nowhere"); err == nil {
		t.Fatal("unknown host")
	}
	pe.herdr.noPanes = true
	if err := pe.reconcile(); err == nil || pe.runs.swept != 1 {
		t.Fatal("a snapshot without panes skips the whole pass")
	}
	var z *HostPass
	if _, err := z.ReconcileWithoutSweep(context.Background(), "local"); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	if _, err := NewHostPass(HostPassDeps{}); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	var _ HostReconciler = pe.pass
}

func (pe *passEnv) registerEndedIdentity(bot string, p hPane) {
	pe.exec("INSERT INTO runs (id,bot_id,state,agent_status,pane_id,herdr_session,native_session_id,started_at,ended_at) VALUES (?,?,'exited','idle',?,'test',?,'2020-01-01T00:00:00Z','2020-01-01T00:01:00Z')",
		db.NewULID(), bot, p.id, p.id)
	pe.bindListedInstances()
}

func (pe *passEnv) bindListedInstances() {
	pe.herdr.mu.Lock()
	for i := range pe.herdr.agents {
		pe.herdr.agents[i] = withSession(pe.herdr.agents[i], pe.herdr.agents[i].PaneID)
	}
	agents := append([]ports.HerdrAgentInfo(nil), pe.herdr.agents...)
	pe.herdr.mu.Unlock()
	for _, a := range agents {
		pe.exec("UPDATE runs SET native_session_id=? WHERE pane_id=? AND herdr_session='test'", a.PaneID, a.PaneID)
	}
}

func TestARunStuckInStoppingIsHealedWhileItsAgentIsListed(t *testing.T) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	pane := pe.herdr.tab(ws)
	bot := pe.bot("alfa", "claude", "p-local")
	name := agentName("local", bot)
	run := pe.insertRun(bot, "stopping", &pane, name)
	pe.herdr.setAgents(agent(name, pane, "idle"))
	pe.mustReconcile()
	if r := pe.runOf(bot); r.ID != run || r.State != "running" {
		t.Fatal(r.State)
	}
	pe.exec("UPDATE runs SET state='stopping' WHERE id=?", run)
	pe.runs.restart = true
	pe.mustReconcile()
	if pe.runOf(bot).State != "stopping" {
		t.Fatal("an open restart keeps its stopping run")
	}
}

func TestCollidingChildNamesAreStoredUnderTheirAgentNameAndNeverAbortThePass(t *testing.T) {
	pe := newPassEnv(t)
	ws, root := pe.herdr.workspace()
	bravoPane := pe.herdr.tab(ws)
	alfaUI, alfaReview, bravoUI := pe.herdr.tab(ws), pe.herdr.tab(ws), pe.herdr.tab(ws)
	alfaUI.tab, alfaReview.tab, bravoUI.tab = root.tab, root.tab, bravoPane.tab
	alfa := pe.bot("alfa", "claude", "p-local")
	bravo := pe.bot("bravo", "claude", "p-local")
	review := pe.bot("review", "claude", "p-local")
	alfaAgent, bravoAgent := agentName("local", alfa), agentName("local", bravo)
	pe.insertRun(alfa, "running", &root, alfaAgent)
	pe.insertRun(bravo, "running", &bravoPane, bravoAgent)
	pe.herdr.setAgents(agent(alfaAgent, root, "idle"), agent(bravoAgent, bravoPane, "idle"), agent(alfaAgent+"-ui", alfaUI, "idle"),
		agent(alfaAgent+"-review", alfaReview, "idle"), agent(bravoAgent+"-ui", bravoUI, "idle"))
	pe.hints.claim(alfa, alfaUI.id)
	pe.hints.claim(alfa, alfaReview.id)
	pe.hints.claim(bravo, bravoUI.id)
	pe.mustReconcile()
	kids := func(parent string) []string {
		return pe.strings("SELECT name FROM bots WHERE parent_bot_id = ? AND managed_by = 'child' AND deleted_at IS NULL ORDER BY name", parent)
	}
	if got := kids(alfa); len(got) != 2 || got[0] != alfaAgent+"-review" || got[1] != "ui" {
		t.Fatal("alfa's `ui` keeps the short name; its `review` yields to the user's bot of that name", got)
	}
	if got := kids(bravo); len(got) != 1 || got[0] != bravoAgent+"-ui" {
		t.Fatal("bravo's `ui` is a different child, stored under its full agent name", got)
	}
	if r := pe.botRow(review); r.ManagedBy != "user" || r.ParentBotID != nil {
		t.Fatal("the user's bot was not touched")
	}
	pe.mustReconcile()
	if len(kids(alfa)) != 2 || len(kids(bravo)) != 1 || pe.n64("SELECT COUNT(*) FROM runs") != 5 {
		t.Fatal("two parents + three children, one run each")
	}
}

func TestAnAdoptedAgentRecordsTheTabItIsIn(t *testing.T) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	pane := pe.herdr.tab(ws)
	bot := pe.bot("alfa", "claude", "p-local")
	pe.herdr.setAgents(agent(agentName("local", bot), pane, "working"))
	pe.registerEndedIdentity(bot, pane)
	pe.exec("INSERT INTO bot_sleeps (bot_id, idle_minutes, slept_at) VALUES (?,90,?)", bot, db.Now())
	pe.mustReconcile()
	r := pe.runOf(bot)
	if r.State != "running" || r.Adopted != 1 || opt(r.PaneID) != pane.id || opt(r.TabID) != pane.tab || r.AgentStatus != "working" {
		t.Fatal(r)
	}
	if opt(r.UpAt) == "" || opt(r.AgentStatusSince) != r.StartedAt || pe.n64("SELECT COUNT(*) FROM bot_sleeps WHERE bot_id=?", bot) != 0 {
		t.Fatal("adoption stamps the status time and clears the sleep marker")
	}
	if pe.n64("SELECT COUNT(*) FROM projects WHERE id='p-local' AND workspace_id=?", ws) != 1 {
		t.Fatal("the project learns its workspace")
	}
}

func TestAnIsolatedInstanceRefusesToAdoptAnExistingPane(t *testing.T) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	pane := pe.herdr.tab(ws)
	bot := pe.bot("alfa", "claude", "p-local")
	pe.herdr.setAgents(agent(agentName("local", bot), pane, "working"))
	pe.registerEndedIdentity(bot, pane)
	pe.hosts.isolated = true
	pe.rebuild()
	pe.mustReconcile()
	if pe.runOf(bot).State != "exited" {
		t.Fatal("隔離實例不該把正式 daemon 的 pane 收編成自己的 run")
	}
	pe.hosts.isolated = false
	pe.rebuild()
	pe.mustReconcile()
	if pe.runOf(bot).Adopted != 1 {
		t.Fatal("正式實例照舊收編")
	}
}

func TestAnAgentThatLeftWhileReconcileWaitedForTheLockIsNotAdopted(t *testing.T) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	pane := pe.herdr.tab(ws)
	bot := pe.bot("alfa", "claude", "p-local")
	name := agentName("local", bot)
	run := pe.insertRun(bot, "running", &pane, name)
	pe.herdr.setAgents(agent(name, pane, "idle"))
	guard, err := pe.locks.LockBot(context.Background(), bot)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- pe.reconcile() }()
	eventually(t, "reconcile listed the agents", func() bool { return pe.herdr.called("agent.list") > 0 })
	time.Sleep(50 * time.Millisecond)
	pe.herdr.setAgents()
	pe.herdr.closePane(pane.id)
	pe.exec("UPDATE runs SET state='stopped', ended_at=? WHERE id=?", db.Now(), run)
	guard.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if pe.activeRunID(bot) != "" {
		t.Fatal("reconcile adopted the agent that had just been stopped")
	}
}

func (pe *passEnv) raceBehindLock(bot string, during func()) {
	pe.t.Helper()
	guard, err := pe.locks.LockBot(context.Background(), bot)
	if err != nil {
		pe.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- pe.reconcile() }()
	eventually(pe.t, "reconcile listed the agents", func() bool { return pe.herdr.called("agent.list") > 0 })
	time.Sleep(50 * time.Millisecond)
	during()
	guard.Unlock()
	if err := <-done; err != nil {
		pe.t.Fatal(err)
	}
}

func TestAStaleAgentListDoesNotRollARunsStatusBack(t *testing.T) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	pane := pe.herdr.tab(ws)
	bot := pe.bot("alfa", "claude", "p-local")
	name := agentName("local", bot)
	pe.insertRun(bot, "running", &pane, name)
	pe.herdr.setAgents(agent(name, pane, "idle"))
	pe.raceBehindLock(bot, func() {
		pe.herdr.setAgents(agent(name, pane, "working"))
		pe.exec("UPDATE runs SET agent_status='working' WHERE bot_id=?", bot)
	})
	if pe.runOf(bot).AgentStatus != "working" {
		t.Fatal("the reconcile asked herdr again instead of trusting its stale list")
	}
}

func TestAStaleAgentListDoesNotMoveAFreshRunBackToTheOldPane(t *testing.T) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	old := pe.herdr.tab(ws)
	bot := pe.bot("alfa", "claude", "p-local")
	name := agentName("local", bot)
	oldRun := pe.insertRun(bot, "running", &old, name)
	pe.herdr.setAgents(agent(name, old, "idle"))
	var newRun string
	var fresh hPane
	pe.raceBehindLock(bot, func() {
		pe.herdr.closePane(old.id)
		pe.exec("UPDATE runs SET state='stopped', ended_at=? WHERE id=?", db.Now(), oldRun)
		fresh = pe.herdr.tab(ws)
		newRun = pe.insertRun(bot, "running", &fresh, name)
		pe.herdr.setAgents(agent(name, fresh, "idle"))
	})
	r := pe.runOf(bot)
	if r.ID != newRun || r.State != "running" || opt(r.PaneID) != fresh.id {
		t.Fatal("the new run was moved onto the closed pane")
	}
}

func freshRunSurvivesUnconfirmedAgent(t *testing.T, staleOld bool) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	old := pe.herdr.tab(ws)
	bot := pe.bot("alfa", "claude", "p-local")
	name := agentName("local", bot)
	oldRun := pe.insertRun(bot, "running", &old, name)
	pe.herdr.setAgents(agent(name, old, "idle"))
	var newRun string
	var fresh hPane
	pe.raceBehindLock(bot, func() {
		pe.herdr.closePane(old.id)
		pe.exec("UPDATE runs SET state='stopped', ended_at=? WHERE id=?", db.Now(), oldRun)
		fresh = pe.herdr.tab(ws)
		newRun = pe.insertRun(bot, "running", &fresh, name)
		pe.herdr.setAgents(agent("", fresh, "idle"))
		if staleOld {
			pe.herdr.mu.Lock()
			pe.herdr.stale = map[string]ports.HerdrAgentInfo{name: agent(name, old, "idle")}
			pe.herdr.mu.Unlock()
		}
	})
	r := pe.runOf(bot)
	if r.ID != newRun || r.State != "running" || opt(r.PaneID) != fresh.id {
		t.Fatal("the fresh run was moved off its pane or marked exited")
	}
	if !pe.herdr.hasPane(fresh.id) {
		t.Fatal("the orphan sweep closed the pane the restart had just opened")
	}
	if rn, ok := pe.herdr.firstRename(); !ok || rn != [2]string{fresh.id, name} {
		t.Fatal("the cleared name is put back", rn)
	}
}

func TestAFreshRunSurvivesWhenAgentGetSaysNotFound(t *testing.T) {
	freshRunSurvivesUnconfirmedAgent(t, false)
}

func TestAFreshRunSurvivesWhenAgentGetStillPointsAtTheClosedPane(t *testing.T) {
	freshRunSurvivesUnconfirmedAgent(t, true)
}

func TestARunWhoseAgentLostItsNameIsKeptAndRenamed(t *testing.T) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	pane := pe.herdr.tab(ws)
	bot := pe.bot("alfa", "claude", "p-local")
	name := agentName("local", bot)
	run := pe.insertRun(bot, "starting", &pane, name)
	pe.exec("UPDATE runs SET agent_status='unknown' WHERE id=?", run)
	pe.herdr.setAgents(agent("", pane, "idle"))
	pe.mustReconcile()
	r := pe.runOf(bot)
	if r.ID != run || r.State != "running" || r.AgentStatus != "idle" || opt(r.PaneID) != pane.id {
		t.Fatal("the run was marked exited over a lost name", r.State, r.AgentStatus)
	}
	if rn, ok := pe.herdr.firstRename(); !ok || rn != [2]string{pane.id, name} {
		t.Fatal("the name is put back")
	}
	if pe.herdr.agents[0].Name != name || !pe.herdr.hasPane(pane.id) {
		t.Fatal("herdr knows the agent by name again; the pane was not swept")
	}
}

func (pe *passEnv) markExited(run, reason string) {
	pe.exec("UPDATE runs SET state='exited', exit_reason=?, ended_at=? WHERE id=?", reason, db.Now(), run)
}

func (pe *passEnv) retired(bot string) bool { return pe.botRow(bot).DeletedAt != nil }

func (pe *passEnv) why(bot string) string {
	pe.retire.mu.Lock()
	defer pe.retire.mu.Unlock()
	return pe.retire.why[bot]
}

func (pe *passEnv) kidOf(parent, suffix string) (string, string, hPane) {
	ws := "wk"
	if len(pe.herdr.panes) > 0 {
		ws = pe.herdr.panes[0].ws
	} else {
		ws, _ = pe.herdr.workspace()
	}
	p := pe.herdr.tab(ws)
	kid, run := pe.child(parent, suffix, agentName("local", parent)+"-"+suffix, p)
	return kid, run, p
}

func TestAChildWhosePaneClosedBeforeTheReconcileIsRetired(t *testing.T) {
	pe := newPassEnv(t)
	parent := pe.bot("alfa", "claude", "p-local")
	kid, run, p := pe.kidOf(parent, "kid")
	pe.herdr.closePane(p.id)
	pe.markExited(run, "pane exited")
	pe.mustReconcile()
	if !pe.retired(kid) || pe.why(kid) != whyRunAlreadyEnded {
		t.Fatal("a child whose pane was closed must leave the sidebar", pe.why(kid))
	}
}

func TestAChildWhoseAgentVanishedFromALivePaneIsRetiredAsAgentGone(t *testing.T) {
	pe := newPassEnv(t)
	parent := pe.bot("alfa", "claude", "p-local")
	kid, run, _ := pe.kidOf(parent, "kid")
	pe.mustReconcile()
	if !pe.retired(kid) || pe.why(kid) != whyAgentGone {
		t.Fatal(pe.why(kid))
	}
	if r := pe.runOf(kid); r.ID != run || r.State != "exited" || opt(r.ExitReason) != reasonAgentGone {
		t.Fatal(r.State, opt(r.ExitReason))
	}
}

func TestAParentReplacingAMissingChildIsRecordedAsDeliberate(t *testing.T) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	parentPane, oldPane, successor := pe.herdr.tab(ws), pe.herdr.tab(ws), pe.herdr.tab(ws)
	parent := pe.bot("alfa", "claude", "p-local")
	parentAgent := agentName("local", parent)
	pe.insertRun(parent, "running", &parentPane, parentAgent)
	oldChild, _ := pe.child(parent, "old-codex", parentAgent+"-codex", oldPane)
	pe.hints.claim(parent, successor.id)
	pe.herdr.closePane(oldPane.id)
	pe.herdr.setAgents(agent(parentAgent, parentPane, "working"), agent(parentAgent+"-opus", successor, "working"))
	pe.mustReconcile()
	if !pe.retired(oldChild) || pe.why(oldChild) != whyParentReplaced {
		t.Fatal(pe.why(oldChild))
	}
	if got := pe.strings("SELECT parent_bot_id FROM bots WHERE managed_by='child' AND deleted_at IS NULL AND name='opus'"); len(got) != 1 || got[0] != parent {
		t.Fatal("the successor is adopted under the still-live parent", got)
	}
}

func TestChildrenAreKeptWhileHerdrMaintenanceIsOpen(t *testing.T) {
	pe := newPassEnv(t)
	parent := pe.bot("alfa", "claude", "p-local")
	k1, r1, p1 := pe.kidOf(parent, "k1")
	k2, r2, p2 := pe.kidOf(parent, "k2")
	pe.herdr.closePane(p1.id)
	pe.herdr.closePane(p2.id)
	pe.markExited(r2, "pane exited")
	pe.retire.maintenance = true
	pe.mustReconcile()
	for _, c := range [][2]string{{k1, r1}, {k2, r2}} {
		if pe.retired(c[0]) || pe.runOf(c[0]).State != "exited" {
			t.Fatal("maintenance keeps the child; the run still ends")
		}
	}
	pe.retire.maintenance = false
	pe.mustReconcile()
	if !pe.retired(k1) || !pe.retired(k2) {
		t.Fatal("expired window: normal rule again")
	}
}

func TestAnUnreadableMaintenanceStateNeverRetiresAChild(t *testing.T) {
	pe := newPassEnv(t)
	parent := pe.bot("alfa", "claude", "p-local")
	k1, r1, p1 := pe.kidOf(parent, "k1")
	k2, r2, p2 := pe.kidOf(parent, "k2")
	pe.herdr.closePane(p1.id)
	pe.herdr.closePane(p2.id)
	pe.markExited(r2, "pane exited")
	pe.retire.maintErr = errInjected
	pe.mustReconcile()
	if pe.retired(k1) || pe.retired(k2) || pe.runOf(k1).ID != r1 || pe.runOf(k1).State != "exited" || pe.defers.count() == 0 {
		t.Fatal("讀不到維護狀態：這一輪留著，run 照樣結束，排下一輪")
	}
	pe.retire.maintErr = nil
	pe.retire.maintenance = true
	pe.mustReconcile()
	if pe.retired(k1) || pe.retired(k2) {
		t.Fatal("還在維護：留著")
	}
	pe.retire.maintenance = false
	pe.retire.maintErr = errInjected
	pe.mustReconcile()
	if pe.retired(k1) || pe.retired(k2) {
		t.Fatal("沒有 active run 也不因為讀不到而退休")
	}
	pe.retire.maintErr = nil
	pe.mustReconcile()
	if !pe.retired(k1) || !pe.retired(k2) {
		t.Fatal("確定沒在維護：延後的那一輪照原規則退休")
	}
}

func TestAChildKeptByARetirementGuardIsNotRetiredAndARefusalIsTheRetirersCall(t *testing.T) {
	pe := newPassEnv(t)
	parent := pe.bot("agm-build", "claude", "p-local")
	user := pe.bot("alfa", "claude", "p-local")
	agmKid, agmRun, pa := pe.kidOf(parent, "k-agm")
	userKid, _, pu := pe.kidOf(user, "k-user")
	guarded, _, pg := pe.kidOf(user, "k-guard")
	pe.herdr.closePane(pa.id)
	pe.herdr.closePane(pu.id)
	pe.herdr.closePane(pg.id)
	pe.retire.refuse[agmKid] = true
	pe.retire.block[guarded] = "restart_hold"
	pe.mustReconcile()
	if pe.retired(agmKid) || !pe.retired(userKid) || pe.retired(guarded) || pe.runOf(agmKid).ID != agmRun || pe.runOf(agmKid).State != "exited" {
		t.Fatal("擋的只有軟刪：run 照樣收掉")
	}
	pe.retire.blockErr = errInjected
	delete(pe.retire.block, guarded)
	pe.mustReconcile()
	if pe.retired(guarded) {
		t.Fatal("unreadable guards keep the child")
	}
}

func TestAChildWhoseRunExitWasNotRecordedIsNotRetired(t *testing.T) {
	pe := newPassEnv(t)
	parent := pe.bot("alfa", "claude", "p-local")
	kid, run, p := pe.kidOf(parent, "kid")
	pe.herdr.closePane(p.id)
	pe.runs.notRecord = true
	pe.mustReconcile()
	if pe.runOf(kid).State != "running" || pe.retired(kid) || pe.defers.count() != 1 {
		t.Fatal("run 還活著就不退休")
	}
	pe.runs.notRecord = false
	pe.mustReconcile()
	if !pe.retired(kid) || pe.runOf(kid).ID != run {
		t.Fatal("結束寫進去之後照原規則退休")
	}
}

func TestAChildWhoseRunEndedButWhoseAgentIsStillListedIsKept(t *testing.T) {
	pe := newPassEnv(t)
	parent := pe.bot("alfa", "claude", "p-local")
	kid, run, p := pe.kidOf(parent, "kid")
	pe.herdr.setAgents(agent(agentName("local", parent)+"-kid", p, "idle"))
	pe.markExited(run, "pane exited")
	pe.bindListedInstances()
	pe.mustReconcile()
	if pe.retired(kid) || pe.runOf(kid).State != "running" {
		t.Fatal("the agent is still there, so the child is not retired and gets a run again")
	}
}

func withCwd(a ports.HerdrAgentInfo, cwd string) ports.HerdrAgentInfo {
	a.Cwd = &cwd
	return a
}

func TestAnAdoptedChildRecordsThePaneCwdAndAReuseFollowsItsCurrentCwd(t *testing.T) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	pane := pe.herdr.tab(ws)
	parent := pe.bot("alfa", "claude", "p-local")
	par := *pe.botRow(parent)
	first := withCwd(withSession(agent("alfa-kid", pane, "idle"), "native-kid"), "/repo/start")
	kid, err := pe.pass.adoptChild(context.Background(), pe.st(), first, "alfa-kid", par, "kid", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if got := opt(pe.botRow(kid).Cwd); got != "/repo/start" {
		t.Fatal("a new child takes the pane's cwd", got)
	}
	pe.exec("UPDATE runs SET state='exited' WHERE bot_id=?", kid)
	moved := withCwd(first, "/repo/moved")
	again, err := pe.pass.adoptChild(context.Background(), pe.st(), moved, "alfa-kid", par, "kid", "claude")
	if err != nil || again != kid {
		t.Fatal("the native identity is reused", again, err)
	}
	if got := opt(pe.botRow(kid).Cwd); got != "/repo/moved" {
		t.Fatal("a reused child follows the pane's current cwd", got)
	}
	pe.exec("UPDATE runs SET state='exited' WHERE bot_id=?", kid)
	unknown := first
	unknown.Cwd = nil
	if _, err := pe.pass.adoptChild(context.Background(), pe.st(), unknown, "alfa-kid", par, "kid", "claude"); err != nil {
		t.Fatal(err)
	}
	if got := opt(pe.botRow(kid).Cwd); got != "/repo/moved" {
		t.Fatal("an unknown cwd keeps the last one", got)
	}
}

func TestAStrangerAdoptedThroughThePassCarriesItsCwd(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	parent := pe.bot("alfa", "claude", "p-local")
	pe.hints.claim(parent, root.id)
	pe.herdr.setAgents(withCwd(agent("unrelated-display", root, "idle"), "/tmp/p"))
	pe.mustReconcile()
	kids := pe.children()
	if len(kids) != 1 || opt(kids[0].Cwd) != "/tmp/p" {
		t.Fatal(kids)
	}
}

func TestChildAdoptionRollsBackWhenRunInsertFails(t *testing.T) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	a := agent("parent-kid", pe.herdr.tab(ws), "idle")
	par := *pe.botRow(pe.bot("parent", "claude", "p-local"))
	if _, err := pe.raw.Exec("CREATE TRIGGER reject_run BEFORE INSERT ON runs BEGIN SELECT RAISE(ABORT,'reject run'); END"); err != nil {
		t.Fatal(err)
	}
	adopt := func() error {
		_, err := pe.pass.adoptChild(context.Background(), pe.st(), a, "parent-kid", par, "kid", "claude")
		return err
	}
	if err := adopt(); err == nil || pe.n64("SELECT count(*) FROM bots WHERE parent_bot_id=?", par.ID) != 0 {
		t.Fatal("partial adoption", err)
	}
	if _, err := pe.raw.Exec("DROP TRIGGER reject_run"); err != nil {
		t.Fatal(err)
	}
	if err := adopt(); err != nil {
		t.Fatal(err)
	}
}
