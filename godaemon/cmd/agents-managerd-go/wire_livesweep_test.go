package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const liveSweepSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('c','p','c','claude','h1','t','child');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('rc','c','running','idle','pc','test','t');`

type paneReads struct {
	ports.RunPaneReader
	calls []string
}

func (r *paneReads) ReadRunPane(_ context.Context, bot ports.BotID, _ *ports.SessionID, pane string, src ports.PaneReadSource, _ uint32) (*string, error) {
	r.calls = append(r.calls, string(bot)+"/"+pane+"/"+string(src))
	s := "❯ /model sonnet\n  ⎿  Set model to Sonnet 5.5 and saved as your default for new sessions\n"
	return &s, nil
}

func liveSweepCore(t *testing.T) (*core, string) {
	t.Helper()
	live, _ := testdb.Fresh(t, liveSweepSeed)
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	src.Close()
	c, err := buildCoreForTest(t, options{dataDir: live, shadowDB: shadowPath, mode: ports.ModeReplay, port: 7791, exe: "/x/agents-managerd-go", state: appstate.New("")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.state.Stop()
		c.conn.Close()
	})
	return c, live
}

func fileSum(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func TestTheLiveObserverIsBuiltWithoutALoopOfItsOwn(t *testing.T) {
	c, _ := liveSweepCore(t)
	if c.livesweep.observer == nil {
		t.Fatal("livesweep 要接上")
	}
	for _, l := range c.loops {
		if l.name == "live-runtime-sweep" {
			t.Fatal("觀察者由 update watcher 每輪呼叫，不另起迴圈")
		}
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestLiveSweepInShadowWritesOnlyTheShadowDBAndOnlyReadsPanes(t *testing.T) {
	c, live := liveSweepCore(t)
	reads := &paneReads{}
	c.rt.RunPaneReader = reads
	before := fileSum(t, db.Path(live))
	s := c.livesweep.observer
	if s.Claude.(liveClaude).Herdr != nil || s.Grok.(liveGrok).Herdr != nil || s.Agy.(liveAgy).Herdr != nil {
		t.Fatal("巡邏不持 HerdrPort：只經 RunPaneReader 讀畫面，不可能送鍵")
	}
	run := activeRun(t, c, "rc")
	s.Retain(context.Background(), []string{"rc"})
	s.Observe(context.Background(), run, "claude", "❯ /model sonnet\n  ⎿  Set model to Sonnet 5.5 and saved as your default for new sessions\n")
	if len(reads.calls) != 1 || reads.calls[0] != "c/pc/visible" {
		t.Fatalf("畫面由呼叫端給，鎖內只重讀一次 visible：%v", reads.calls)
	}
	var got *db.Run
	if err := c.store.Read(func(q db.CoreConn) error {
		var err error
		got, err = db.Fetch[db.Run](context.Background(), q, "rc")
		return err
	}); err != nil || got == nil || got.RuntimeModel == nil || *got.RuntimeModel != "claude-sonnet-5-5" {
		t.Fatalf("影子 DB 要寫入 runtime_model：%+v %v", got, err)
	}
	if fileSum(t, db.Path(live)) != before {
		t.Fatal("live DB 檔案不可變動")
	}
}

func TestLiveSweepWithoutAPaneReaderDoesNotPanic(t *testing.T) {
	c, _ := liveSweepCore(t)
	c.rt.RunPaneReader = nil
	c.livesweep.observer.Observe(context.Background(), activeRun(t, c, "rc"), "claude", "❯ /model sonnet\n  ⎿  Set model to Sonnet 5.5 and saved as your default for new sessions\n")
}

func activeRun(t *testing.T, c *core, id string) db.Run {
	t.Helper()
	var r *db.Run
	if err := c.store.Read(func(q db.CoreConn) error {
		var err error
		r, err = db.Fetch[db.Run](context.Background(), q, id)
		return err
	}); err != nil || r == nil {
		t.Fatal(err)
	}
	return *r
}

type sessionReads struct {
	ports.RunPaneReader
	got []string
}

func (r *sessionReads) ReadRunPane(_ context.Context, bot ports.BotID, sess *ports.SessionID, pane string, src ports.PaneReadSource, _ uint32) (*string, error) {
	s := "<nil>"
	if sess != nil {
		s = string(*sess)
	}
	r.got = append(r.got, string(bot)+"/"+s+"/"+pane+"/"+string(src))
	out := ""
	return &out, nil
}

func TestGrokAndAgyReadsCarryTheRunsHerdrSession(t *testing.T) {
	c, _ := liveSweepCore(t)
	r := &sessionReads{}
	c.rt.RunPaneReader = r
	s := c.livesweep.observer
	s.Grok.ReadVisible(context.Background(), "rc", "pc", 60)
	s.Agy.Read(context.Background(), "rc", "pc", "recent", 1000)
	if len(r.got) != 2 || r.got[0] != "c/test/pc/visible" || r.got[1] != "c/test/pc/recent" {
		t.Fatalf("要帶 run 的 bot 與 herdr_session：%v", r.got)
	}
}

func TestGrokAndAgyDoNotReadAPaneThatIsNotTheRuns(t *testing.T) {
	c, _ := liveSweepCore(t)
	r := &sessionReads{}
	c.rt.RunPaneReader = r
	s := c.livesweep.observer
	if _, ok := s.Grok.ReadVisible(context.Background(), "rc", "other", 60); ok {
		t.Fatal("grok：pane 不是這個 run 的就不讀")
	}
	if _, ok := s.Agy.Read(context.Background(), "rc", "other", "recent", 1000); ok {
		t.Fatal("agy：pane 不是這個 run 的就不讀")
	}
	if _, ok := s.Agy.Read(context.Background(), "nope", "pc", "visible", 60); ok || len(r.got) != 0 {
		t.Fatalf("找不到 run 就不讀：%v", r.got)
	}
}

func TestLiveSweepAndIdleSleepShareOneBackgroundCounts(t *testing.T) {
	c, _ := liveSweepCore(t)
	if c.bgCounts == nil || c.livesweep.observer.Jobs.Counts != c.bgCounts {
		t.Fatal("巡邏記帳要寫進 core 唯一的一份")
	}
	c.bgCounts.Record("r-shared", 3)
	if n, ok := c.sup.w.Account.BackgroundJobsKnown("r-shared"); !ok || n != 3 {
		t.Fatalf("idlesleep 讀的是同一份：%d %v", n, ok)
	}
}

type argReads struct {
	ports.RunPaneReader
	got  []string
	text string
	err  error
}

func (r *argReads) ReadRunPane(_ context.Context, bot ports.BotID, sess *ports.SessionID, pane string, src ports.PaneReadSource, lines uint32) (*string, error) {
	s := "<nil>"
	if sess != nil {
		s = string(*sess)
	}
	r.got = append(r.got, fmt.Sprintf("%s/%s/%s/%s/%d", bot, s, pane, src, lines))
	t := r.text
	return &t, r.err
}

func TestEveryLiveReadPassesTheRunsBotSessionPaneSourceAndLines(t *testing.T) {
	c, _ := liveSweepCore(t)
	r := &argReads{text: "x"}
	c.rt.RunPaneReader = r
	o, ctx := c.livesweep.observer, context.Background()
	pane := "pc"
	o.Grok.ReadVisible(ctx, "rc", "pc", 60)
	o.Agy.Read(ctx, "rc", "pc", "recent", 1000)
	o.Claude.FreshVisible(ctx, db.Run{ID: "rc", BotID: "c", PaneID: &pane, HerdrSession: ptrStr("test")})
	want := []string{"c/test/pc/visible/60", "c/test/pc/recent/1000", "c/test/pc/visible/80"}
	if fmt.Sprint(r.got) != fmt.Sprint(want) {
		t.Fatalf("讀取實參：%v want %v", r.got, want)
	}
}

func TestALiveReadOfARunWithANullPaneOrAReaderErrorFails(t *testing.T) {
	c, _ := liveSweepCore(t)
	r := &argReads{text: "x", err: errors.New("herdr down")}
	c.rt.RunPaneReader = r
	o, ctx := c.livesweep.observer, context.Background()
	if _, ok := o.Agy.Read(ctx, "rc", "pc", "recent", 1000); ok {
		t.Fatal("reader 回錯時就算有文字也不算讀到")
	}
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET pane_id = NULL WHERE id = 'rc'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.err, r.got = nil, nil
	if _, ok := o.Grok.ReadVisible(ctx, "rc", "pc", 60); ok || len(r.got) != 0 {
		t.Fatalf("pane 為 NULL 的 run 不讀：%v", r.got)
	}
}

func TestTheLiveLockExcludesAnotherHolderOfTheSameBot(t *testing.T) {
	c, _ := liveSweepCore(t)
	if c.rt.BotLock == nil {
		c.rt.BotLock = appstate.NewBotLocks()
	}
	unlock, err := c.livesweep.observer.Grok.LockBot(context.Background(), "c")
	if err != nil {
		t.Fatal(err)
	}
	if g, ok := c.rt.BotLock.TryLockBot("c"); ok {
		g.Unlock()
		t.Fatal("持鎖時同一顆 bot 拿不到鎖")
	}
	unlock()
	g, ok := c.rt.BotLock.TryLockBot("c")
	if !ok {
		t.Fatal("放鎖後拿得到")
	}
	g.Unlock()
}

func ptrStr(s string) *string { return &s }
