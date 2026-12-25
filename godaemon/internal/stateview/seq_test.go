package stateview

import "testing"

func TestSnapshotSeqIsReadBeforeTheRows(t *testing.T) {
	e := newEnv(t)
	e.bot("p", "a")
	e.src.seq.Store(1)
	e.src.afterRows = func() { e.src.seq.Store(2) }
	if got := e.state()["daemon_seq"]; got != uint64(1) {
		t.Fatalf("daemon_seq = %v, want the seq from before the rows were read", got)
	}
}
