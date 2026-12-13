package reconcile

import (
	"testing"
	"time"
)

func TestRestartIntentConstants(t *testing.T) {
	t.Parallel()
	if RotationIntentTTLSecs != 15*60 || intentSchema != 1 || MaxIntentAttempts != 5 {
		t.Error("intent constants drifted")
	}
	for i, want := range []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second} {
		if got := RecoveryRetryDelay(i); got != want {
			t.Errorf("RecoveryRetryDelay(%d) = %v, want %v", i, got, want)
		}
	}
}
