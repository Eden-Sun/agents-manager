package reconcile

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func (h *passHerdr) split(p hPane) hPane {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.n++
	q := hPane{id: fmt.Sprintf("%s:p%d", p.ws, h.n), ws: p.ws, tab: p.tab}
	h.panes = append(h.panes, q)
	return q
}

func (h *passHerdr) argv(pane string, pid int64, argv ...string) {
	h.mu.Lock()
	h.procs[pane] = []ports.HerdrProcessInfo{{PID: &pid, Argv: append([]string(nil), argv...)}}
	h.mu.Unlock()
}

func (h *passHerdr) push(a ...ports.HerdrAgentInfo) {
	h.mu.Lock()
	h.agents = append(h.agents, a...)
	h.mu.Unlock()
}

func (h *passHerdr) renamed() [][2]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([][2]string(nil), h.renames...)
}

func kinded(a ports.HerdrAgentInfo, kind string) ports.HerdrAgentInfo {
	a.Kind = kind
	return a
}

func withTerminal(a ports.HerdrAgentInfo, terminal string) ports.HerdrAgentInfo {
	a.TerminalID = &terminal
	return a
}

func (pe *passEnv) parentAt(name string, root hPane) (string, string) {
	pe.t.Helper()
	id := pe.bot(name, "claude", "p-local")
	agentName := agentName("local", id)
	pe.insertRun(id, "running", &root, agentName)
	return id, agentName
}

func (pe *passEnv) bindListed() {
	pe.t.Helper()
	pe.herdr.mu.Lock()
	var panes []string
	for i := range pe.herdr.agents {
		pe.herdr.agents[i] = withSession(pe.herdr.agents[i], pe.herdr.agents[i].PaneID)
		panes = append(panes, pe.herdr.agents[i].PaneID)
	}
	pe.herdr.mu.Unlock()
	for _, p := range panes {
		pe.exec("UPDATE runs SET native_session_id=? WHERE pane_id=? AND herdr_session='test'", p, p)
	}
}

func (pe *passEnv) kidsOf(parent string) []db.Bot {
	pe.t.Helper()
	var out []db.Bot
	for _, id := range pe.strings("SELECT id FROM bots WHERE parent_bot_id=? AND deleted_at IS NULL ORDER BY name", parent) {
		out = append(out, *pe.botRow(id))
	}
	return out
}

func (pe *passEnv) kidNames() []string {
	pe.t.Helper()
	return pe.strings("SELECT name FROM bots WHERE parent_bot_id IS NOT NULL ORDER BY name")
}

func (pe *passEnv) kidNamed(name string) db.Bot {
	pe.t.Helper()
	ids := pe.strings("SELECT id FROM bots WHERE name=? AND parent_bot_id IS NOT NULL", name)
	if len(ids) != 1 {
		pe.t.Fatalf("child %s adopted: %v", name, pe.kidNames())
	}
	return *pe.botRow(ids[0])
}

func (pe *passEnv) client() passClient { return pe.st().client }

func TestASpawnedChildIsAdoptedWithTheModelItsArgvNames(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	kidPane := pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("alfa", root)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent(parentAgent+"-lastq", kidPane, "idle"))
	pe.herdr.argv(root.id, 1, "claude", "--dangerously-skip-permissions", "--model", "haiku")
	pe.herdr.argv(kidPane.id, 2, "claude", "--dangerously-skip-permissions", "--model", "opus", "--effort", "high")
	pe.hints.claim(parent, kidPane.id)
	pe.mustReconcile()
	kids := pe.kidsOf(parent)
	if len(kids) != 1 {
		t.Fatal("the child was adopted", kids)
	}
	kid := kids[0]
	if kid.Name != "lastq" || opt(kid.Model) != "opus" || opt(kid.Effort) != "high" || kid.InjectHooks != 0 {
		t.Fatalf("read off argv, still no hooks: %+v", kid)
	}
	if pe.botRow(parent).Model != nil {
		t.Fatal("a user bot's model is configuration, never scraped from its process")
	}
	pe.exec("UPDATE bots SET model='sonnet' WHERE id=?", kid.ID)
	pe.mustReconcile()
	if opt(pe.botRow(kid.ID).Model) != "sonnet" {
		t.Fatal("a recorded model is not overwritten")
	}
}

func TestAnAgyChildRunRecordsTheModelItsArgvNamesAsItsRuntimeModel(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	kidPane := pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("alfa", root)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), kinded(agent(parentAgent+"-a1", kidPane, "idle"), "agy"))
	pe.herdr.argv(root.id, 1, "claude", "--model", "haiku")
	pe.herdr.argv(kidPane.id, 2, "agy", "--dangerously-skip-permissions", "--model", "gemini-3.8-flash-medium")
	pe.hints.claim(parent, kidPane.id)
	pe.mustReconcile()
	kid := pe.kidsOf(parent)[0]
	if kid.Kind != "agy" || opt(kid.Model) != "gemini-3.8-flash-medium" {
		t.Fatalf("%+v", kid)
	}
	run := pe.runOf(kid.ID)
	if opt(run.RuntimeModel) != "gemini-3.8-flash-medium" {
		t.Fatal("run 也記 argv 的模型")
	}
	pe.exec("UPDATE runs SET runtime_model='gemini-3.1-pro-high' WHERE id=?", run.ID)
	pe.mustReconcile()
	if opt(pe.runOf(kid.ID).RuntimeModel) != "gemini-3.1-pro-high" {
		t.Fatal("只補空的")
	}
}

func TestACodexChildOfAClaudeParentDoesNotInheritItsIdentity(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	codexPane, claudePane := pe.herdr.split(root), pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("alfa", root)
	pe.exec("UPDATE bots SET identity='cc1' WHERE id=?", parent)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), kinded(agent(parentAgent+"-rtsp", codexPane, "idle"), "codex"), agent(parentAgent+"-review", claudePane, "idle"))
	pe.hints.claim(parent, codexPane.id)
	pe.hints.claim(parent, claudePane.id)
	pe.mustReconcile()
	codex, claude := pe.kidNamed("rtsp"), pe.kidNamed("review")
	if codex.Kind != "codex" || codex.Identity != nil {
		t.Fatal("claude 的 cc1 不能抄給 codex 子 agent")
	}
	if opt(claude.Identity) != "cc1" {
		t.Fatal("同 kind 的子 agent 照舊繼承")
	}
}

var codexArgv = []string{"codex", "-m", "gpt-5.6-sol", "-c", `model_reasoning_effort="max"`, "-c", `service_tier="priority"`}

