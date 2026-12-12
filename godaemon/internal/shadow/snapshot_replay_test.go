package shadow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestReplaySessionSnapshotWithoutARecordingFailsInsteadOfReturningAnEmptySnapshot(t *testing.T) {
	h := NewReplayHerdr(nil, nil)
	raw, err := h.SessionSnapshot(context.Background(), ports.HostFence{HostID: "local", Generation: 1}, "s1")
	var pe *ports.PortError
	if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("unrecorded SessionSnapshot error = %v, want PortUnavailable", err)
	}
	if len(raw) != 0 {
		t.Fatalf("unrecorded SessionSnapshot returned %s, want no snapshot at all", raw)
	}
}

func TestReplaySessionSnapshotWithAnEmptyRecordedObjectFailsInsteadOfReturningAnEmptySnapshot(t *testing.T) {
	h := NewReplayHerdr([]HerdrRPCEntry{{Method: "session.snapshot", OK: true, Result: json.RawMessage(`{}`)}}, nil)
	raw, err := h.SessionSnapshot(context.Background(), ports.HostFence{HostID: "local", Generation: 1}, "s1")
	if err == nil || !strings.Contains(err.Error(), "has no snapshot") {
		t.Fatalf("empty recorded SessionSnapshot error = %v, want a has-no-snapshot refusal", err)
	}
	if len(raw) != 0 {
		t.Fatalf("empty recorded SessionSnapshot returned %s, want no snapshot at all", raw)
	}
}

func TestReplaySessionSnapshotWithARecordedErrorFailsInsteadOfReturningAnEmptySnapshot(t *testing.T) {
	h := NewReplayHerdr([]HerdrRPCEntry{{Method: "session.snapshot", OK: false, Error: "boom"}}, nil)
	raw, err := h.SessionSnapshot(context.Background(), ports.HostFence{HostID: "local", Generation: 1}, "s1")
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("recorded-error SessionSnapshot error = %v, want the recorded boom", err)
	}
	if len(raw) != 0 {
		t.Fatalf("recorded-error SessionSnapshot returned %s, want no snapshot at all", raw)
	}
}

func TestReplaySessionSnapshotUnwrapsARecordedEnvelope(t *testing.T) {
	h := NewReplayHerdr([]HerdrRPCEntry{{Method: "session.snapshot", OK: true,
		Result: json.RawMessage(`{"type":"session_snapshot","snapshot":{"panes":[],"workspaces":[]}}`)}}, nil)
	raw, err := h.SessionSnapshot(context.Background(), ports.HostFence{HostID: "local", Generation: 1}, "s1")
	if err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	if string(raw) != `{"panes":[],"workspaces":[]}` {
		t.Fatalf("SessionSnapshot = %s, want only the unwrapped snapshot", raw)
	}
}
