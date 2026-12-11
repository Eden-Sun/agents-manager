package core

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func (e *coreEnv) hideTable(name string) func() {
	e.t.Helper()
	raw, err := sql.Open("sqlite", "file:"+e.path)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := raw.Exec("ALTER TABLE " + name + " RENAME TO hidden_" + name); err != nil {
		e.t.Fatal(err)
	}
	var once sync.Once
	show := func() {
		once.Do(func() {
			if _, err := raw.Exec("ALTER TABLE hidden_" + name + " RENAME TO " + name); err != nil {
				e.t.Error(err)
			}
			_ = raw.Close()
		})
	}
	e.t.Cleanup(show)
	return show
}

func (e *coreEnv) markDeletedOnConfigWrite() {
	e.cfg.onDelete = func(id string) {
		if id == "p1" {
			e.exec("UPDATE bots SET deleted_at=? WHERE project_id='p1' AND managed_by='user' AND deleted_at IS NULL", db.Now())
			e.exec("UPDATE projects SET deleted_at=? WHERE id='p1'", db.Now())
			return
		}
		e.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), id)
	}
}

func TestAnUnreadableRunStateRefusesTheDeleteBeforeAnythingIsDecided(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.running("b1")
	show := e.hideTable("runs")
	_, err := e.call(user, deleteBotRoute, "DELETE", "/api/bots/b1", "")
	show()
	wantLc(t, err, ports.LcUpstream, "")
	if e.deletedAt("b1") || len(e.cfg.deleted) != 0 || len(e.del.events) != 0 || e.runState("b1") != "running" {
		t.Fatalf("nothing may be decided: cfg=%v events=%v", e.cfg.deleted, e.del.events)
	}
}

func TestAFailedStopThatCannotReadTheRunKeepsTheDir(t *testing.T) {
	e := newCoreEnv(t)
	e.markDeletedOnConfigWrite()
	e.userBot("b1", "alfa")
	e.running("b1")
	var show func()
	e.del.onStop = func(string) { show = e.hideTable("runs") }
	e.del.stopErr = errors.New("host unreachable")
	out, err := e.call(user, deleteBotRoute, "DELETE", "/api/bots/b1", "")
	show()
	if err != nil {
		t.Fatal(err)
	}
	kept := out["kept_dirs"].([]any)
	if len(kept) != 1 || kept[0].(map[string]any)["reason"] != "run_state_unreadable" || kept[0].(map[string]any)["bot_id"] != "b1" {
		t.Fatal(out)
	}
	if e.del.has("purge:b1") || !e.deletedAt("b1") || e.runState("b1") != "running" {
		t.Fatalf("decided, but the dir and the unreadable run stay: %v", e.del.events)
	}
}

func TestAStopWhoseResultCannotBeReadBackKeepsTheDir(t *testing.T) {
	e := newCoreEnv(t)
	e.markDeletedOnConfigWrite()
	e.userBot("b1", "alfa")
	e.running("b1")
	var show func()
	e.del.stopKeeps = true
	e.del.onStop = func(string) { show = e.hideTable("runs") }
	out, err := e.call(user, deleteBotRoute, "DELETE", "/api/bots/b1", "")
	show()
	if err != nil {
		t.Fatal(err)
	}
	if kept := out["kept_dirs"].([]any); kept[0].(map[string]any)["reason"] != "run_state_unreadable" || e.del.has("purge:b1") {
		t.Fatal(out, e.del.events)
	}
}

func TestARemoteProjectDeleteReadsItsHostBeforeDecidingAndNeverPurgesLocally(t *testing.T) {
	e := newCoreEnv(t)
	e.childBot("kid", "nobody")
	e.exec("UPDATE projects SET host='remote1' WHERE id='p1'")
	show := e.hideTable("projects")
	_, err := e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
	show()
	wantLc(t, err, ports.LcUpstream, "")
	if e.deletedAt("kid") || len(e.del.events) != 0 {
		t.Fatal(e.del.events)
	}
	var showAgain func()
	e.cfg.onDelete = func(string) { showAgain = e.hideTable("projects") }
	_, _ = e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
	showAgain()
	if len(e.del.purgeHosts) == 0 || slices.ContainsFunc(e.del.purgeHosts, func(h string) bool { return h != "remote1" }) {
		t.Fatalf("every purge goes to the host read before the decision: %v", e.del.purgeHosts)
	}
}