func TestACodexChildIsClassifiedFromArgvBeforeHerdrReportsItsKind(t *testing.T) {
	pe := newPassEnv(t)
	pe.models.probeDue = true
	_, root := pe.herdr.workspace()
	childPane := pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("alfa", root)
	pe.exec("UPDATE bots SET identity='cc1' WHERE id=?", parent)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), kinded(agent(parentAgent+"-codex", childPane, "working"), ""))
	pe.herdr.argv(childPane.id, 7901, codexArgv...)
	pe.hints.claim(parent, childPane.id)
	pe.mustReconcile()
	child := pe.kidsOf(parent)[0]
	if child.Kind != "codex" || child.Identity != nil || opt(child.Model) != "gpt-6.1-sol" || opt(child.Effort) != "max" || child.Fast != 1 {
		t.Fatalf("%+v", child)
	}
	if !reflect.DeepEqual(pe.models.pids, []int64{7901}) || !reflect.DeepEqual(pe.models.synced, []string{child.ID}) {
		t.Fatalf("its own process is handed to the identity probe: %v %v", pe.models.pids, pe.models.synced)
	}
}

func TestALateHerdrKindRepairsAnExistingChildAndItsIdentity(t *testing.T) {
	pe := newPassEnv(t)
	pe.models.probeDue = true
	_, root := pe.herdr.workspace()
	childPane := pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("alfa", root)
	pe.exec("UPDATE bots SET identity='cc1' WHERE id=?", parent)
	childAgent := parentAgent + "-codex"
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), kinded(agent(childAgent, childPane, "working"), ""))
	pe.hints.claim(parent, childPane.id)
	pe.bindListed()
	pe.mustReconcile()
	first := pe.kidsOf(parent)[0]
	if first.Kind != "claude" || opt(first.Identity) != "cc1" {
		t.Fatal("前提：第一輪沒有 kind／argv，只能暫時退回 parent")
	}
	pe.exec("UPDATE runs SET runtime_identity='cc1' WHERE bot_id=?", first.ID)
	pe.herdr.argv(childPane.id, 7902, codexArgv...)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), kinded(agent(childAgent, childPane, "working"), "codex"))
	pe.bindListed()
	pe.mustReconcile()
	child := pe.kidsOf(parent)[0]
	if child.ID != first.ID || child.Kind != "codex" || child.Identity != nil || opt(child.Model) != "gpt-6.1-sol" || opt(child.Effort) != "max" || child.Fast != 1 {
		t.Fatalf("%+v", child)
	}
	if pe.runOf(child.ID).RuntimeIdentity != nil {
		t.Fatal("the run forgets the old kind's account")
	}
	if !reflect.DeepEqual(pe.models.resets, []string{child.ID}) || pe.models.pids[len(pe.models.pids)-1] != 7902 {
		t.Fatalf("the identity probe is reset and re-run on the new process: %v %v", pe.models.resets, pe.models.pids)
	}
}

func TestAKindRepairDoesNotLeaveBotAndRunObservationsHalfUpdated(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	childPane := pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("alfa", root)
	childAgent := parentAgent + "-codex"
	child, childRun := pe.child(parent, "codex", childAgent, childPane)
	pe.exec("UPDATE bots SET identity='cc1', model='old-model', effort='old-effort', fast=1 WHERE id=?", child)
	pe.exec("UPDATE runs SET runtime_model='old-model', runtime_effort='old-effort', runtime_fast=1 WHERE id=?", childRun)
	if _, err := pe.raw.Exec("CREATE TRIGGER refuse_runtime_reset BEFORE UPDATE OF runtime_model ON runs WHEN OLD.id = '" + childRun + "' AND NEW.runtime_model IS NULL BEGIN SELECT RAISE(ABORT, 'runtime reset unavailable'); END"); err != nil {
		t.Fatal(err)
	}
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), kinded(agent(childAgent, childPane, "working"), "codex"))
	pe.bindListed()
	if pe.reconcile() == nil {
		t.Fatal("runtime reset failure must be retryable")
	}
	bot, run := pe.botRow(child), pe.runOf(child)
	if bot.Kind != "claude" || opt(bot.Identity) != "cc1" || opt(bot.Model) != "old-model" || opt(bot.Effort) != "old-effort" || bot.Fast != 1 {
		t.Fatalf("failed runtime reset must roll back the kind change: %+v", bot)
	}
	if opt(run.RuntimeModel) != "old-model" || opt(run.RuntimeEffort) != "old-effort" || run.RuntimeFast == nil || *run.RuntimeFast != 1 {
		t.Fatalf("%+v", run)
	}
}

func TestASpawnedChildsIdentityIsProbedOnItsOwnPaneProcess(t *testing.T) {
	pe := newPassEnv(t)
	pe.models.probeDue = true
	_, root := pe.herdr.workspace()
	head, lost, same := pe.herdr.split(root), pe.herdr.split(root), pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("alfa", root)
	pe.exec("UPDATE bots SET identity='cc1' WHERE id=?", parent)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent(parentAgent+"-head", head, "idle"), agent(parentAgent+"-lost", lost, "idle"), agent(parentAgent+"-same", same, "idle"))
	pe.herdr.argv(root.id, 1, "claude", "--dangerously-skip-permissions", "--model", "opus")
	for pid, p := range map[int64]hPane{4924: head, 4925: lost, 4926: same} {
		pe.herdr.argv(p.id, pid, "claude", "--dangerously-skip-permissions", "--model", "opus")
		pe.hints.claim(parent, p.id)
	}
	pe.mustReconcile()
	for _, name := range []string{"head", "lost", "same"} {
		kid := pe.kidNamed(name)
		if kid.ManagedBy != "child" || opt(kid.Identity) != "cc1" || opt(kid.Model) != "opus" || pe.runOf(kid.ID).RuntimeIdentity != nil {
			t.Fatalf("inherited until its own pane says otherwise, model from the same process_info: %+v", kid)
		}
	}
	if !reflect.DeepEqual(pe.models.pids, []int64{4924, 4925, 4926}) {
		t.Fatalf("each child's own process is probed, never the parent's: %v", pe.models.pids)
	}
	if opt(pe.botRow(parent).Identity) != "cc1" {
		t.Fatal("a user bot's account is configuration, never scraped")
	}
	for _, id := range pe.models.synced {
		if id == parent {
			t.Fatal("the parent is never probed")
		}
	}
}

func TestAnExplicitlyClaimedStrangerIsAdoptedAsItsChild(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	kidPane := pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("alfa", root)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), kinded(agent("helper", kidPane, "working"), "codex"))
	pe.hints.claim(parent, kidPane.id)
	pe.mustReconcile()
	kids := pe.kidsOf(parent)
	if len(kids) != 1 || kids[0].Name != "helper" || kids[0].Kind != "codex" || kids[0].ManagedBy != "child" {
		t.Fatalf("the stranger in the tab was adopted as a child: %+v", kids)
	}
	r := pe.runOf(kids[0].ID)
	if r.Adopted != 1 || opt(r.PaneID) != kidPane.id {
		t.Fatalf("%+v", r)
	}
	pe.mustReconcile()
	if len(pe.kidsOf(parent)) != 1 {
		t.Fatal("no duplicate")
	}
}

