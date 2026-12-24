package runner

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func (f *sweepFixture) counted() int64 {
	f.t.Helper()
	var n int64
	if err := f.store.Read(func(q db.CoreConn) (err error) {
		n, err = db.ProviderSpentMicrousd(context.Background(), q, db.ProviderAnthropic, "2000-01-01T00:00:00.000Z")
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func TestAReservedAttemptSweptAfterItsReplyWasSavedStillCountsAgainstTheCap(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	f.session(pendingCheckpoint, 1, "t", db.IsoIn(-400))
	f.attempt("att-paid", 0, "t", "reserved", 300, db.IsoIn(-2500), nil)
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('m-reply','c','t','assistant','reply','transcript',?)", db.Now())
	if _, err := f.sw.SweepOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rows := f.query("SELECT state, estimated_microusd FROM api_bot_attempts WHERE id='att-paid'"); rows[0]["state"] != "unknown" {
		t.Fatalf("no cost was ever recorded for it: %v", rows)
	}
	if got := f.counted(); got != 300 {
		t.Fatalf("counted %d microusd against the cap, want the 300 reserved", got)
	}
}

func TestAReservedAttemptClosedOnAnEndedTurnWithASavedReplyStillCountsAgainstTheCap(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	f.exec("UPDATE turns SET status='failed' WHERE id='t'")
	f.exec("UPDATE runs SET state='exited' WHERE id='r'")
	f.session(pendingCheckpoint, 1, "t", db.Now())
	f.attempt("att-paid", 0, "t", "reserved", 500, db.Now(), nil)
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('m-reply','c','t','assistant','reply','transcript',?)", db.Now())
	if _, err := f.sw.SweepOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.counted(); got != 500 {
		t.Fatalf("counted %d microusd against the cap, want the 500 reserved", got)
	}
}
