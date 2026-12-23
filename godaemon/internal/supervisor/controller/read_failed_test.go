package controller

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func TestSweepsSayWhyTheySkippedARoundWhenTheirRowsCannotBeRead(t *testing.T) {
	e := newEnv(t, "")
	var buf bytes.Buffer
	e.c.d.Log = slog.New(slog.NewTextHandler(&buf, nil))
	e.assign("c1", "w1", "open")
	blocked := e.assign("c2", "w2", "blocked")
	e.exec("UPDATE supervisor_assignments SET status='quota_blocked' WHERE id=?", blocked.ID)
	e.exec("UPDATE supervisor_assignments SET quota_retries='not a number'")
	e.exec("INSERT INTO supervisor_inbox (id, supervisor_id, event_key, kind, state, notify_delivery, notify_attempts, created_at, updated_at) VALUES ('i1',?,'k1','note','delivered','delivered','not a number','2026-12-01T00:00:00.000Z','2026-12-01T00:00:00.000Z')", store.SupervisorID)
	for name, sweep := range map[string]func(context.Context){
		"reconcile open assignments":       e.c.Reconcile,
		"stale queued assignments":         e.c.BlockStaleQueues,
		"drain the assignment queue":       e.c.DrainQueue,
		"resume quota-blocked assignments": e.c.ResumeQuotaBlocked,
		"unacknowledged notifications":     e.c.RecoverUnacked,
	} {
		buf.Reset()
		sweep(e.ctx)
		if got := buf.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, `sweep="`+name+`"`) || !strings.Contains(got, "error=") {
			t.Errorf("%s: a failed read must leave a warning with the cause, got %q", name, got)
		}
		buf.Reset()
		cancelled, cancel := context.WithCancel(e.ctx)
		cancel()
		sweep(cancelled)
		if got := buf.String(); strings.Contains(got, "could not read its rows") {
			t.Errorf("%s: shutdown is not a read failure, got %q", name, got)
		}
	}
}