func (pe *passEnv) grandchildLandsUnderTheChild(parent, parentAgent string, root hPane) {
	pe.t.Helper()
	kidPane := pe.herdr.split(root)
	grandPane := pe.herdr.split(kidPane)
	kidAgent := parentAgent + "-lastq"
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent(kidAgent, kidPane, "idle"))
	pe.hints.claim(parent, kidPane.id)
	pe.bindListed()
	pe.mustReconcile()
	kid := pe.kidsOf(parent)[0]
	pe.herdr.push(agent(kidAgent+"-deep", grandPane, "idle"))
	pe.hints.claim(kid.ID, grandPane.id)
	pe.bindListed()
	pe.mustReconcile()
	grand := pe.kidNamed("deep")
	if opt(grand.ParentBotID) != kid.ID {
		pe.t.Fatal("under the child, not the top bot")
	}
	for _, id := range []string{kid.ID, grand.ID} {
		if pe.n64("SELECT COUNT(*) FROM runs WHERE bot_id=? AND subagent_json IS NOT NULL", id) != 0 {
			pe.t.Fatal("child 沒有 hook，不該憑空冒出快照")
		}
	}
}

func TestAGrandchildInTheSameTabLandsUnderTheChild(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	parent, parentAgent := pe.parentAt("alfa", root)
	pe.grandchildLandsUnderTheChild(parent, parentAgent, root)
}

func TestANativeSubagentSnapshotOnTheParentDoesNotDisturbPaneBasedAdoption(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	parent, parentAgent := pe.parentAt("alfa", root)
	pe.exec(`UPDATE runs SET subagent_json='{"running":[{"agent_id":"a1","agent_type":"general-purpose"}]}' WHERE bot_id=?`, parent)
	pe.grandchildLandsUnderTheChild(parent, parentAgent, root)
}

func TestASiblingOpenedInAChildsTabFollowsItsClaim(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	_, kidRoot := pe.herdr.workspace()
	sibPane := pe.herdr.split(kidRoot)
	parent, parentAgent := pe.parentAt("alfa", root)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent(parentAgent+"-verify", kidRoot, "idle"))
	pe.hints.claim(parent, kidRoot.id)
	pe.hints.claim(parent, sibPane.id)
	pe.mustReconcile()
	pe.herdr.push(agent(parentAgent+"-memleak", sibPane, "idle"))
	pe.mustReconcile()
	if sib := pe.kidNamed("memleak"); opt(sib.ParentBotID) != parent {
		t.Fatal("the claim says the top bot opened it, not verify")
	}
}

func TestAChildNameWithARedundantProjectAgentPrefixIsStoredShort(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	childPane := pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("ops-web", root)
	former := pe.bot("former-parent", "claude", "p-local")
	herdrName := parentAgent + "-" + agentName("local", former) + "-sheet"
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent(herdrName, childPane, "idle"))
	pe.hints.claim(parent, childPane.id)
	pe.mustReconcile()
	kids := pe.kidsOf(parent)
	if len(kids) != 1 || kids[0].Name != "sheet" {
		t.Fatalf("the embedded full project-agent prefix is redundant display text: %+v", kids)
	}
	if opt(pe.runOf(kids[0].ID).AgentName) != herdrName {
		t.Fatal("herdr's parent-prefixed agent name stays unchanged")
	}
}

func (pe *passEnv) threeKidsInANewTab(root hPane) (string, string, [3]hPane) {
	parent, parentAgent := pe.parentAt("alfa", root)
	p1 := pe.herdr.tab(root.ws)
	p2 := pe.herdr.split(p1)
	p3 := pe.herdr.split(p2)
	return parent, parentAgent, [3]hPane{p1, p2, p3}
}

func (pe *passEnv) allUnder(parent string, want ...string) {
	pe.t.Helper()
	if got := pe.kidNames(); !reflect.DeepEqual(got, want) {
		pe.t.Fatalf("children %v, want %v", got, want)
	}
	if pe.n64("SELECT COUNT(*) FROM bots WHERE parent_bot_id IS NOT NULL AND parent_bot_id != ?", parent) != 0 {
		pe.t.Fatal("every child hangs under the real parent, not under the previous child")
	}
}

func TestSpawnHintsKeepANewTabFullOfChildrenFromChainingOrDuplicating(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	parent, parentAgent, p := pe.threeKidsInANewTab(root)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"))
	for i, pane := range p {
		pe.hints.claim(parent, pane.id)
		pe.herdr.push(agent(fmt.Sprintf("%s-k%d", parentAgent, i+1), pane, "idle"))
		pe.mustReconcile()
	}
	pe.allUnder(parent, "k1", "k2", "k3")
	if len(pe.hints.hints) != 0 || len(pe.hints.consumed) != 3 {
		t.Fatal("hint 用完就該被消耗掉")
	}
	pe.mustReconcile()
	pe.allUnder(parent, "k1", "k2", "k3")
}

func TestASpawnHintThatArrivesAfterThePassStillGetsTheChildAdopted(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	kidPane := pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("alfa", root)
	pe.herdr.setAgents(kinded(agent(parentAgent, root, "working"), "grok"), kinded(agent(parentAgent+"-draft", kidPane, "working"), "grok"))
	pe.bindListed()
	pe.mustReconcile()
	if len(pe.kidsOf(parent)) != 0 {
		t.Fatal("沒有線索的那輪不該認領")
	}
	pe.hints.claim(parent, kidPane.id)
	pe.mustReconcile()
	kids := pe.kidsOf(parent)
	if len(kids) != 1 || kids[0].Name != "draft" || kids[0].Kind != "grok" {
		t.Fatalf("線索到了的下一輪就認領：%+v", kids)
	}
}

func TestNr1892UnverifiedRunWarningIsDeduplicated(t *testing.T) {
	var w warnDedupe
	now := time.Now()
	run := db.NewULID()
	n := 0
	for range 2 {
		if w.first(run, now) {
			n++
		}
	}
	if n != 1 || !w.first(db.NewULID(), now) {
		t.Fatal("repeated reconciliation must not flood WARN; different runs keep their diagnosis")
	}
	if w.first(run, now.Add(unverifiedWarnWindow-time.Second)) || !w.first(run, now.Add(unverifiedWarnWindow)) {
		t.Fatal("the diagnosis comes back after the window")
	}
}

