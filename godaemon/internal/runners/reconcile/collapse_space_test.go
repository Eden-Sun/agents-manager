package reconcile

import (
	"testing"
)

func TestSupervisorVerifierTiming(t *testing.T) {
	t.Parallel()
	if supervisorWindow.Seconds() != 60 || supervisorPoll.Seconds() != 5 {
		t.Error("supervisor verifier timing drifted")
	}
}
