package judge

import (
	"os"
	"strings"
	"testing"
)

func TestSettleInterruptedSQLMatchesRustVerbatim(t *testing.T) {
	src, err := os.ReadFile("../../../../crates/am-lifecycle/src/judge.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `"`+sqlSettleInterrupted+`"`) {
		t.Errorf("judge.rs 裡找不到逐字的 %q", sqlSettleInterrupted)
	}
}
