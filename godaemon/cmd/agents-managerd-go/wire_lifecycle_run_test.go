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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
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
	for _, name := range []string{"ChildAlerts", "Exits", "DefaultConnected", "SyncDefault"} {
		if _, pending := pendingEventInputs[name]; pending {
			t.Errorf("events.in.%s 還登記在 pendingEventInputs", name)
		}
	}
	if c.events.in.ChildAlerts == nil || c.events.in.Exits == nil || c.events.in.DefaultConnected == nil || c.events.in.SyncDefault == nil {
		t.Error("W1A 的事件輸入沒有指派")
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
	if !slices.Equal(loops, []string{"bot-trash-gc", "attach-sweep"}) {
		t.Errorf("W1A loops = %v", loops)
	}
	for _, name := range []string{"agy-images-collect", "survey-watcher"} {
		if runGaps[name] == "" || knownLoops[name] != "W1A" {
			t.Errorf("沒登記的迴圈 %s 要在 runGaps 寫明原因", name)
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
	if !c.events.in.Exits.MarkRunExited(ctx, "r", "pane closed") {
		t.Error("queue 還沒接線，MarkRunExited 卻回報已記錄")
	}
	recorded := false
	c.lcRun.peers.MarkRunExited = func(context.Context, ports.RunID, string) { recorded = true }
	if c.events.in.Exits.MarkRunExited(ctx, "r", "pane closed") || !recorded {
		t.Error("接上 peer 後 MarkRunExited 沒轉送")
	}
	if _, err := c.lcRun.run.Setup.Hosts.Home(ctx, ports.HostFence{HostID: "local"}); err == nil {
		t.Error("hostauth 還沒接線卻回了 home")
	}
	c.lcRun.auth.set(func() runwire.Authority { return nil })
	if _, err := c.lcRun.run.Setup.Hosts.Home(ctx, ports.HostFence{HostID: "local"}); err == nil {
		t.Error("hostauth 是 nil 卻回了 home")
	}
	c.events.in.DefaultConnected(ctx, true)
	if !c.lcRun.run.DefaultConnected.Get() {
		t.Error("DefaultConnected 沒寫進 lcaux 的旗標")
	}
	if err := c.events.in.SyncDefault(ctx); err != nil {
		t.Errorf("shadow 是隔離實例，SyncDefault 應直接略過：%v", err)
	}
	deps := c.lcRun.run.DefaultSession
	deps.Isolated = false
	if err := lcaux.SyncDefaultSession(ctx, deps); !errors.Is(err, runwire.ErrNotWired) {
		t.Errorf("default session 的 herdr 還沒接線，SyncDefault err = %v", err)
	}
	c.events.in.ChildAlerts.Forget("b")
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

func TestShadowModeHookInstallsNeverWriteTheHome(t *testing.T) {
	c := shadowCore(t, nil)
	base := c.lcRun.run.Base
	home := t.TempDir()
	base.Home, base.GrokHome = home, ""
	ctx := context.Background()
	if err := (runwire.SetupCLIHooks{B: base}).InstallLocalAgy(ctx); err == nil {
		t.Fatal("shadow 模式寫進了家目錄的 agy 設定")
	}
	if err := (runwire.SetupCLIHooks{B: base}).InstallLocalGrok(ctx, map[string]string{}); err == nil {
		t.Fatal("shadow 模式寫進了家目錄的 grok 設定")
	}
	codexHome := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "hooks.json"), []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"user"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (runwire.SetupCodexHooks{B: base}).ReconcileLocal(ctx, codexHome, false); err != nil {
		t.Fatal(err)
	}
	var found []string
	if err := filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			found = append(found, p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0] != filepath.Join(codexHome, "hooks.json") {
		t.Fatalf("家目錄多了檔案：%v", found)
	}
	for _, s := range c.recover {
		if s.name == "grok_agy_hook_heal" {
			if err := s.run(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
}
