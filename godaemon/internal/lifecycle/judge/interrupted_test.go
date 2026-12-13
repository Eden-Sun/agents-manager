package judge

import "testing"

func TestSettleInterruptedSQLPinned(t *testing.T) {
	t.Parallel()
	if sqlSettleInterrupted != "UPDATE judge_shadow SET error='interrupted' WHERE error='pending'" {
		t.Fatalf("sqlSettleInterrupted = %q", sqlSettleInterrupted)
	}
}