func TestNr1892TerminalRestoresChildWatchAfterRestart(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	pane := pe.herdr.split(root)
	parent := pe.bot("parent", "claude", "p-local")
	pe.insertRun(parent, "running", &root, "")
	kidAgent := withTerminal(agent("kid", pane, "idle"), "child-terminal")
	pe.herdr.setAgents(withTerminal(agent("parent", root, "idle"), "parent-terminal"), kidAgent)
	kid, err := pe.pass.adoptChild(context.Background(), pe.st(), kidAgent, "kid", *pe.botRow(parent), "kid", "claude")
	if err != nil {
		t.Fatal(err)
	}
	run := pe.runOf(kid)
	if opt(run.TerminalID) != "child-terminal" || run.NativeSessionID != nil || !reflect.DeepEqual(pe.watch.captures, []string{run.ID}) {
		t.Fatalf("%+v %v", run, pe.watch.captures)
	}
	pe.watch = &watchFake{}
	pe.rebuild()
	pe.mustReconcile()
	watched := false
	for _, p := range pe.watch.watched {
		watched = watched || p == pane.id
	}
	if !watched || pe.runOf(kid).ID != run.ID {
		t.Fatalf("restart must restore the watcher on the same run: %v", pe.watch.watched)
	}
	pe.herdr.setAgents(withTerminal(agent("parent", root, "idle"), "parent-terminal"), withSession(kidAgent, "late-native"))
	pe.mustReconcile()
	if got := pe.runOf(kid); got.ID != run.ID || opt(got.NativeSessionID) != "late-native" || len(pe.children()) != 1 {
		t.Fatalf("the late native session lands on the same run, no duplicate adoption: %+v", got)
	}
}

func TestNr1892TerminalMatchingKeepsNativeConflictsAndLegacyNullsClosed(t *testing.T) {
	pe := newPassEnv(t)
	_, pane := pe.herdr.workspace()
	parent := pe.bot("parent", "claude", "p-local")
	kid, id := pe.child(parent, "kid", "old", pane)
	base := *pe.runOf(kid)
	s := func(v string) *string { return &v }
	for _, c := range []struct {
		native, seenNative, terminal, seenTerminal *string
		want                                       bool
	}{
		{nil, nil, nil, nil, false},
		{nil, nil, nil, s("term"), false},
		{nil, s("native"), nil, s("term"), false},
		{nil, nil, s(""), s(""), false},
		{nil, nil, s(" "), s(" "), false},
		{nil, nil, s("term"), nil, false},
		{nil, nil, s("old"), s("new"), false},
		{nil, nil, s("term"), s("term"), true},
		{nil, s("native"), s("term"), s("term"), true},
		{s("a"), s("b"), s("term"), s("term"), false},
		{s("a"), s("a"), s("old"), s("new"), true},
		{s("a"), nil, nil, nil, false},
	} {
		run := base
		run.NativeSessionID, run.TerminalID = c.native, c.terminal
		seen := ""
		if c.seenTerminal != nil {
			seen = *c.seenTerminal
		}
		a := withTerminal(agent("renamed", pane, "idle"), seen)
		if c.seenNative != nil {
			a = withSession(a, *c.seenNative)
		}
		if got := matchesRun(run, a, true); got != c.want {
			t.Fatalf("%s/%s/%s/%s: %v", opt(c.native), opt(c.seenNative), opt(c.terminal), opt(c.seenTerminal), got)
		}
		if c.native == nil {
			a.PaneID = "another-pane"
			if matchesRun(run, a, true) {
				t.Fatal("another pane never matches a run without a native session")
			}
		}
	}
	pe.hints.claim(parent, pane.id)
	pe.herdr.setAgents(withTerminal(agent("old", pane, "idle"), "new-terminal"))
	pe.mustReconcile()
	kept := pe.runOf(kid)
	if kept.ID != id || kept.State != "running" || kept.TerminalID != nil || len(pe.watch.watched) != 0 || len(pe.children()) != 1 {
		t.Fatalf("an unverified occupant is neither reconnected nor adopted: %+v %v", kept, pe.watch.watched)
	}
	pe.hints.mu.Lock()
	delete(pe.hints.hints, pane.id)
	pe.hints.mu.Unlock()
	pe.exec("UPDATE runs SET terminal_id='new-terminal', herdr_session='another-session' WHERE id=?", id)
	pe.mustReconcile()
	if len(pe.watch.watched) != 0 || pe.runOf(kid).State != "running" {
		t.Fatal("a run on another herdr session is not this pass's to touch")
	}
}

func TestAChildWithoutAHerdrSessionIsKeptByItsPaneAfterARestart(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	kidPane := pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("alfa", root)
	kid := pe.bot("grok", "grok", "p-local")
	pe.exec("UPDATE bots SET managed_by='child', parent_bot_id=? WHERE id=?", parent, kid)
	kidRun := pe.insertRun(kid, "running", &kidPane, parentAgent+"-grok")
	pe.exec("UPDATE runs SET agent_status='working', native_session_id='01a1530b-226c-7883-a859-b274392a0dda' WHERE id=?", kidRun)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), kinded(agent(parentAgent+"-grok", kidPane, "idle"), "grok"))
	pe.mustReconcile()
	run := pe.runOf(kid)
	if run.ID != kidRun || run.State != "running" || run.AgentStatus != "idle" {
		t.Fatalf("接回來的子 agent 要拿到 herdr 現在的狀態，不是停在舊的 working：%+v", run)
	}
	if len(pe.kidsOf(parent)) != 1 {
		t.Fatal("不會另外長出一顆重複的子 agent")
	}
}

func TestAnUnreadableSpawnHintDefersAdoptionInsteadOfGuessingByTab(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	parent, parentAgent, p := pe.threeKidsInANewTab(root)
	for _, pane := range p {
		pe.hints.claim(parent, pane.id)
	}
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent(parentAgent+"-k1", p[0], "idle"))
	pe.mustReconcile()
	pe.allUnder(parent, "k1")
	pe.hints.mu.Lock()
	pe.hints.err = errInjected
	pe.hints.mu.Unlock()
	pe.herdr.push(agent(parentAgent+"-k2", p[1], "idle"))
	pe.mustReconcile()
	pe.herdr.push(agent(parentAgent+"-k3", p[2], "idle"))
	pe.mustReconcile()
	pe.allUnder(parent, "k1")
	if pe.defers.count() != 2 {
		t.Fatalf("hint 讀不到的每一輪都排一輪延後對帳：%d", pe.defers.count())
	}
	pe.hints.mu.Lock()
	pe.hints.err = nil
	pe.hints.mu.Unlock()
	pe.mustReconcile()
	pe.allUnder(parent, "k1", "k2", "k3")
}

func TestOverlappingReconcilePassesNeverAdoptTheSameChildTwice(t *testing.T) {
	re := newReviveEnv(t)
	pe := re.passEnv
	_, root := pe.herdr.workspace()
	parent, parentAgent, p := pe.threeKidsInANewTab(root)
	agents := []ports.HerdrAgentInfo{agent(parentAgent, root, "idle")}
	for i, pane := range p {
		pe.hints.claim(parent, pane.id)
		agents = append(agents, agent(fmt.Sprintf("%s-k%d", parentAgent, i+1), pane, "idle"))
	}
	pe.herdr.setAgents(agents...)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- re.runner.ReconcileHost(context.Background(), "local")
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	pe.allUnder(parent, "k1", "k2", "k3")
}

