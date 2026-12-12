package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
)

const sup19Distinct = `[supervisor]
notify_interval_secs = 111
notify_ack_deadline_secs = 222
notify_max_attempts = 3
host_disconnected_secs = 44
bot_stopped_secs = 55
assignment_stalled_secs = 66
assignment_queue_wait_secs = 77
responder_batch_secs = 88
responder_max_backoff_secs = 99
`

func shadowCoreWithConfig(t *testing.T, toml string) *core {
	t.Helper()
	opts := shadowOptions(t)
	root, err := shadowRootOf(opts.shadowDB, opts.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.state.Stop()
		c.conn.Close()
	})
	return c
}

func TestTheSupervisorSettingsFollowTheSupervisorSectionFieldByField(t *testing.T) {
	c := shadowCoreWithConfig(t, sup19Distinct)
	seen := map[string]bool{}
	for _, v := range []string{"111", "222", "3", "44", "55", "66", "77", "88", "99"} {
		if seen[v] {
			t.Fatalf("前提：九個欄位要各給不同的值，%s 重複", v)
		}
		seen[v] = true
	}

	ctl := c.supervisorControllerConfig()
	if ctl.NotifyIntervalSecs != 111 || ctl.NotifyAckDeadlineSecs != 222 || ctl.NotifyMaxAttempts != 3 || ctl.AssignmentQueueWaitSecs != 77 {
		t.Fatalf("controller 讀到的設定 = %+v", ctl)
	}
	th := c.supervisorThresholds()
	if th.HostDisconnectedSecs != 44 || th.BotStoppedSecs != 55 || th.AssignmentStalledSecs != 66 || th.NotifyMaxAttempts != 3 {
		t.Fatalf("health 讀到的門檻 = %+v", th)
	}
	if th.NotifyMaxAttempts != ctl.NotifyMaxAttempts {
		t.Fatalf("controller 與 health 讀到的 notify_max_attempts 不同：%d 對 %d", ctl.NotifyMaxAttempts, th.NotifyMaxAttempts)
	}
	if th.ApprovalStalledSecs != supwire.ApprovalStalledAfterSecs {
		t.Fatalf("approval stalled 不屬於 [supervisor]，仍用固定值：%d", th.ApprovalStalledSecs)
	}
	rn := c.responderNotifyConfig()
	if rn.BatchSecs != 88 || rn.MaxBackoffSecs != 99 {
		t.Fatalf("responder 讀到的設定 = %+v", rn)
	}
}

func TestNotifyMaxAttemptsZeroIsClampedToOneForEveryConsumer(t *testing.T) {
	zero := strings.Replace(sup19Distinct, "notify_max_attempts = 3", "notify_max_attempts = 0", 1)
	c := shadowCoreWithConfig(t, zero)
	raw, err := os.ReadFile(c.hosts.cfg.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "notify_max_attempts = 0") {
		t.Fatalf("前提：檔案裡寫的是原始的 0：\n%s", raw)
	}
	if got := c.supervisorControllerConfig().NotifyMaxAttempts; got != 1 {
		t.Fatalf("controller 的 notify_max_attempts = %d，want 夾到 1", got)
	}
	if got := c.supervisorThresholds().NotifyMaxAttempts; got != 1 {
		t.Fatalf("health 的 notify_max_attempts = %d，want 夾到 1", got)
	}
}

func TestAHandEditOfTheSupervisorSectionDoesNotTakeEffectWhileRunning(t *testing.T) {
	c := shadowCoreWithConfig(t, sup19Distinct)
	path := c.hosts.cfg.Path()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(raw), "notify_interval_secs = 111", "notify_interval_secs = 999", 1)
	if edited == string(raw) {
		t.Fatalf("前提：檔案裡要找得到 notify_interval_secs = 111：\n%s", raw)
	}
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.supervisorControllerConfig().NotifyIntervalSecs; got != 111 {
		t.Fatalf("手改檔案後立即生效（want 還是 111）：%d", got)
	}
	if got := c.supervisorThresholds().HostDisconnectedSecs; got != 44 {
		t.Fatalf("手改檔案後 health 的門檻就變了：%d", got)
	}
}

func TestABrokenConfigFileKeepsTheInMemorySupervisorSettings(t *testing.T) {
	ctx := context.Background()
	c := shadowCoreWithConfig(t, sup19Distinct)
	path := c.hosts.cfg.Path()
	broken := []byte("[supervisor\nnotify_interval_secs = = =\n")
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatal(err)
	}

	ctl := c.supervisorControllerConfig()
	if ctl.NotifyIntervalSecs != 111 || ctl.NotifyAckDeadlineSecs != 222 {
		t.Fatalf("檔案改壞後要沿用記憶體那份，不能退回預設（預設是 600／1800）：%+v", ctl)
	}
	th := c.supervisorThresholds()
	if th.HostDisconnectedSecs != 44 || th.NotifyMaxAttempts != 3 {
		t.Fatalf("檔案改壞後 health 的門檻 = %+v", th)
	}
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		cfg.Supervisor.NotifyIntervalSecs = 1
		return nil
	}); err == nil {
		t.Fatal("檔案改壞時寫入要被拒絕，不能覆蓋使用者的檔案")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != string(broken) {
		t.Fatalf("改壞的檔案不能被覆蓋：%q %v", raw, err)
	}
}
