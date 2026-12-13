package main

import (
	"context"
	"errors"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/attachsweep"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/sendwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestLifecycleRunIsWiredIntoTheCore(t *testing.T) {
	c := shadowCore(t, nil)
	w := c.lcRun
	if w.run == nil || w.start == nil || w.stop == nil || w.purger == nil || w.counts == nil || w.alerts == nil || w.peers == nil || w.auth == nil {
		t.Fatalf("lcRun = %+v", w)
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	if _, pending := pendingPorts["CaptureParser"]; pending {
		t.Error("CaptureParser 還登記在 pendingPorts")
	}
	if c.rt.CaptureParser == nil || c.rt.CaptureParser.PortMode() != ports.ModeReplay {
		t.Error("claude 的 CaptureParser 沒有注入或 mode 不是 Replay")
	}
}

func TestLifecycleRunRegistersItsLoopAndRecoveryStep(t *testing.T) {
	c := shadowCore(t, nil)
	var loops []string
	for _, l := range c.loops {
		if knownLoops[l.name] == "W1A" {
			loops = append(loops, l.name)
		}
	}
	if !slices.Equal(loops, []string{"bot-trash-gc", "agy-images-collect", "attach-sweep", "survey-watcher", "meta-api-autostop"}) {
		t.Errorf("W1A loops = %v", loops)
	}
	for _, name := range []string{"agy-images-collect", "survey-watcher"} {
		if _, gap := runGaps[name]; gap {
			t.Errorf("%s 已接上卻還在 runGaps", name)
		}
		if knownLoops[name] != "W1A" {
			t.Errorf("迴圈 %s 沒登記在 knownLoops", name)
		}
	}
	found := false
	for _, s := range c.recover {
		if s.name == "purge_deleted_bot_dirs" {
			found = s.order == 140
		}
	}
	if !found {
		t.Error("復原步驟 140 purge_deleted_bot_dirs 沒登記")
	}
	found = false
	for _, s := range c.recover {
		if s.name == "attach_reconcile_orphans" {
			found = s.order == 170
		}
	}
	if !found {
		t.Error("復原步驟 170 attach_reconcile_orphans 沒登記")
	}
}

func TestShadowModeAttachmentCleanupNeverDeletesRealFiles(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "orphan.png")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.lcRun.run.Base.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('ap','/p','p','local','t');
			INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('ab','ap','a','claude','h','t');
			INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, state, created_at)
			VALUES ('a1','ab','o.png','image/png',1,?,?,'local','staging','t'), ('a2','ab','o.png','image/png',1,?,?,'local','ready','2000-01-01T00:00:00.000Z')`, file, file, file, file)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, s := range c.recover {
		if s.name == "attach_reconcile_orphans" {
			if err := s.run(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n := attachsweep.SweepUnreferenced(ctx, c.lcRun.run.Base.AttachDeps(), attachsweep.UnreferencedKeepSecs); n != 0 {
		t.Fatalf("shadow 模式清掉了 %d 筆", n)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("shadow 模式刪掉了真的附件檔：%v", err)
	}
}

func TestLifecycleRunFailsClosedWhileOtherDomainsAreMissing(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	if _, err := c.lcRun.start.StartBot(ctx, "nope"); err == nil {
		t.Error("不存在的 bot 開得起來")
	}
	if _, err := c.lcRun.run.Setup.Hosts.Home(ctx, ports.HostFence{HostID: "local"}); err == nil {
		t.Error("hostauth 還沒接線卻回了 home")
	}
	c.lcRun.auth.set(func() runwire.Authority { return nil })
	if _, err := c.lcRun.run.Setup.Hosts.Home(ctx, ports.HostFence{HostID: "local"}); err == nil {
		t.Error("hostauth 是 nil 卻回了 home")
	}
	c.lcRun.run.SetDefaultConnected(ctx, true)
	if !c.lcRun.run.DefaultConnected.Get() {
		t.Error("DefaultConnected 沒寫進 lcaux 的旗標")
	}
	if err := c.lcRun.run.SyncDefault(ctx); err != nil {
		t.Errorf("shadow 是隔離實例，SyncDefault 應直接略過：%v", err)
	}
	deps := c.lcRun.run.DefaultSession
	deps.Isolated = false
	if err := lcaux.SyncDefaultSession(ctx, deps); !errors.Is(err, runwire.ErrNotWired) {
		t.Errorf("default session 的 herdr 還沒接線，SyncDefault err = %v", err)
	}
	runChildAlerts{c}.Forget("b")
}

func TestLifecycleRunRecoveryStepRunsOnTheShadowDB(t *testing.T) {
	c := shadowCore(t, nil)
	for _, s := range c.recover {
		if s.name == "purge_deleted_bot_dirs" {
			if err := s.run(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !db.IsShadow(c.conn) {
		t.Fatal("core 的連線不是 shadow")
	}
}

func runState(t *testing.T, c *core, run string) string {
	t.Helper()
	var state string
	if err := c.conn.QueryRowContext(context.Background(), "SELECT state FROM runs WHERE id = ?", run).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestRunExitsReportTheQueueOutcomeToTheEventsDomain(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	if c.events.in.Exits == nil {
		t.Fatal("events.in.Exits 沒接上")
	}
	exits := c.events.in.Exits
	if exits.MarkRunExited(ctx, "missing", "pane exited") {
		t.Error("不存在的 run 是已結束，不該要求重試")
	}
	seedRunningBot(t, c)
	if exits.MarkRunExited(ctx, "r1", "pane exited") {
		t.Error("寫成 exited 的 run 不該回報沒記錄")
	}
	if got := runState(t, c, "r1"); got != "exited" {
		t.Fatalf("run state = %s", got)
	}
	if exits.MarkRunExited(ctx, "r1", "pane exited") {
		t.Error("已結束的 run 不該要求重試")
	}
	for exit, notRecorded := range map[queue.RunExit]bool{queue.ExitRecorded: false, queue.ExitTurnOwed: false, queue.ExitAlreadyEnded: false, queue.ExitNotRecorded: true} {
		c.lcRun.peers.MarkRunExited = func(context.Context, ports.RunID, string) queue.RunExit { return exit }
		if got := exits.MarkRunExited(ctx, "r1", "pane exited"); got != notRecorded {
			t.Errorf("exit %v：notRecorded = %v", exit, got)
		}
	}
}

func TestRunExitsReportAFailedWriteAsNotRecorded(t *testing.T) {
	c := shadowCore(t, nil)
	seedRunningBot(t, c)
	c.conn.Close()
	if !c.events.in.Exits.MarkRunExited(context.Background(), "r1", "pane exited") {
		t.Fatal("讀寫失敗時 MarkRunExited 必須回報沒記錄，W8 才會重試")
	}
}

func TestRunAndSendDomainsShareTheSameServices(t *testing.T) {
	c := shadowCore(t, nil)
	p, w := c.lcRun.peers, c.lcSend.send
	if p.Queue == nil || p.Queue() != w.Queue || w.Queue == nil {
		t.Fatal("run 的 peers.Queue 要是 send 建好的 queue.Service")
	}
	if p.Prompt == nil || p.Prompt() != w.Orchestrator || p.Prompts == nil || p.Prompts() != w.Prompts || p.Nudger == nil || p.Nudger() != w.Nudger {
		t.Fatal("run 的 Prompt／Prompts／Nudger 要是 send 建好的同一顆")
	}
	if c.lcSend.peers.Stop != sendwire.StopService(c.lcRun.stop) || c.lcSend.peers.StartBot == nil {
		t.Fatal("send 的 Stop／StartBot 要是 run 建好的服務")
	}
	for _, name := range []string{"peers.Queue", "peers.Prompt"} {
		if _, gap := runGaps[name]; gap {
			t.Errorf("%s 已接上卻還在 runGaps", name)
		}
	}
	ctx := db.WithWriteTxBudget(context.Background(), c.bgWait)
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','send','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('q','c','web','queued','pending','2026-01-01T00:00:00.000Z');`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	revoked, err := (runwire.LateQueue{B: c.lcRun.run.Base}).RevokeQueuedTurn(ctx, "q", "test")
	if err != nil || !revoked {
		t.Fatalf("run 領域撤回 queued turn 要走到 send 的 queue：%v %v", revoked, err)
	}
	var status string
	if err := c.conn.QueryRowContext(ctx, "SELECT status FROM turns WHERE id = 'q'").Scan(&status); err != nil || status == "queued" {
		t.Fatalf("turn status = %q, %v", status, err)
	}
}

func TestEventsInputsFromTheRunDomainAreWired(t *testing.T) {
	c := shadowCore(t, nil)
	in := c.events.in
	if in.ChildAlerts == nil || in.Exits == nil || in.DefaultConnected == nil || in.SyncDefault == nil {
		t.Fatal("ChildAlerts／Exits／DefaultConnected／SyncDefault 要由 W1A 接上")
	}
	for _, name := range []string{"ChildAlerts", "Exits", "DefaultConnected", "SyncDefault"} {
		if _, pending := pendingEventInputs[name]; pending {
			t.Errorf("%s 已接上卻還在 pendingEventInputs", name)
		}
	}
	in.DefaultConnected(context.Background(), true)
	if !c.lcRun.run.DefaultConnected.Get() {
		t.Error("events 的 DefaultConnected 沒寫到 lcaux 旗標")
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
}