func TestDeletingAProjectRevokesItsShareCapabilities(t *testing.T) {
	e := newCoreEnv(t)
	e.markDeletedOnConfigWrite()
	e.userBot("b1", "alfa")
	if _, err := e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", ""); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.del.revoked, []string{"p1"}) {
		t.Fatal(e.del.revoked)
	}
}

type churningLocks struct {
	ports.BotLock
	adopt func(n int)
	n     int
}

func (c *churningLocks) LockBotsInOrder(ctx context.Context, ids []ports.BotID) (ports.BotLockSet, error) {
	c.adopt(c.n)
	c.n++
	return c.BotLock.LockBotsInOrder(ctx, ids)
}

func TestChildrenThatKeepChangingRefuseBothDeletesAfterThreeTries(t *testing.T) {
	for _, c := range []struct {
		h    handlerFunc
		path string
	}{{deleteBotRoute, "/api/bots/b1"}, {deleteProjectRoute, "/api/projects/p1"}} {
		e := newCoreEnv(t)
		e.userBot("b1", "alfa")
		locks := &churningLocks{BotLock: portstest.NewFakeBotLock()}
		locks.adopt = func(n int) { e.childBot("churn-"+string(rune('a'+n)), "b1") }
		e.rt.Locks = locks
		_, err := e.call(user, c.h, "DELETE", c.path, "")
		wantLc(t, err, ports.LcConflict, "children_changed")
		if locks.n != 3 || len(e.del.events) != 0 || len(e.cfg.deleted) != 0 {
			t.Fatalf("%s: tries=%d events=%v", c.path, locks.n, e.del.events)
		}
	}
}

