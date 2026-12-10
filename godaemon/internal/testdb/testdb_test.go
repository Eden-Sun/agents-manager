package testdb

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func TestFreshCopiesAreIsolated(t *testing.T) {
	t.Parallel()
	seeded, a := Fresh(t, "INSERT INTO agy_image_marks (turn_id, bot_id, host, conversation_id, state, created_at) VALUES ('t1','b','local','c','open','now');")
	other, b := Fresh(t, "")
	if seeded == other {
		t.Fatalf("both copies share %s", seeded)
	}
	var na, nb int
	var va int64
	if err := a.QueryRow("SELECT count(*) FROM agy_image_marks").Scan(&na); err != nil {
		t.Fatal(err)
	}
	if err := b.QueryRow("SELECT count(*) FROM agy_image_marks").Scan(&nb); err != nil {
		t.Fatal(err)
	}
	if err := b.QueryRow("PRAGMA user_version").Scan(&va); err != nil {
		t.Fatal(err)
	}
	if na != 1 || nb != 0 || va != schemaguard.PinnedVersion {
		t.Fatalf("seeded=%d other=%d user_version=%d", na, nb, va)
	}
}
