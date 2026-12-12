package main

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
)

var setupSupervisorValues = config.SupervisorCfg{
	NotifyIntervalSecs: 11, NotifyAckDeadlineSecs: 23, NotifyMaxAttempts: 4,
	HostDisconnectedSecs: 31, BotStoppedSecs: 47, AssignmentStalledSecs: 59,
	AssignmentQueueWaitSecs: 7, ResponderBatchSecs: 71, ResponderMaxBackoffSecs: 89,
}

func setupSupervisorTOML(s config.SupervisorCfg) string {
	return fmt.Sprintf(`[supervisor]
notify_interval_secs = %d
notify_ack_deadline_secs = %d
notify_max_attempts = %d
host_disconnected_secs = %d
bot_stopped_secs = %d
assignment_stalled_secs = %d
assignment_queue_wait_secs = %d
responder_batch_secs = %d
responder_max_backoff_secs = %d
`, s.NotifyIntervalSecs, s.NotifyAckDeadlineSecs, s.NotifyMaxAttempts, s.HostDisconnectedSecs, s.BotStoppedSecs, s.AssignmentStalledSecs, s.AssignmentQueueWaitSecs, s.ResponderBatchSecs, s.ResponderMaxBackoffSecs)
}

func assertSetupSupervisorConsumers(t *testing.T, c *core, want config.SupervisorCfg) {
	t.Helper()
	ctl := c.supervisorControllerConfig()
	expectedCTL := controller.Config{NotifyIntervalSecs: want.NotifyIntervalSecs, NotifyAckDeadlineSecs: want.NotifyAckDeadlineSecs, NotifyMaxAttempts: want.NotifyMaxAttempts, AssignmentQueueWaitSecs: want.AssignmentQueueWaitSecs}
	if ctl != expectedCTL {
		t.Errorf("controller config = %+v, want %+v", ctl, expectedCTL)
	}
	h := c.sup.w.Health.Thresholds()
	if h.HostDisconnectedSecs != int64(want.HostDisconnectedSecs) || h.BotStoppedSecs != int64(want.BotStoppedSecs) || h.AssignmentStalledSecs != int64(want.AssignmentStalledSecs) || h.NotifyMaxAttempts != want.NotifyMaxAttempts || h.ApprovalStalledSecs != supwire.ApprovalStalledAfterSecs {
		t.Errorf("health thresholds = %+v for config %+v", h, want)
	}
	notify := c.sup.w.ResponderDeps().Config()
	expectedNotify := responder.NotifyConfig{BatchSecs: want.ResponderBatchSecs, MaxBackoffSecs: want.ResponderMaxBackoffSecs}
	if notify != expectedNotify {
		t.Errorf("responder config = %+v, want %+v", notify, expectedNotify)
	}
}

func TestSupervisorControllerHealthAndResponderReadAllNineConfiguredFields(t *testing.T) {
	c := shadowCore(t, nil)
	clock := portstest.NewFakeClock(946684800000)
	c.rt.Clock = clock
	ledgerConfig(t, c, setupSupervisorTOML(setupSupervisorValues))
	if err := wireSupervisor(c); err != nil {
		t.Fatal(err)
	}
	assertSetupSupervisorConsumers(t, c, setupSupervisorValues)

	seedTurnBot(t, c, "")
	created := clock.Now().Add(-8 * time.Second).UTC().Format(time.RFC3339Nano)
	wireExec(t, c, `INSERT INTO supervisors(id,bot_id,project_id,created_at,updated_at) VALUES ('AGM','b','p','1999-01-01','1999-01-01')`)
	wireExec(t, c, `INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at,prompt_text) VALUES ('q','c','web','queued','pending',?,'test prompt')`, created)
	wireExec(t, c, `INSERT INTO supervisor_assignments(id,supervisor_id,target_bot_id,client_request_id,text,status,delivery,turn_id,created_at,updated_at)
  VALUES ('a','AGM','b','request','test prompt','delivered','queued','q',?,?)`, created, created)
	before := c.deny.Calls()
	c.sup.w.Controller.BlockStaleQueues(t.Context())
	if got := l3Rows(t, c, "SELECT status FROM supervisor_assignments WHERE id='a'"); !slices.Equal(got, []string{"blocked"}) {
		t.Fatalf("wired controller did not apply the seven-second queue limit: %v", got)
	}
	if c.deny.Calls() != before {
		t.Fatalf("queue limit attempted %d external calls", c.deny.Calls()-before)
	}
}

func TestSupervisorNotifyMaxAttemptsClampsToOneForControllerAndHealth(t *testing.T) {
	c := shadowCore(t, nil)
	raw := setupSupervisorValues
	raw.NotifyMaxAttempts = 0
	ledgerConfig(t, c, setupSupervisorTOML(raw))
	raw.NotifyMaxAttempts = 1
	assertSetupSupervisorConsumers(t, c, raw)
}

func TestSupervisorConsumersSeeManualEditsOnlyAfterAStoreWrite(t *testing.T) {
	c := shadowCore(t, nil)
	path := ledgerConfig(t, c, setupSupervisorTOML(setupSupervisorValues))
	next := setupSupervisorValues
	next.NotifyIntervalSecs = 113
	next.HostDisconnectedSecs = 127
	next.ResponderBatchSecs = 137
	if err := os.WriteFile(path, []byte("[server]\nlisten='127.0.0.1:9'\n"+setupSupervisorTOML(next)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.hosts.cfg.Fresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertSetupSupervisorConsumers(t, c, setupSupervisorValues)
	if err := c.hosts.cfg.Update(t.Context(), func(cfg *config.Config) error { cfg.Server.Listen = "127.0.0.1:10"; return nil }); err != nil {
		t.Fatal(err)
	}
	assertSetupSupervisorConsumers(t, c, next)
}

func TestSupervisorConsumersKeepTheLastGoodConfigWhenTheFileIsBroken(t *testing.T) {
	c := shadowCore(t, nil)
	path := ledgerConfig(t, c, setupSupervisorTOML(setupSupervisorValues))
	if err := os.WriteFile(path, []byte("[supervisor\nnotify_max_attempts = broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.hosts.cfg.Fresh(t.Context()); err != nil {
		t.Fatalf("reading a malformed edit lost the loaded config: %v", err)
	}
	assertSetupSupervisorConsumers(t, c, setupSupervisorValues)
}
