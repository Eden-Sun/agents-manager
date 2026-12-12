package remotepurge

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestRestoreBackoffDoublesFromFiveMinutesUpToSixHours(t *testing.T) {
	for attempts, want := range map[int64]time.Duration{
		-3: 5 * time.Minute,
		0:  5 * time.Minute,
		1:  5 * time.Minute,
		2:  10 * time.Minute,
		3:  20 * time.Minute,
		7:  320 * time.Minute,
		8:  6 * time.Hour,
		17: 6 * time.Hour,
		99: 6 * time.Hour,
	} {
		if got := restoreBackoffFor(attempts); got != want {
			t.Errorf("attempts %d: %v", attempts, got)
		}
	}
}

func (r *remote) backoff(host, bot string) *RestoreBackoffState {
	r.t.Helper()
	var out *RestoreBackoffState
	if err := r.store.Read(func(q db.CoreConn) (err error) {
		out, err = RestoreBackoff(r.ctx, q, host, bot)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *remote) nextAttempt(host, bot string) time.Time {
	r.t.Helper()
	var raw string
	if err := r.store.Read(func(q db.CoreConn) error {
		_, err := scanOne(r.ctx, q, "SELECT next_attempt_at FROM remote_restore_backoff WHERE host = ? AND bot_id = ?", []any{host, bot}, &raw)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	at, err := time.Parse("2006-01-02T15:04:05.000Z", raw)
	if err != nil {
		r.t.Fatal(raw, err)
	}
	return at
}

func TestARestoreFailureCountsUpPerHostAndBotAndClears(t *testing.T) {
	r := newRemote(t, "restore-backoff")
	if r.backoff(r.host, "b1") != nil {
		t.Fatal("a bot that never failed has no backoff")
	}
	for want := int64(1); want <= 3; want++ {
		got, err := RecordRestoreFailure(r.ctx, r.store, r.host, "b1", "boom")
		if err != nil || got != want {
			t.Fatal(got, err)
		}
		wait := time.Until(r.nextAttempt(r.host, "b1"))
		if lo, hi := restoreBackoffFor(want)-time.Minute, restoreBackoffFor(want)+time.Minute; wait < lo || wait > hi {
			t.Fatalf("attempt %d waits %v", want, wait)
		}
	}
	if st := r.backoff(r.host, "b1"); st == nil || st.Attempts != 3 || st.Due {
		t.Fatal(st)
	}
	if n, err := RecordRestoreFailure(r.ctx, r.store, "other-host", "b1", "boom"); err != nil || n != 1 {
		t.Fatal("another host counts on its own", n, err)
	}
	if n, err := RecordRestoreFailure(r.ctx, r.store, r.host, "b2", "boom"); err != nil || n != 1 {
		t.Fatal("another bot counts on its own", n, err)
	}

	r.exec_("UPDATE remote_restore_backoff SET next_attempt_at = '2000-01-01T00:00:00.000Z' WHERE host = ? AND bot_id = 'b1'", r.host)
	if st := r.backoff(r.host, "b1"); st == nil || !st.Due {
		t.Fatal("a past next_attempt_at is due", st)
	}
	r.exec_("UPDATE remote_restore_backoff SET next_attempt_at = NULL WHERE host = ? AND bot_id = 'b1'", r.host)
	if st := r.backoff(r.host, "b1"); st == nil || !st.Due {
		t.Fatal("a missing next_attempt_at is due", st)
	}

	if err := ClearRestoreFailure(r.ctx, r.store, r.host, "b1"); err != nil {
		t.Fatal(err)
	}
	if r.backoff(r.host, "b1") != nil || r.backoff("other-host", "b1") == nil || r.backoff(r.host, "b2") == nil {
		t.Fatal("clear removes exactly one host and bot")
	}
}

func TestForgetDropsOnlyTheMarkOfThatHost(t *testing.T) {
	r := newRemote(t, "forget-a")
	Record(r.ctx, r.store, "b1", "forget-a", true, "")
	Record(r.ctx, r.store, "b1", "forget-b", true, "")
	Record(r.ctx, r.store, "b2", "forget-a", true, "")

	Forget(r.ctx, r.store, "b1", "forget-a")

	if r.rowOn("b1", "forget-a") != nil || r.rowOn("b1", "forget-b") == nil || r.rowOn("b2", "forget-a") == nil {
		t.Fatal("forget removes exactly one host and bot")
	}
}

type spawned struct {
	names []string
	runs  []func(ctx context.Context)
}

func (s *spawned) SpawnNamed(name string, run func(ctx context.Context)) {
	s.names = append(s.names, name)
	s.runs = append(s.runs, run)
}

func TestAConnectSweepIsTrackedIgnoresBackoffAndIsNotStartedAfterShutdown(t *testing.T) {
	r := newRemote(t, "connect-sweep")
	id := r.deletedBot("alfa")
	Record(r.ctx, r.store, id, r.host, false, "boom")
	var sp spawned

	stopped, cancel := context.WithCancel(r.ctx)
	cancel()
	r.s.SpawnSweep(stopped, &sp, r.host)
	if len(sp.runs) != 0 {
		t.Fatal("a sweep was started after shutdown")
	}

	r.s.SpawnSweep(r.ctx, &sp, r.host)
	if len(sp.names) != 1 || sp.names[0] != "remote purge sweep" {
		t.Fatal(sp.names)
	}
	if r.removed(id) != 0 {
		t.Fatal("the sweep ran before it was spawned")
	}
	sp.runs[0](r.ctx)
	if r.removed(id) != 1 || r.row(id).purgedAt == nil {
		t.Fatal("a connect sweep retries what is still backing off")
	}
}

func TestRestoreSQLAndConstantsAreVerbatim(t *testing.T) {
	base := read(t, "../../../../crates/am-base/src/remote_purge.rs")
	for name, s := range map[string]string{
		"sqlForget":               sqlForget,
		"sqlRestoreBackoff":       sqlRestoreBackoff,
		"sqlRestoreAttempts":      sqlRestoreAttempts,
		"sqlRecordRestoreFailure": sqlRecordRestoreFailure,
		"sqlClearRestoreFailure":  sqlClearRestoreFailure,
	} {
		if !strings.Contains(base, `"`+s+`"`) {
			t.Errorf("%s drifted from remote_purge.rs", name)
		}
	}
	for _, lit := range []string{
		`pub const RESTORE_BACKOFF_CAP: Duration = Duration::from_secs(6 * 3600);`,
		`pub const RESTORE_GIVE_UP_AFTER: i64 = 12;`,
		`let shift = (attempts - 1).clamp(0, 16) as u32;
    POLL_EVERY.saturating_mul(1u32 << shift).min(RESTORE_BACKOFF_CAP)`,
		`.unwrap_or(0)
        + 1;
    let next = crate::db::iso_in(restore_backoff_for(attempts).as_secs() as i64);`,
		`.bind(host)
    .bind(bot_id)
    .bind(attempts)
    .bind(error)
    .bind(&next)
    .bind(crate::db::now())`,
		`.bind(crate::db::now())
    .bind(host)
    .bind(bot_id)
    .fetch_optional(pool)
    .await?;
    Ok(row.map(|(attempts, due)| (attempts, due != 0)))`,
	} {
		if !strings.Contains(base, lit) {
			t.Errorf("remote_purge.rs drifted: %s", lit)
		}
	}
	if RestoreBackoffCap != 6*time.Hour || RestoreGiveUpAfter != 12 {
		t.Error("constants drifted")
	}
	runner := read(t, "../../../../daemon/src/runners/remote_purge.rs")
	for _, lit := range []string{
		`if app.shutdown.is_cancelled() {
        return;
    }
    let tracker = app.background_tasks.clone();
    crate::background_loop::spawn_named(&tracker, "` + sweepTaskName + `", async move {
        sweep(&app, &host).await;`,
	} {
		if !strings.Contains(runner, lit) {
			t.Errorf("runners/remote_purge.rs drifted: %s", lit)
		}
	}
}
