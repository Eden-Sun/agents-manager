package aiapi

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
)

func TestAnUnresolvedFenceMarksTheBinaryDiffUnavailableInsteadOfDroppingIt(t *testing.T) {
	failing := &Triage{Fence: func(context.Context) (ports.HostFence, error) {
		return ports.HostFence{}, errors.New("authority down")
	}}
	got := failing.binaryReport(t.Context(), "claude", "2.1.0", &releasetriage.BinaryDiff{})
	if got == nil || *got != *releasetriage.BinaryDiffUnavailable("authority down") {
		t.Fatal(got)
	}
	unwired := &Triage{}
	got = unwired.binaryReport(t.Context(), "claude", "2.1.0", &releasetriage.BinaryDiff{})
	if got == nil || *got != *releasetriage.BinaryDiffUnavailable("local host fence not wired") {
		t.Fatal(got)
	}
}