func TestWithoutSpawnHintsANewTabFullOfChildrenStaysUnknown(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	_, parentAgent, p := pe.threeKidsInANewTab(root)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"))
	for i, pane := range p {
		pe.herdr.push(agent(fmt.Sprintf("%s-k%d", parentAgent, i+1), pane, "idle"))
		pe.mustReconcile()
	}
	if len(pe.kidNames()) != 0 {
		t.Fatal("names and tabs cannot establish ownership")
	}
}

func (pe *passEnv) parentWithSplitPane() (string, string, hPane, hPane) {
	_, root := pe.herdr.workspace()
	parent, parentAgent := pe.parentAt("alfa", root)
	return parent, parentAgent, root, pe.herdr.split(root)
}

func TestAnUnnamedAgentWithASpawnHintIsRenamedFromItsArgvNameAndAdopted(t *testing.T) {
	pe := newPassEnv(t)
	parent, parentAgent, root, split := pe.parentWithSplitPane()
	pe.hints.claim(parent, split.id)
	want := parentAgent + "-om-fix"
	pe.herdr.argv(split.id, 9, "claude", "--model", "claude-sonnet-5-5", "--name", want, "做事")
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent("", split, "idle"))
	pe.mustReconcile()
	if got := pe.herdr.renamed(); !reflect.DeepEqual(got, [][2]string{{split.id, want}}) {
		t.Fatalf("只改這一顆的名字：%v", got)
	}
	kids := pe.kidsOf(parent)
	if len(kids) != 1 || kids[0].Name != "om-fix" {
		t.Fatalf("%+v", kids)
	}
	run := pe.runOf(kids[0].ID)
	if opt(run.AgentName) != want || opt(run.PaneID) != split.id || len(pe.hints.hints) != 0 {
		t.Fatalf("runs.agent_name 是 herdr 上的新名字，認領成功就消耗 hint：%+v", run)
	}
}

func TestAnUnnamedHintedAgentWithoutAUsableArgvNameGetsANameFromItsPaneID(t *testing.T) {
	pe := newPassEnv(t)
	parent, parentAgent, root, split := pe.parentWithSplitPane()
	pe.hints.claim(parent, split.id)
	pe.herdr.argv(split.id, 9, "claude", "--name", "someone-else-fix")
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent("", split, "idle"))
	pe.mustReconcile()
	suffix, ok := unnamedChildSuffix(split.id, parentAgent)
	want := parentAgent + "-" + suffix
	kids := pe.kidsOf(parent)
	if !ok || len(kids) != 1 || opt(pe.runOf(kids[0].ID).AgentName) != want || pe.herdr.renamed()[0][1] != want {
		t.Fatalf("%+v %v", kids, pe.herdr.renamed())
	}
}

func TestAnUnnamedAgentWithoutAHintOrAParentNamedArgvIsLeftAlone(t *testing.T) {
	pe := newPassEnv(t)
	_, parentAgent, root, split := pe.parentWithSplitPane()
	pe.herdr.argv(split.id, 9, "claude", "--name", "my-own-session")
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent("", split, "idle"))
	pe.mustReconcile()
	if len(pe.kidNames()) != 0 || len(pe.herdr.renamed()) != 0 || pe.herdr.agents[1].Name != "" {
		t.Fatal("不能替使用者的 agent 改名，它還是無名")
	}
}

func TestAnUnnamedAgentWithOnlyAnArgvPrefixIsLeftUnknown(t *testing.T) {
	pe := newPassEnv(t)
	_, parentAgent, root, split := pe.parentWithSplitPane()
	elsewhere := pe.herdr.tab(root.ws)
	pe.herdr.argv(split.id, 9, "claude", "--name", parentAgent+"-om-fix")
	pe.herdr.argv(elsewhere.id, 10, "claude", "--name", parentAgent+"-far")
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent("", split, "idle"), agent("", elsewhere, "idle"))
	pe.mustReconcile()
	if len(pe.kidNames()) != 0 || len(pe.herdr.renamed()) != 0 {
		t.Fatal("argv prefix is not ownership evidence")
	}
}

func TestAFailedRenameSkipsOnlyThatAgentAndIsRetriedNextPass(t *testing.T) {
	pe := newPassEnv(t)
	parent, parentAgent, root, split := pe.parentWithSplitPane()
	good := pe.herdr.split(root)
	pe.hints.claim(parent, split.id)
	pe.hints.claim(parent, good.id)
	pe.herdr.argv(split.id, 9, "claude", "--name", parentAgent+"-om-fix")
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent("", split, "idle"), agent(parentAgent+"-good", good, "idle"))
	pe.herdr.fail("agent.rename", errors.New("name_taken"))
	pe.mustReconcile()
	pe.allUnder(parent, "good")
	if pe.herdr.called("agent.rename") != 1 {
		t.Fatal("one attempt")
	}
	pe.mustReconcile()
	pe.allUnder(parent, "good", "om-fix")
	if pe.herdr.called("agent.rename") != 2 {
		t.Fatal("下一輪補收")
	}
}

func TestAnUnreadableSpawnHintAlsoDefersUnnamedAgents(t *testing.T) {
	pe := newPassEnv(t)
	parent, parentAgent, root, split := pe.parentWithSplitPane()
	pe.hints.claim(parent, split.id)
	pe.herdr.argv(split.id, 9, "claude", "--name", parentAgent+"-om-fix")
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent("", split, "idle"))
	pe.hints.err = errInjected
	pe.mustReconcile()
	if len(pe.kidNames()) != 0 || len(pe.herdr.renamed()) != 0 || pe.defers.count() != 1 {
		t.Fatal("hint 讀不到的那一輪不收無名 agent、也不改名，排一輪延後對帳")
	}
	pe.hints.err = nil
	pe.mustReconcile()
	pe.allUnder(parent, "om-fix")
}

func TestAnUnnamedAgentInAPaneWithAnActiveRunIsNotAdoptedAsAChild(t *testing.T) {
	pe := newPassEnv(t)
	parent, parentAgent, root, split := pe.parentWithSplitPane()
	_, siblingAgent := pe.parentAt("bravo", split)
	pe.hints.claim(parent, split.id)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent("", split, "idle"))
	pe.mustReconcile()
	if len(pe.kidNames()) != 0 {
		t.Fatal("有人的 run 住在這顆 pane：不能再收成子 agent")
	}
	if got := pe.herdr.renamed(); len(got) != 1 || got[0][1] != siblingAgent {
		t.Fatalf("%v", got)
	}
}

