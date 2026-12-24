package reconcile

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type paneCover map[string]bool

func (c paneCover) CoversAgent(a ports.HerdrAgentInfo) bool { return c[a.PaneID] }

func (pe *passEnv) liveParent(name string) (string, string, hPane) {
	pe.t.Helper()
	ws, root := pe.herdr.workspace()
	_ = ws
	bot := pe.bot(name, "claude", "p-local")
	an := agentName("local", bot)
	pe.insertRun(bot, "running", &root, an)
	return bot, an, root
}

func (pe *passEnv) renameCount() int {
	pe.herdr.mu.Lock()
	defer pe.herdr.mu.Unlock()
	return len(pe.herdr.renames)
}

func TestGuardSeveralAgentsMatchingOneRunAreAllClaimedAndSkipped(t *testing.T) {
	pe := newPassEnv(t)
	bot, an, root := pe.liveParent("alfa")
	other, otherAgent, otherRoot := pe.liveParent("bravo")
	twin := pe.herdr.tab(root.ws)
	run := pe.runOf(bot).ID
	pe.exec("UPDATE runs SET terminal_id='term-alfa' WHERE id=?", run)
	term := "term-alfa"
	a1, a2 := agent(an, root, "working"), agent(an, twin, "working")
	a1.TerminalID, a2.TerminalID = &term, &term
	pe.herdr.setAgents(a1, a2, agent(otherAgent, otherRoot, "idle"))
	pe.hints.claim(other, twin.id)
	pe.mustReconcile()
	r := pe.runOf(bot)
	if r.ID != run || r.State != "running" || opt(r.PaneID) != root.id || r.AgentStatus != "idle" {
		t.Fatal("同一個 run 對到多顆 agent：不挑一顆，也不當作不見", r.State, opt(r.PaneID), r.AgentStatus)
	}
	if len(pe.children()) != 0 {
		t.Fatal("被佔用標記的 pane 不能被別的 parent 認領成 child")
	}
}

func TestGuardAnOccupiedPaneIsNotRenamedOrTaken(t *testing.T) {
	pe := newPassEnv(t)
	parent, an, root := pe.liveParent("alfa")
	kidPane := pe.herdr.tab(root.ws)
	kid, run := pe.child(parent, "kid", an+"-kid", kidPane)
	pe.herdr.setAgents(agent(an, root, "idle"), agent("", kidPane, "idle"))
	pe.hints.claim(parent, kidPane.id)
	pe.mustReconcile()
	if pe.renameCount() != 0 || len(pe.children()) != 1 || pe.runOf(kid).ID != run {
		t.Fatal("已有 active run 的 pane 不改名、不搶", pe.renameCount(), len(pe.children()))
	}
}

func TestGuardAgentsInsideAHandoffFootprintAreNotAdopted(t *testing.T) {
	pe := newPassEnv(t)
	parent, an, root := pe.liveParent("alfa")
	named, unnamed := pe.herdr.tab(root.ws), pe.herdr.tab(root.ws)
	pe.herdr.setAgents(agent(an, root, "idle"), agent(an+"-kid", named, "idle"), agent("", unnamed, "idle"))
	pe.hints.claim(parent, named.id)
	pe.hints.claim(parent, unnamed.id)
	pe.survey.cover = paneCover{named.id: true, unnamed.id: true}
	pe.mustReconcile()
	if len(pe.children()) != 0 || pe.renameCount() != 0 {
		t.Fatal("交接足跡內的 agent 不認領也不改名")
	}
	pe.survey.cover = nil
	pe.mustReconcile()
	if len(pe.children()) != 2 {
		t.Fatal("足跡外照常認領", len(pe.children()))
	}
}

func TestGuardAnUnreadableSpawnHintStoreAdoptsNothingThisPass(t *testing.T) {
	pe := newPassEnv(t)
	parent, an, root := pe.liveParent("alfa")
	named, unnamed := pe.herdr.tab(root.ws), pe.herdr.tab(root.ws)
	pe.herdr.setAgents(agent(an, root, "idle"), agent(an+"-kid", named, "idle"), agent("", unnamed, "idle"))
	pe.hints.claim(parent, named.id)
	pe.hints.claim(parent, unnamed.id)
	pe.hints.err = errInjected
	pe.mustReconcile()
	if len(pe.children()) != 0 || pe.renameCount() != 0 || pe.defers.count() != 1 {
		t.Fatal("讀不到 spawn hint：整輪不認領、不改名，排下一輪", len(pe.children()), pe.renameCount(), pe.defers.count())
	}
	pe.hints.err = nil
	pe.mustReconcile()
	if len(pe.children()) != 2 {
		t.Fatal("讀得到之後照常認領")
	}
}

func TestGuardAChildWithAnActiveRunRefusesAnotherAdoption(t *testing.T) {
	pe := newPassEnv(t)
	parent, an, root := pe.liveParent("alfa")
	kidPane, elsewhere := pe.herdr.tab(root.ws), pe.herdr.tab(root.ws)
	kid, run := pe.child(parent, "kid", an+"-kid", kidPane)
	pe.exec("UPDATE runs SET native_session_id='native-kid' WHERE id=?", run)
	a := withSession(agent(an+"-kid", elsewhere, "idle"), "native-kid")
	_, err := pe.pass.adoptChild(context.Background(), pe.st(), a, an+"-kid", *pe.botRow(parent), "kid", "claude")
	if err == nil || !strings.Contains(err.Error(), "still has active run") {
		t.Fatal("同一個 native identity 的 child 還有 active run：拒絕", err)
	}
	if pe.n64("SELECT COUNT(*) FROM runs WHERE bot_id=?", kid) != 1 || len(pe.children()) != 1 {
		t.Fatal("不多開 run、不多開 child")
	}
}

