package store

import (
	"testing"
)

func TestCompactionThresholds(t *testing.T) {
	t.Parallel()
	if CompactHandledAfterSecs != 24*3600 || CompactHandledMinBytes != 16*1024 {
		t.Error("compaction thresholds drifted")
	}
}