func TestArgvNameReadsLongShortAndEqualsForms(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want string
		ok   bool
	}{
		{[]string{"claude", "--name", "p-x", "go"}, "p-x", true},
		{[]string{"claude", "-n", "p-x"}, "p-x", true},
		{[]string{"claude", "--name=p-x"}, "p-x", true},
		{[]string{"claude", "--model", "m"}, "", false},
		{[]string{"claude", "--name"}, "", false},
		{[]string{"--name", "x"}, "", false},
	} {
		if got, ok := argvAgentName(c.argv); got != c.want || ok != c.ok {
			t.Fatalf("%v: %q %v", c.argv, got, ok)
		}
	}
}

func TestUnnamedChildSuffixPrefersALegalArgvSuffixAndFallsBackToThePaneID(t *testing.T) {
	is := func(got string, ok bool, want string) {
		t.Helper()
		if got != want || ok != (want != "") {
			t.Fatalf("%q %v, want %q", got, ok, want)
		}
	}
	got, ok := unnamedChildSuffix("w9FY:p6A", "hub-kytpg9")
	is(got, ok, "w9fy-p6a")
	name := "hub-kytpg9-om-fix"
	got, ok = unnamedChildSuffixFrom("w9FY:p6A", "hub-kytpg9", &name)
	is(got, ok, "om-fix")
	for _, argvName := range []string{"other-om-fix", "hub-kytpg9-Om Fix", "hub-kytpg9-", "hub-kytpg9-aaaaaaaaaaaaaaaaaaaaaaaa"} {
		got, ok = unnamedChildSuffixFrom("w9FY:p6A", "hub-kytpg9", &argvName)
		is(got, ok, "w9fy-p6a")
	}
	got, ok = unnamedChildSuffix("ws-100000001:p100000003", "hub-kytpg9")
	is(got, ok, "100000001-p100000003")
	got, ok = unnamedChildSuffix("w9FY:p6A", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	is(got, ok, "")
}

func TestAClaimedChildKeepsItsParentAgainstTheNamePrefixAndALaterRename(t *testing.T) {
	pe := newPassEnv(t)
	ws, root := pe.herdr.workspace()
	tabB, kids := pe.herdr.tab(ws), pe.herdr.tab(ws)
	a, aAgent := pe.parentAt("alfa", root)
	b, bAgent := pe.parentAt("bravo", tabB)
	pe.herdr.setAgents(agent(aAgent, root, "idle"), agent(bAgent, tabB, "idle"), agent(aAgent+"-kid", kids, "idle"))
	pe.hints.claim(b, kids.id)
	pe.bindListed()
	pe.mustReconcile()
	adopted := pe.kidsOf(b)
	if len(adopted) != 1 || len(pe.kidsOf(a)) != 0 {
		t.Fatalf("掛在登記的 B 底下，不是名字前綴說的 A：%+v", adopted)
	}
	renamed := aAgent + "-renamed"
	pe.herdr.setAgents(agent(aAgent, root, "idle"), agent(bAgent, tabB, "idle"), agent(renamed, kids, "idle"))
	pe.bindListed()
	pe.mustReconcile()
	all := pe.children()
	if len(all) != 1 || all[0].ID != adopted[0].ID || opt(all[0].ParentBotID) != b {
		t.Fatalf("同一顆 child、同一個 parent：%+v", all)
	}
	run := pe.runOf(all[0].ID)
	if run.State != "running" || opt(run.AgentName) != renamed || opt(run.PaneID) != kids.id {
		t.Fatalf("run 記新名字，沒有被當成 agent 不見而收掉：%+v", run)
	}
}

func TestAnUnclaimedRenameKeepsTheChildInstanceUnknown(t *testing.T) {
	pe := newPassEnv(t)
	ws, root := pe.herdr.workspace()
	kidPane := pe.herdr.tab(ws)
	parent := pe.bot("alfa", "claude", "p-local")
	parentAgent := agentName("local", parent)
	kid, kidRun := pe.child(parent, "kid", parentAgent+"-kid", kidPane)
	pe.insertRun(parent, "running", &root, parentAgent)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent(parentAgent+"-other", kidPane, "idle"))
	pe.mustReconcile()
	run := pe.runOf(kid)
	if run.ID != kidRun || run.State != "running" || opt(run.AgentName) != parentAgent+"-kid" || len(pe.children()) != 1 {
		t.Fatalf("缺少 child instance 證據，不推定改名或消失：%+v", run)
	}
}

func TestARunWhoseAgentIsGoneStillExits(t *testing.T) {
	pe := newPassEnv(t)
	ws, root := pe.herdr.workspace()
	ghostPane := pe.herdr.tab(ws)
	bot, ghost := pe.bot("alfa", "claude", "p-local"), pe.bot("bravo", "claude", "p-local")
	for b, pane := range map[string]string{bot: root.id, ghost: ghostPane.id} {
		pe.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES (?,?,'running','idle',?,?,?,'test',?)",
			db.NewULID(), b, ws, pane, agentName("local", b), db.Now())
	}
	pe.herdr.setAgents(agent(agentName("local", bot), root, "idle"))
	pe.mustReconcile()
	if pe.runOf(bot).State != "running" || pe.runOf(ghost).State != "exited" {
		t.Fatal("a run whose agent herdr no longer lists still exits, tab or not")
	}
}

func isoAgo(d time.Duration) string {
	return time.Now().UTC().Add(-d).Format("2006-01-02T15:04:05.000Z")
}

func TestAReusedPaneIDBelongingToANewerPaneIsNotClosedAsAnOrphan(t *testing.T) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	orphan, reused := pe.herdr.tab(ws), pe.herdr.tab(ws)
	for name, pane := range map[string]hPane{"alfa": orphan, "bravo": reused} {
		pe.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, tab_id, pane_id, herdr_session, started_at, ended_at) VALUES (?,?,'exited','unknown',?,?,?,'test',?,?)",
			db.NewULID(), pe.bot(name, "claude", "p-local"), ws, pane.tab, pane.id, isoAgo(20*time.Minute), isoAgo(10*time.Minute))
	}
	seen := isoAgo(time.Minute)
	pe.exec("INSERT INTO panes (pane_id, host, workspace_id, tab_id, cwd, kind, last_output_at, first_seen, last_seen, owned_by) VALUES (?,'local',?,?,'/tmp/p','shell',?,?,?,'user')",
		reused.id, ws, reused.tab, seen, seen, seen)
	pe.herdr.setAgents()
	pe.mustReconcile()
	if !pe.herdr.hasPane(reused.id) {
		t.Fatal("first_seen 晚於那個 run 的 ended_at＝這是重用同一個 id 的新 pane，不能當孤兒關掉")
	}
	if pe.herdr.hasPane(orphan.id) {
		t.Fatal("沒有 panes 列的才是這一輪剛留下的孤兒，照舊關掉")
	}
}

