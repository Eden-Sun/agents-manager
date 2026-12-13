package runner

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestSweeperFailsTheSweepOnABlobCheckpointLikeSqlx(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	f.exec("UPDATE turns SET status='failed' WHERE id='t'")
	f.exec("UPDATE runs SET state='exited' WHERE id='r'")
	f.session(pendingCheckpoint, 1, "t", db.Now())
	f.exec("UPDATE api_bot_sessions SET checkpoint_json=CAST(checkpoint_json AS BLOB) WHERE id='s'")
	report, err := f.sw.SweepOnce(context.Background())
	if !errors.Is(err, db.ErrColumnDecode) || report.AbandonedCheckpoints != 0 {
		t.Fatalf("sweep = %+v, %v; want ErrColumnDecode and nothing swept", report, err)
	}
	if n := f.one("SELECT revision FROM api_bot_sessions WHERE id='s'"); n != int64(1) {
		t.Fatalf("revision = %v, the BLOB checkpoint must stay untouched", n)
	}
	f.exec("UPDATE api_bot_sessions SET checkpoint_json=CAST(checkpoint_json AS TEXT) WHERE id='s'")
	if report, err := f.sw.SweepOnce(context.Background()); err != nil || report.AbandonedCheckpoints != 1 {
		t.Fatalf("once the checkpoint is TEXT the sweep settles it: %+v, %v", report, err)
	}
}