func TestTwoDeletesAtOnceEachRemoveOnlyTheirOwnBot(t *testing.T) {
	e := newCoreEnv(t)
	e.markDeletedOnConfigWrite()
	for _, id := range []string{"a", "b", "c", "d"} {
		e.userBot(id, id)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, id := range []string{"a", "b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.call(user, deleteBotRoute, "DELETE", "/api/bots/"+id, "")
		}()
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	got := slices.Clone(e.cfg.deleted)
	slices.Sort(got)
	if !slices.Equal(got, []string{"bot:a", "bot:b"}) || e.deletedAt("c") || e.deletedAt("d") {
		t.Fatal(got)
	}
}

func TestAProjectDeleteAndAParentDeleteNeverDeadlock(t *testing.T) {
	for round := 0; round < 10; round++ {
		e := newCoreEnv(t)
		e.markDeletedOnConfigWrite()
		e.userBot("zz-parent", "alfa")
		e.childBot("aa-child", "zz-parent")
		done := make(chan error, 2)
		go func() { _, err := e.call(user, deleteBotRoute, "DELETE", "/api/bots/zz-parent", ""); done <- err }()
		go func() { _, err := e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", ""); done <- err }()
		var errs []error
		for range 2 {
			select {
			case err := <-done:
				errs = append(errs, err)
			case <-time.After(5 * time.Second):
				t.Fatalf("round %d: the two deletes wait on each other", round)
			}
		}
		if errs[0] != nil && errs[1] != nil {
			t.Fatalf("round %d: %v", round, errs)
		}
		if !e.deletedAt("zz-parent") || !e.deletedAt("aa-child") {
			t.Fatalf("round %d", round)
		}
	}
}

func TestAProjectDeleteNeverRemovesABotThatJustStarted(t *testing.T) {
	for round := 0; round < 10; round++ {
		e := newCoreEnv(t)
		e.markDeletedOnConfigWrite()
		e.userBot("b1", "alfa")
		start := make(chan struct{})
		started := make(chan bool, 1)
		go func() {
			<-start
			g, err := e.rt.Locks.LockBot(context.Background(), "b1")
			if err != nil {
				started <- false
				return
			}
			defer g.Unlock()
			if e.deletedAt("b1") {
				started <- false
				return
			}
			time.Sleep(10 * time.Millisecond)
			e.running("b1")
			started <- true
		}()
		deleted := make(chan error, 1)
		go func() {
			<-start
			time.Sleep(3 * time.Millisecond)
			_, err := e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
			deleted <- err
		}()
		close(start)
		ran, err := <-started, <-deleted
		gone := e.deletedAt("b1")
		var live int
		_ = e.conn.QueryRow("SELECT count(*) FROM runs WHERE bot_id='b1' AND state='running'").Scan(&live)
		if gone && live > 0 {
			t.Fatalf("round %d: a running bot was deleted (started=%v err=%v)", round, ran, err)
		}
		if ran != (live > 0) || (err == nil) != gone {
			t.Fatalf("round %d: started=%v live=%d err=%v gone=%v", round, ran, live, err, gone)
		}
	}
}

func TestTheDecisionIsMadeBeforeTheStopSoALaterTomlChangeCannotStrandTheBot(t *testing.T) {
	e := newCoreEnv(t)
	e.markDeletedOnConfigWrite()
	e.userBot("b1", "alfa")
	e.userBot("b2", "bravo")
	e.running("b1")
	e.del.onStop = func(string) { e.cfg.err = errors.New("config changed under us") }
	if _, err := e.call(user, deleteBotRoute, "DELETE", "/api/bots/b1", ""); err != nil {
		t.Fatal(err)
	}
	if !e.deletedAt("b1") || e.runState("b1") == "running" || e.deletedAt("b2") || !slices.Equal(e.cfg.deleted, []string{"bot:b1"}) {
		t.Fatal(e.cfg.deleted)
	}
}

func TestAProjectDeleteReleasesTheBotLocksBeforeAnnouncingIt(t *testing.T) {
	e := newCoreEnv(t)
	e.markDeletedOnConfigWrite()
	e.userBot("b1", "alfa")
	free := false
	e.rt.Emit = func(kind string, _ map[string]any) {
		if kind == "project_changed" {
			g, ok := e.rt.Locks.TryLockBot("b1")
			free = ok
			if ok {
				g.Unlock()
			}
		}
	}
	if _, err := e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", ""); err != nil || !free {
		t.Fatalf("free=%v err=%v", free, err)
	}
}

func TestProjectCreateRefusesRelativePathsFilesAndControlCharactersAndTrimsTheLabel(t *testing.T) {
	e := newCoreEnv(t)
	dir := t.TempDir()
	file := dir + "/f"
	if err := writeFile(file); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"path":"."}`, `{"path":".."}`, `{"path":"relative/dir"}`, `{"path":"` + file + `"}`,
		`{"path":"` + dir + `","label":"bad\nlabel"}`, `{"path":"` + dir + `","label":"x\u202ey"}`, `{"path":"relative/dir","host":"far"}`} {
		_, err := e.call(user, postProject, "POST", "/api/projects", body)
		wantLc(t, err, ports.LcBad, "")
	}
	if len(e.cfg.created) != 0 {
		t.Fatal(e.cfg.created)
	}
	for _, c := range []struct{ label, want string }{{"  spaced  ", "spaced"}, {"   ", ""}, {" fine 專案 ", "fine 專案"}} {
		d := t.TempDir()
		if _, err := e.call(user, postProject, "POST", "/api/projects", `{"path":"`+d+`","label":"`+c.label+`"}`); err != nil {
			t.Fatal(err)
		}
		got := e.cfg.created[len(e.cfg.created)-1].Label
		want := c.want
		if want == "" {
			canon, _ := canonicalPath(d)
			want = defaultLabel(canon)
		}
		if got != want {
			t.Errorf("%q: %q", c.label, got)
		}
	}
	long := ""
	for range 64 {
		long += "長"
	}
	if _, err := e.call(user, postProject, "POST", "/api/projects", `{"path":"`+t.TempDir()+`","label":" `+long+` "}`); err != nil {
		t.Fatal("64 characters after the trim fit:", err)
	}
	e.userBot("b0", "x")
	_, err := e.call(user, patchProject, "PATCH", "/api/projects/p1", `{"label":"a\u001bb"}`)
	wantLc(t, err, ports.LcBad, "")
}

func TestABusyClaudeDefersOneFieldAndAsksForRestartOnASecond(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.running("b1")
	e.patch.outcome = LiveOutcome{Kind: LiveFailed, Reason: "busy"}
	e.patch.deferOK = true
	first, err := e.patchAs(user, "b1", `{"model":"claude-opus-5-5"}`)
	if err != nil || first["live_apply"].(map[string]any)["deferred"] != true || first["needs_restart"] != false {
		t.Fatal(first, err)
	}
	e.patch.deferOK = false
	second, _ := e.patchAs(user, "b1", `{"effort":"low"}`)
	if second["live_apply"].(map[string]any)["deferred"] != false || second["needs_restart"] != true {
		t.Fatal(second)
	}
}

func TestALiveApplyWithAFailedRuntimeWriteIsNotReportedAsApplied(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.running("b1")
	e.patch.outcome = LiveOutcome{Kind: LiveBookkeepingPending, Reason: "runtime write failed"}
	out, err := e.patchAs(user, "b1", `{"model":"claude-opus-5-5"}`)
	if err != nil {
		t.Fatal(err)
	}
	la := out["live_apply"].(map[string]any)
	if la["applied"] != false || la["pending_bookkeeping"] != true || la["reason"] != "runtime write failed" || out["needs_restart"] != true {
		t.Fatal(out)
	}
}

func TestLiveApplyIsComparedAgainstTheRevisionTakenBeforeThePatch(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.exec("UPDATE bots SET model='claude-sonnet-4-5' WHERE id='b1'")
	e.running("b1")
	e.patch.outcome = LiveOutcome{Kind: LiveApplied}
	e.cfg.onBotPatch = func(id string, p BotPatch) {
		if p.Model != nil && *p.Model != nil {
			e.exec("UPDATE bots SET model=? WHERE id=?", **p.Model, id)
		}
	}
	if _, err := e.patchAs(user, "b1", `{"model":"claude-opus-5-5"}`); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.patch.baselines, []string{"rev:claude-sonnet-4-5:"}) || !slices.Equal(e.patch.targets, []string{"rev:claude-opus-5-5:"}) {
		t.Fatalf("baseline %v target %v", e.patch.baselines, e.patch.targets)
	}
}

func writeFile(path string) error { return os.WriteFile(path, []byte("x"), 0o600) }

func TestTheFingerprintSerializesAShareFolderObjectSortedEnvAndRawUnicodeLikeSerdeJSON(t *testing.T) {
	e := newCoreEnv(t)
	if _, err := e.add(`{"name":"r1","kind":"claude","share_profile":"restricted","share_folder":{"name":"資料夾","kind":"new"},"client_request_id":"req-s"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.add(`{"name":"p1bot","kind":"claude","persona":" 你好 \"q\"\t","env":{"ZED":"1","ALPHA":"é","MID":"<&>"},"client_request_id":"req-e"}`); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{
		`["p1","r1",false,"claude","claude-opus-5-5",null,false,null,[],false,true,true,null,{},true,{"kind":"new","name":"資料夾"},"restricted",null]`,
		`["p1","p1bot",false,"claude",null,null,false," 你好 \"q\"\t",[],false,true,true,null,{"ALPHA":"é","MID":"<&>","ZED":"1"},false,null,null,null]`,
	} {
		if got := *e.cfg.bots[i].CreateFingerprint; got != want {
			t.Errorf("%d:\n got %s\nwant %s", i, got, want)
		}
	}
}

func TestASecondDeleteOfAnAlreadyDeletedProjectDoesNotAbandonTheCleanupStillOwed(t *testing.T) {
	e := newCoreEnv(t)
	e.markDeletedOnConfigWrite()
	e.userBot("b1", "alfa")
	e.del.shareErr = errors.New("share store down")
	_, err := e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
	wantLc(t, err, ports.LcUpstream, "")
	_, err = e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
	wantLc(t, err, ports.LcNotFound, "")
	if !e.del.has("retry:i-p1") || slices.ContainsFunc(e.del.events, func(ev string) bool { return len(ev) > 7 && ev[:8] == "abandon:" }) {
		t.Fatal(e.del.events)
	}
}