func TestNonManagerChildIsReportedOnceToManager(t *testing.T) {
	pe := newPassEnv(t)
	pe.exec("INSERT INTO supervisors (id, created_at, updated_at) VALUES (?, ?, ?)", supervisorinbox.SupervisorID, "2026-01-01T00:00:00.000Z", "2026-01-01T00:00:00.000Z")
	manager, worker := pe.bot("manager", "claude", "p-local"), pe.bot("worker", "claude", "p-local")
	pe.exec("UPDATE projects SET mode='expert' WHERE id='p-local'")
	pe.exec("UPDATE bots SET role='manager' WHERE id=?", manager)
	alert := func(par db.Bot, id string) error {
		ctx := context.Background()
		var msg string
		err := pe.pass.write(ctx, func(q db.CoreConn) error {
			var err error
			msg, err = expertChildAlert(ctx, q, par, "kid", id)
			return err
		})
		if err != nil || msg == "" {
			return err
		}
		return pe.pass.notifyChildManager(ctx, par.ProjectID, msg)
	}
	for range 2 {
		if err := alert(*pe.botRow(worker), "child-id"); err != nil {
			t.Fatal(err)
		}
	}
	if pe.n64("SELECT count(*) FROM supervisor_inbox WHERE kind='ops_alert' AND event_key='expert-unauthorized-child:child-id'") != 1 {
		t.Fatal("one inbox row")
	}
	conv := pe.strings("SELECT id FROM conversations WHERE bot_id=?", manager)
	if len(conv) != 1 || len(pe.models.messages) != 1 || !strings.HasPrefix(pe.models.messages[0], conv[0]+"|") || !strings.Contains(pe.models.messages[0], "worker") {
		t.Fatalf("the manager is told once: %v", pe.models.messages)
	}
	if err := alert(*pe.botRow(manager), "other-child"); err != nil || len(pe.models.messages) != 1 {
		t.Fatal("a manager's own child is not reported")
	}
}

func TestReconcileReclaimsTheLivePaneOfTheLastRunThatHadATerminalAfterAFailedStart(t *testing.T) {
	pe := newPassEnv(t)
	bot := pe.bot("alfa", "claude", "p-local")
	name := agentName("local", bot)
	alive := hPane{id: "pane-alive", ws: "w9", tab: "w9:t1"}
	pe.herdr.panes = append(pe.herdr.panes, alive)
	old := pe.insertRun(bot, "exited", &alive, name)
	pe.exec("UPDATE runs SET ended_at=?, terminal_id='term-1', native_session_id='sess-old' WHERE id=?", db.Now(), old)
	pe.herdr.setAgents(withSession(withTerminal(agent(name, alive, "idle"), "term-1"), "child-session"))
	failed := pe.insertRun(bot, "exited", &hPane{id: "pane-fresh"}, name)
	pe.exec("UPDATE runs SET ended_at=? WHERE id=?", db.Now(), failed)
	pe.mustReconcile()
	active := pe.activeRunID(bot)
	if active == "" || opt(pe.runOf(bot).PaneID) != "pane-alive" {
		t.Fatal("對帳要接回還活著的 pane，不能把 bot 當成沒有 agent")
	}
}

func TestOnlyARecentlyAdoptedRunMayTakeFastFromItsArgv(t *testing.T) {
	now := time.Now().UTC()
	at := func(mins int) string { return now.Add(-time.Duration(mins) * time.Minute).Format(time.RFC3339) }
	if !withinFreshWindow(at(1), now) || !withinFreshWindow(at(9), now) || withinFreshWindow(at(11), now) || withinFreshWindow("not a time", now) {
		t.Fatal("收編後 10 分鐘內才從 argv 補 fast；讀不懂就不補")
	}
}

func TestAnEmptyWorkspacesArrayDoesNotClearAMappingStillReferencedByPanes(t *testing.T) {
	pe := newPassEnv(t)
	ws, _ := pe.herdr.workspace()
	pe.exec("UPDATE projects SET workspace_id=? WHERE id='p-local'", ws)
	pe.herdr.emptyWS = true
	pe.mustReconcile()
	if got := pe.strings("SELECT workspace_id FROM projects WHERE id='p-local' AND workspace_id IS NOT NULL"); !reflect.DeepEqual(got, []string{ws}) {
		t.Fatalf("pane 還在那個 workspace，映射不能清掉：%v", got)
	}
}

const syncPane = "pane-sync-effort"

func (pe *passEnv) codexChild(effort, runtimeEffort any) (string, string) {
	pe.t.Helper()
	bot := pe.bot("sync-effort", "codex", "p-local")
	pe.exec("UPDATE bots SET managed_by='child', model='gpt-6-astra', effort=? WHERE id=?", effort, bot)
	run := pe.insertRun(bot, "running", &hPane{id: syncPane, ws: "w", tab: "t"}, "sync-effort")
	pe.exec("UPDATE runs SET runtime_model='gpt-6-astra', runtime_effort=?, runtime_fast=0 WHERE id=?", runtimeEffort, run)
	pe.herdr.argv(syncPane, 5, "codex", "--model", "gpt-6-astra", "-c", `model_reasoning_effort="high"`)
	return bot, run
}

func (pe *passEnv) syncRound(bot string) {
	pe.t.Helper()
	a := kinded(agent("sync-effort", hPane{id: syncPane, ws: "w", tab: "t"}, "idle"), "codex")
	pe.pass.syncPaneModel(context.Background(), "local", pe.client(), *pe.botRow(bot), a)
}

func (pe *passEnv) screenShowsDefault(bot, run string) {
	pe.exec("UPDATE bots SET effort=NULL, fast=0 WHERE id=?", bot)
	pe.exec("UPDATE runs SET runtime_effort='default', runtime_fast=0 WHERE id=?", run)
}

func TestFastArgvFillsOnlyUnknownRuntimeAndNeverRefillsAfterATuiSwitch(t *testing.T) {
	pe := newPassEnv(t)
	bot, run := pe.codexChild("high", "high")
	pe.herdr.argv(syncPane, 5, "codex", "--model", "gpt-6-astra", "-c", "service_tier=priority")
	pe.exec("UPDATE runs SET runtime_fast=NULL WHERE id=?", run)
	pe.syncRound(bot)
	if pe.botRow(bot).Fast != 1 {
		t.Fatal("未知仍從啟動 argv 補 fast")
	}
	pe.screenShowsDefault(bot, run)
	pe.exec("UPDATE bots SET model=NULL WHERE id=?", bot)
	pe.syncRound(bot)
	pe.syncRound(bot)
	if pe.botRow(bot).Fast != 0 || *pe.runOf(bot).RuntimeFast != 0 {
		t.Fatal("收編窗口內也不可從舊 priority argv 補回")
	}
}

func TestSyncPaneModelDoesNotRefillAClearedEffortAfterTheScreenShowsDefault(t *testing.T) {
	pe := newPassEnv(t)
	bot, run := pe.codexChild("high", "high")
	pe.screenShowsDefault(bot, run)
	for range 2 {
		pe.syncRound(bot)
		if pe.botRow(bot).Effort != nil || opt(pe.runOf(bot).RuntimeEffort) != "default" {
			t.Fatal("argv 的舊 high 不能覆寫清掉的 default")
		}
	}
}

