package main

import (
	"context"
	"database/sql"
	"runtime"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type s15Herdr struct {
	ports.HerdrPort
	calls   int
	fence   ports.HostFence
	session ports.SessionID
	pane    string
}

func (h *s15Herdr) PaneProcessInfo(_ context.Context, fence ports.HostFence, session ports.SessionID, pane string) ([]ports.HerdrProcessInfo, error) {
	h.calls++
	h.fence, h.session, h.pane = fence, session, pane
	return nil, nil
}

func s15Exec(t *testing.T, c *core, stmt string) {
	t.Helper()
	if _, err := c.conn.ExecContext(testCtx(t), stmt); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func s15DDL(t *testing.T, c *core, stmt string) {
	t.Helper()
	var file string
	if err := c.conn.QueryRowContext(testCtx(t), "SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&file); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+file)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.ExecContext(testCtx(t), stmt); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func s15SeedTurn(t *testing.T, c *core) {
	t.Helper()
	s15Exec(t, c, "INSERT INTO conversations(id,bot_id,created_at) VALUES('c1','b1','2026-10-04T10:00:00.000Z')")
	s15Exec(t, c, "INSERT INTO turns(id,conversation_id,run_id,origin,status,created_at) VALUES('t1','c1','r1','web','in_flight','2026-10-04T10:00:00.000Z')")
}

func s15Delivery(t *testing.T, c *core) string {
	t.Helper()
	var got string
	if err := c.conn.QueryRowContext(testCtx(t), "SELECT delivery FROM turns WHERE id='t1'").Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRestoreAgyEchoReadsThePaneThroughTheCoresOwnHerdrPort(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	c := shadowCore(t, nil)
	fake := &s15Herdr{}
	c.rt.HerdrPort = fake
	fence := ports.HostFence{HostID: "local", Generation: 3}
	c.restoreAgyEcho(testCtx(t), fence, "am", "p1")
	if fake.calls != 1 || fake.fence != fence || fake.session != "am" || fake.pane != "p1" {
		t.Fatalf("the restore must read the pane through the core's herdr: calls=%d fence=%+v session=%q pane=%q", fake.calls, fake.fence, fake.session, fake.pane)
	}
}

func TestRunExitReachesTheCoresQueueAndRecordsTheRun(t *testing.T) {
	c := shadowCore(t, nil)
	seedRunningBot(t, c)
	if got := c.lcRun.peers.MarkRunExited(testCtx(t), "r1", "pane exited"); got != queue.ExitRecorded {
		t.Fatalf("a running run must be recorded as exited, got %v", got)
	}
	if got := runState(t, c, "r1"); got != "exited" {
		t.Fatalf("run state = %s", got)
	}
}

func TestRunExitIsNotRecordedWhileTheQueueIsUnwired(t *testing.T) {
	c := shadowCore(t, nil)
	seedRunningBot(t, c)
	saved := c.lcSend.send
	c.lcSend.send = nil
	t.Cleanup(func() { c.lcSend.send = saved })
	if got := c.lcRun.peers.MarkRunExited(testCtx(t), "r1", "pane exited"); got != queue.ExitNotRecorded {
		t.Fatalf("an unwired queue records nothing, got %v", got)
	}
	if got := runState(t, c, "r1"); got != "running" {
		t.Fatalf("run state = %s, want running", got)
	}
}

func TestAFailedDeliveryWriteIsNotMarkedDeliveredAndSettlesOnceTheStoreAcceptsIt(t *testing.T) {
	c := shadowCore(t, nil)
	seedRunningBot(t, c)
	s15SeedTurn(t, c)
	if c.lcSend.send == nil || c.lcSend.send.Owed == nil {
		t.Fatal("the owed delivery service is not wired")
	}
	s15DDL(t, c, "CREATE TRIGGER s15_hold_delivery BEFORE UPDATE OF delivery ON turns BEGIN SELECT RAISE(ABORT, 'store refused'); END")
	c.lcRun.peers.RecordDelivery(testCtx(t), "b1", "t1", stop.DeliveryRecord{Stored: "ok", Verified: true}, "2026-10-04T12:00:00.000Z")
	if got := s15Delivery(t, c); got != "pending" {
		t.Fatalf("a delivery that could not be written must not count as delivered: delivery=%s", got)
	}
	s15DDL(t, c, "DROP TRIGGER s15_hold_delivery")
	if err := c.lcSend.send.Owed.SettleOwedDeliveries(testCtx(t), "b1"); err != nil {
		t.Fatal(err)
	}
	if got := s15Delivery(t, c); got == "pending" {
		t.Fatal("the owed delivery must land once the store accepts it")
	}
}

func TestStopPreviewRunsOnlyWhileTheHostFenceIsCurrent(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := testCtx(t)
	if !c.lcRun.peers.StopPreview(ctx, "b1", nil) {
		t.Fatal("without a fence the wired preview cleanup runs")
	}
	stale := &ports.HostFence{HostID: "no-such-host", Generation: 1}
	if c.lcRun.peers.StopPreview(ctx, "b1", stale) {
		t.Fatal("a fence that is not current must not run the preview cleanup")
	}
}

func TestSweepStuckTurnsReportsOnlyWhileTheStuckServiceIsWired(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := testCtx(t)
	saved := c.lcPoll.stuck
	c.lcPoll.stuck = nil
	if c.sweepStuckTurns(ctx, "local") {
		t.Fatal("without the stuck service nothing is swept")
	}
	c.lcPoll.stuck = saved
	if !c.sweepStuckTurns(ctx, "local") {
		t.Fatal("the wired stuck service runs the sweep")
	}
}