func TestGuardSeveralChildrenWithOneNativeSessionRefuseAdoption(t *testing.T) {
	pe := newPassEnv(t)
	parent, an, root := pe.liveParent("alfa")
	p1, p2, p3 := pe.herdr.tab(root.ws), pe.herdr.tab(root.ws), pe.herdr.tab(root.ws)
	for _, c := range []struct {
		name string
		p    hPane
	}{{"one", p1}, {"two", p2}} {
		_, run := pe.child(parent, c.name, an+"-"+c.name, c.p)
		pe.exec("UPDATE runs SET state='exited', native_session_id='shared-native' WHERE id=?", run)
	}
	a := withSession(agent(an+"-three", p3, "idle"), "shared-native")
	_, err := pe.pass.adoptChild(context.Background(), pe.st(), a, an+"-three", *pe.botRow(parent), "three", "claude")
	if err == nil || err.Error() != msgAmbiguousNative {
		t.Fatal("同一個 native session 對到多顆 child：拒絕", err)
	}
	if len(pe.children()) != 2 || pe.n64("SELECT COUNT(*) FROM runs WHERE pane_id=?", p3.id) != 0 {
		t.Fatal("不新增 child 也不掛 run")
	}
}

func TestGuardOnlyAnUnnamedNonChildRunOrAHintedStrangerIsRenamed(t *testing.T) {
	pe := newPassEnv(t)
	parent, an, root := pe.liveParent("alfa")
	childPane, stranger, named := pe.herdr.tab(root.ws), pe.herdr.tab(root.ws), pe.herdr.tab(root.ws)
	kid, _ := pe.child(parent, "kid", an+"-kid", childPane)
	pe.exec("UPDATE runs SET terminal_id='term-kid' WHERE bot_id=?", kid)
	lost := agent("", childPane, "idle")
	term := "term-kid"
	lost.TerminalID = &term
	user := pe.bot("bravo", "claude", "p-local")
	userPane := pe.herdr.tab(root.ws)
	pe.insertRun(user, "running", &userPane, agentName("local", user))
	pe.exec("UPDATE runs SET native_session_id='sess-user' WHERE bot_id=?", user)
	pe.herdr.setAgents(agent(an, root, "idle"), lost, agent("", stranger, "idle"), agent("someone", named, "idle"), withSession(agent("renamed-by-user", userPane, "idle"), "sess-user"))
	pe.mustReconcile()
	if pe.renameCount() != 0 {
		t.Fatal("child 的無名 agent、沒有 hint 的陌生 agent、herdr 已有名字的 agent 都不改名", pe.herdr.renames)
	}
	if pe.runOf(kid).State != "running" {
		t.Fatal("the child keeps its run")
	}
	pe.herdr.setAgents(agent(an, root, "idle"), lost, agent("", stranger, "idle"), agent("someone", named, "idle"), agent("", userPane, "idle"))
	pe.hints.claim(parent, stranger.id)
	pe.hints.claim(parent, named.id)
	pe.mustReconcile()
	got := map[string]string{}
	pe.herdr.mu.Lock()
	for _, r := range pe.herdr.renames {
		got[r[0]] = r[1]
	}
	pe.herdr.mu.Unlock()
	if len(got) != 2 || got[userPane.id] != "renamed-by-user" || !strings.HasPrefix(got[stranger.id], an+"-") {
		t.Fatal("只有使用者 bot 的無名 agent 與有 hint 的陌生 agent 會改名", got)
	}
	if kids := pe.strings("SELECT name FROM bots WHERE managed_by='child' AND deleted_at IS NULL AND name='someone'"); len(kids) != 1 {
		t.Fatal("有 hint 的具名 agent 照原名認領，不改名", kids)
	}
}

func TestGuardARenameLongerThanTheHerdrLimitIsNotAttempted(t *testing.T) {
	pe := newPassEnv(t)
	parent, _, root := pe.liveParent("alfa")
	long := strings.Repeat("p", herdrNameMax-1)
	pe.exec("UPDATE runs SET agent_name=? WHERE bot_id=?", long, parent)
	stranger := pe.herdr.tab(root.ws)
	stranger.id = root.ws + ":p-very-long-pane-identifier"
	pe.herdr.mu.Lock()
	pe.herdr.panes = append(pe.herdr.panes, stranger)
	pe.herdr.procs[stranger.id] = []ports.HerdrProcessInfo{{PID: i64p(7), Argv: []string{"claude", "--name", long + "-toolong"}}}
	pe.herdr.mu.Unlock()
	pe.herdr.setAgents(agent(long, root, "idle"), agent("", stranger, "idle"))
	pe.hints.claim(parent, stranger.id)
	pe.mustReconcile()
	pe.herdr.mu.Lock()
	renames := append([][2]string(nil), pe.herdr.renames...)
	pe.herdr.mu.Unlock()
	for _, r := range renames {
		if len(r[1]) > herdrNameMax {
			t.Fatal("超過 herdr 名字上限的改名不送", r)
		}
		if r[0] == stranger.id {
			t.Fatal("放不下字尾就不改名", r)
		}
	}
	if len(pe.children()) != 0 {
		t.Fatal("改不了名就不認領")
	}
}
