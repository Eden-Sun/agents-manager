package reconcile

import (
	"strings"
	"testing"
)

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func TestSupervisorVerifierTiming(t *testing.T) {
	t.Parallel()
	if supervisorWindow.Seconds() != 60 || supervisorPoll.Seconds() != 5 {
		t.Error("supervisor verifier timing drifted")
	}
}