func TestSyncPaneModelStillFillsAnUnknownEffortFromArgv(t *testing.T) {
	pe := newPassEnv(t)
	bot, _ := pe.codexChild(nil, nil)
	pe.syncRound(bot)
	if opt(pe.botRow(bot).Effort) != "high" {
		t.Fatal("未知仍照舊從 argv 補 high")
	}
}

func TestSyncPaneModelDoesNotImportOptionsFromTheLiteralPrompt(t *testing.T) {
	pe := newPassEnv(t)
	id, _ := pe.codexChild(nil, nil)
	pe.exec("UPDATE bots SET model=NULL, fast=0 WHERE id=?", id)
	pe.herdr.argv(syncPane, 5, "codex", "--model", "gpt-6.1-sol", "--effort", "high", "-c", `service_tier="standard"`, "--", "--model=haiku", "--effort=low", "--config=service_tier=priority")
	pe.syncRound(id)
	bot := pe.botRow(id)
	if opt(bot.Model) != "gpt-6.1-sol" || opt(bot.Effort) != "high" || bot.Fast != 0 {
		t.Fatalf("literal prompt 的選項不可寫回 child 設定：%+v", bot)
	}
}

func TestSyncPaneModelLeavesARealHighVersusDefaultDifferenceAlone(t *testing.T) {
	pe := newPassEnv(t)
	bot, _ := pe.codexChild("high", "default")
	pe.syncRound(bot)
	if opt(pe.botRow(bot).Effort) != "high" || opt(pe.runOf(bot).RuntimeEffort) != "default" {
		t.Fatal("真落差：對帳不動設定")
	}
}

func (pe *passEnv) adoptedCodexRun() (string, string) {
	bot := pe.bot("kid", "codex", "p-local")
	pane := hPane{id: "w9:pCodex", ws: "w9"}
	return pe.insertRun(bot, "running", &pane, "kid-agent"), pane.id
}

func TestAnUnparseableCodexStatusLineIsRereadWithGrowingGapsNotEveryPass(t *testing.T) {
	pe := newPassEnv(t)
	_, pane := pe.adoptedCodexRun()
	pe.herdr.screens[pane] = "codex 啟動中，狀態列還沒畫出來"
	var readOn []int
	for pass := 1; pass <= 40; pass++ {
		before := pe.herdr.called("pane.read")
		pe.pass.fillCodexRuntime(context.Background(), "local", pe.client())
		if pe.herdr.called("pane.read") > before {
			readOn = append(readOn, pass)
		}
	}
	if !reflect.DeepEqual(readOn, []int{1, 3, 6, 11, 20, 37}) {
		t.Fatalf("%v", readOn)
	}
}

func TestAStatusLineThatAppearsLaterIsPickedUpWithinTheBackoffCap(t *testing.T) {
	pe := newPassEnv(t)
	run, pane := pe.adoptedCodexRun()
	pe.herdr.screens[pane] = "codex 啟動中"
	for range 10 {
		pe.pass.fillCodexRuntime(context.Background(), "local", pe.client())
	}
	pe.herdr.mu.Lock()
	pe.herdr.screens[pane] = "  gpt-6.1-sol high · /tmp · Context 3% used\n"
	pe.herdr.mu.Unlock()
	passes := 0
	for len(pe.models.corrected) == 0 && passes <= 200 {
		pe.pass.fillCodexRuntime(context.Background(), "local", pe.client())
		passes++
	}
	if !reflect.DeepEqual(pe.models.corrected, []string{run}) || passes > 65 {
		t.Fatalf("讀得出來後要在封頂的拍數內校正，實際第 %d 拍：%v", passes, pe.models.corrected)
	}
}

func TestMuseClaudeChildStaysMuseClaudeAfterAdoptionAndReconcile(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	kidPane := pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("alfa", root)
	pe.exec("UPDATE bots SET kind='muse-claude', model='muse-ember-1.1-api' WHERE id=?", parent)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent(parentAgent+"-ember", kidPane, "idle"))
	pe.herdr.argv(kidPane.id, 2, "claude", "--dangerously-skip-permissions", "--model", "muse-ember-1.1")
	pe.hints.claim(parent, kidPane.id)
	pe.mustReconcile()
	kid := pe.kidNamed("ember")
	if kid.Kind != "muse-claude" {
		t.Fatalf("child of a muse-claude parent must be adopted as muse-claude, got %+v", kid)
	}
	pe.mustReconcile()
	if got := pe.botRow(kid.ID); got.Kind != "muse-claude" {
		t.Fatalf("a later reconcile pass must not rewrite muse-claude to claude: %+v", got)
	}
}

func TestNativeClaudeChildStaysClaudeAfterAdoptionAndReconcile(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	kidPane := pe.herdr.split(root)
	parent, parentAgent := pe.parentAt("beta", root)
	pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent(parentAgent+"-plain", kidPane, "idle"))
	pe.herdr.argv(kidPane.id, 2, "claude", "--dangerously-skip-permissions", "--model", "opus")
	pe.hints.claim(parent, kidPane.id)
	pe.mustReconcile()
	kid := pe.kidNamed("plain")
	if kid.Kind != "claude" {
		t.Fatalf("native claude child must stay claude, got %+v", kid)
	}
	pe.mustReconcile()
	if got := pe.botRow(kid.ID); got.Kind != "claude" {
		t.Fatalf("native claude child changed kind on a later pass: %+v", got)
	}
}

func TestAChildOfATurboParentDoesNotSaveFableAsItsModel(t *testing.T) {
	for _, c := range []struct {
		name, rev, want string
	}{{"parent launched by turbo", "abc.turbo", "<nil>"}, {"parent not in turbo", "abc", "fable"}} {
		t.Run(c.name, func(t *testing.T) {
			pe := newPassEnv(t)
			_, root := pe.herdr.workspace()
			kidPane := pe.herdr.split(root)
			parent, parentAgent := pe.parentAt("alfa", root)
			pe.exec("UPDATE runs SET policy_rev=? WHERE bot_id=?", c.rev, parent)
			pe.herdr.setAgents(agent(parentAgent, root, "idle"), agent(parentAgent+"-lastq", kidPane, "idle"))
			pe.herdr.argv(root.id, 1, "claude", "--model", "fable")
			pe.herdr.argv(kidPane.id, 2, "claude", "--model", "fable")
			pe.hints.claim(parent, kidPane.id)
			pe.mustReconcile()
			kid := pe.kidsOf(parent)[0]
			got := "<nil>"
			if kid.Model != nil {
				got = *kid.Model
			}
			if got != c.want {
				t.Fatal(got)
			}
		})
	}
}
