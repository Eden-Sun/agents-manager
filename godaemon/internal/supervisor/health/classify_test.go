package health

import (
	"testing"
)

func TestRepeatWakeBackoffConstant(t *testing.T) {
	t.Parallel()
	if repeatWakeBackoffSecs != 12*3600 {
		t.Error("repeat backoff window drifted")
	}
}
